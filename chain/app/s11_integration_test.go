package app

import (
	"strings"
	"testing"
	"time"

	"cosmossdk.io/math"
	upgradetypes "cosmossdk.io/x/upgrade/types"
	abci "github.com/cometbft/cometbft/abci/types"
	stakingtypes "github.com/cosmos/cosmos-sdk/x/staking/types"
	"github.com/stretchr/testify/require"

	participationtypes "github.com/saicon-network/saicon/chain/x/participation/types"
	selectiontypes "github.com/saicon-network/saicon/chain/x/selection/types"
	stakeenginetypes "github.com/saicon-network/saicon/chain/x/stakeengine/types"
	vrtypes "github.com/saicon-network/saicon/chain/x/validatorregistry/types"
)

// The tests in this file check what only the S11 integration puts together:
// the selection's consensus set inside the PS v2 epoch close, the validator
// exit inside the selection's pool, and the whole v0.12.0 upgrade handler.

// Under PS v2, a bonded ACTIVE validator that the rotation unseats is skipped
// at the epoch close: no snapshot, and its WARP and EP records stay byte for
// byte as they were. The seated validators are scored by PS v2 in the same
// closes. Without the skip, the unseated validator would be read as a
// validator with no votes and get a telemetry-grace snapshot.
func TestS11UnseatedValidatorIsSkippedUnderPSv2(t *testing.T) {
	c := newTestChain(t, withDoubleSignReady(), withFastRounds(), withSelection(1, 1, 1, "0.33"))
	ctx := c.ctx()
	params, err := c.app.ParticipationKeeper.Params.Get(ctx)
	require.NoError(t, err)
	require.NoError(t, params.ValidatePSv2(), "the epoch closes run PS v2")

	c.selectAtForty()
	rec := c.rotationOf(2)
	require.Equal(t, selectiontypes.RotationOutcome_ROTATION_OUTCOME_APPLIED, rec.Outcome, rec.Reason)
	seated := map[int]bool{}
	for _, s := range rec.Seats {
		seated[c.indexOf(s.OperatorAddress)] = true
	}
	require.Len(t, seated, 2)
	out := -1
	for i := 0; i < 3; i++ {
		if !seated[i] {
			out = i
		}
	}
	require.GreaterOrEqual(t, out, 0)

	ctx = c.ctx()
	status, found, err := c.app.ValidatorregistryKeeper.GetValidatorStatus(ctx, c.vals[out].val)
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, vrtypes.Status_STATUS_ACTIVE, status, "the unseated validator stays ACTIVE")
	v, err := c.app.StakingKeeper.GetValidator(ctx, c.vals[out].val)
	require.NoError(t, err)
	require.True(t, v.IsBonded(), "and bonded")
	in, err := c.app.SelectionLedger.InConsensusSet(ctx, c.vals[out].val)
	require.NoError(t, err)
	require.False(t, in)

	warpBefore, found, err := c.app.ParticipationKeeper.GetWarp(ctx, c.vals[out].val)
	require.NoError(t, err)
	require.True(t, found, "the validator was scored before it lost its seat")
	epBefore, found, err := c.app.ParticipationKeeper.GetEP(ctx, c.vals[out].val)
	require.NoError(t, err)
	require.True(t, found)

	c.runTo(51) // epochs 9 (block 45) and 10 (block 50) close
	ctx = c.ctx()
	for _, epoch := range []uint64{9, 10} {
		for i := 0; i < 3; i++ {
			snap, found, err := c.app.ParticipationKeeper.GetSnapshot(ctx, epoch, c.vals[i].val)
			require.NoError(t, err)
			if i == out {
				require.False(t, found, "epoch %d: the unseated validator is not scored", epoch)
				continue
			}
			require.True(t, found, "epoch %d, validator %d", epoch, i)
			require.Equal(t, participationtypes.PSVersion, snap.PsVersion, "epoch %d, validator %d", epoch, i)
			require.NotNil(t, snap.Ps, "epoch %d, validator %d: a PS v2 score", epoch, i)
			require.False(t, snap.TelemetryGrace, "epoch %d, validator %d", epoch, i)
			require.False(t, snap.Outage, "epoch %d", epoch)
		}
	}
	warpAfter, _, err := c.app.ParticipationKeeper.GetWarp(ctx, c.vals[out].val)
	require.NoError(t, err)
	require.Equal(t, warpBefore, warpAfter, "WARP frozen")
	epAfter, _, err := c.app.ParticipationKeeper.GetEP(ctx, c.vals[out].val)
	require.NoError(t, err)
	require.Equal(t, epBefore, epAfter, "EP frozen: no increment, no decay, no LastEpochUpdate")
	c.requireSelectionInvariant()
	c.requireAllInvariants()
}

// x/selection reads x/validatorregistry's HasExit through a type assertion
// made when the app is built: after the merge the registry has it, so a filed
// exit takes the validator out of the pool at once, while its seat stays
// until the exit takes effect at T0 (an exit is a pool reason, never a seat
// reason). At T0 it leaves CometBFT, and the rotation does not seat it.
func TestS11FiledExitLeavesThePool(t *testing.T) {
	c := newTestChain(t, withDoubleSignReady(), withFastRounds(), withSelection(2, 1, 1, "0.33"))
	c.runTo(25)
	c.nextBlock(61 * 24 * time.Hour) // 26: past the harness's 60-day legacy lock-up
	t0 := c.requestExit(c.vals[2])   // block 27
	require.Equal(t, int64(31), t0)
	ctx := c.ctx()
	has, err := c.app.ValidatorregistryKeeper.HasExit(ctx, c.vals[2].val)
	require.NoError(t, err)
	require.True(t, has)

	c.runTo(29)
	snap, err := c.app.SelectionKeeper.Snapshot.Get(c.ctx())
	require.NoError(t, err)
	require.Equal(t, uint64(2), snap.Round)
	reasons := map[int]string{}
	for _, cand := range snap.Candidates {
		reasons[c.indexOf(cand.OperatorAddress)] = cand.Excluded
	}
	require.Equal(t, map[int]string{0: "", 1: "", 2: selectiontypes.ReasonExitFiled}, reasons)

	c.runTo(t0 - 1)
	c.comet.requireNames("A", "B", "C")
	require.NotNil(t, c.exitOf(c.vals[2].val))
	c.runTo(t0)
	c.comet.requireNames("A", "B")

	c.submitGenesis(0, 1) // block 32
	c.runTo(40)
	rec := c.rotationOf(2)
	require.Equal(t, selectiontypes.RotationOutcome_ROTATION_OUTCOME_APPLIED, rec.Outcome, rec.Reason)
	for _, s := range rec.Seats {
		require.NotEqual(t, c.vals[2].val.String(), s.OperatorAddress, "the exiting validator is not seated")
	}
	c.runTo(42)
	c.requireSelectionInvariant()
	c.requireAllInvariants()
}

// shapeAsV0111 turns the harness state into the shape v0.11.1 leaves it in:
// no x/selection state or version, stakeengine params without the commission
// ceiling, x/participation at version 2 without the PS v2 params (the epoch
// length stays the harness's), and x/validatorregistry at version 1.
func shapeAsV0111(t *testing.T, c *testChain) {
	t.Helper()
	ctx := c.ctx()
	clearSelection(t, c, ctx)
	preV0120Stakeengine(t, c)
	preS11Participation(t, c)
	ctx = c.ctx()
	p, err := c.app.ParticipationKeeper.Params.Get(ctx)
	require.NoError(t, err)
	p.EpochLengthBlocks = fastEpoch
	require.NoError(t, c.app.ParticipationKeeper.Params.Set(ctx, p))
	vm, err := c.app.UpgradeKeeper.GetModuleVersionMap(ctx)
	require.NoError(t, err)
	vm[vrtypes.ModuleName] = 1
	require.NoError(t, c.app.UpgradeKeeper.SetModuleVersionMap(ctx, vm))
}

// F8: the merged v0.12.0 handler, registered under its real name, on a
// one-validator chain shaped as v0.11.1 leaves it (the DevNet). The upgrade
// block runs the four steps in order and changes nothing in CometBFT; after
// it x/selection has its params (min_seats 1), the mirror is CometBFT's set,
// the commission bounds are in force and A charges the 5% floor (it charged
// 0% before, so from here on 5% of every reward it receives is commission),
// the epoch closes run PS v2, and every selection step succeeds: a stock step
// admits a new validator and the round-2 rotation applies.
func TestUpgradeV0120OnAV0111OneValidatorChain(t *testing.T) {
	c := newTestChain(t, withFastRounds(), withDoubleSignReady(), withOnlyValidatorA(testCapFloorSCN))
	c.comet.signing = true
	c.runTo(3)
	shapeAsV0111(t, c)
	requireCommission(t, c.commissionOf(c.vals[0].val), math.LegacyZeroDec(), testMaxCommission(), testMaxChangeCommission())
	require.True(t, c.app.UpgradeKeeper.HasHandler(UpgradeV0120))
	require.NoError(t, c.app.UpgradeKeeper.ScheduleUpgrade(c.ctx(), upgradetypes.Plan{Name: UpgradeV0120, Height: c.height + 1}))

	logs := captureBlockLogs(t, c.app)
	res := c.nextBlock(time.Second) // 4: the upgrade block
	require.Empty(t, res.ValidatorUpdates, "the upgrade block changes nothing in CometBFT")
	require.Empty(t, eventsOf(res, selectiontypes.EventTypeStepFailed))
	at := -1
	for _, line := range []string{
		"v0.12.0: commission bounds in force",
		"v0.12.0: PS v2 params in force",
		"v0.12.0: x/selection in stock mode",
		"v0.12.0: running self-stake lock-ups keep their recorded expiry",
	} {
		i := strings.Index(logs.String(), line)
		require.Greater(t, i, at, "%q is logged, after the step before it", line)
		at = i
	}

	ctx := c.ctx()
	_, err := c.app.UpgradeKeeper.GetUpgradePlan(ctx)
	require.Error(t, err, "the plan is cleared once applied")
	vm, err := c.app.UpgradeKeeper.GetModuleVersionMap(ctx)
	require.NoError(t, err)
	require.Equal(t, uint64(2), vm[vrtypes.ModuleName])
	require.Equal(t, uint64(3), vm[participationtypes.ModuleName])
	require.Equal(t, uint64(1), vm[selectiontypes.ModuleName])
	for name, v := range c.app.ModuleManager.GetVersionMap() {
		require.Equal(t, v, vm[name], "%s is at its consensus version", name)
	}

	floor, ceiling, err := c.app.StakeengineKeeper.CommissionBounds(ctx)
	require.NoError(t, err)
	require.True(t, floor.Equal(pct(5)) && ceiling.Equal(pct(20)), "floor %s, ceiling %s", floor, ceiling)
	requireCommission(t, c.commissionOf(c.vals[0].val), pct(5), testMaxCommission(), testMaxChangeCommission())

	pp, err := c.app.ParticipationKeeper.Params.Get(ctx)
	require.NoError(t, err)
	require.NoError(t, pp.ValidatePSv2())
	require.Equal(t, uint64(fastEpoch), pp.EpochLengthBlocks, "the stored epoch length is kept")

	sp, err := c.app.SelectionKeeper.Params.Get(ctx)
	require.NoError(t, err)
	want := selectiontypes.DefaultParams()
	want.MinSeats = selectiontypes.UpgradeMinSeats
	require.Equal(t, want, sp)
	st := c.selectionState()
	require.Equal(t, selectiontypes.Mode_MODE_STOCK, st.Mode)
	require.Equal(t, "upgrade v0.12.0", st.ModeReason)
	c.comet.requireMirror(c)
	c.comet.requireNames("A")

	// The rewards A receives from here on carry 5% commission.
	dk := c.app.DistrKeeper
	outBefore, err := dk.GetValidatorOutstandingRewardsCoins(ctx, c.vals[0].val)
	require.NoError(t, err)
	commBefore, err := dk.GetValidatorAccumulatedCommission(ctx, c.vals[0].val)
	require.NoError(t, err)
	stepOK := func(r *abci.ResponseFinalizeBlock) {
		t.Helper()
		require.Empty(t, eventsOf(r, selectiontypes.EventTypeStepFailed), "height %d", c.height)
	}
	for c.height < 4+2*fastEpoch { // two epoch closes after the upgrade block
		stepOK(c.nextBlock(time.Second))
	}
	ctx = c.ctx()
	for _, epoch := range []uint64{1, 2} {
		snap, found, err := c.app.ParticipationKeeper.GetSnapshot(ctx, epoch, c.vals[0].val)
		require.NoError(t, err)
		require.True(t, found, "epoch %d", epoch)
		require.Equal(t, participationtypes.PSVersion, snap.PsVersion, "epoch %d", epoch)
		require.NotNil(t, snap.Ps, "epoch %d: a PS v2 score", epoch)
	}
	outAfter, err := dk.GetValidatorOutstandingRewardsCoins(ctx, c.vals[0].val)
	require.NoError(t, err)
	commAfter, err := dk.GetValidatorAccumulatedCommission(ctx, c.vals[0].val)
	require.NoError(t, err)
	gained := outAfter.AmountOf(stakeenginetypes.BondDenom).Sub(outBefore.AmountOf(stakeenginetypes.BondDenom))
	charged := commAfter.Commission.AmountOf(stakeenginetypes.BondDenom).Sub(commBefore.Commission.AmountOf(stakeenginetypes.BondDenom))
	require.True(t, gained.IsPositive(), "A received rewards after the upgrade")
	t.Logf("after the upgrade A received %s nscn, %s of it as commission", gained, charged)
	diff := gained.Mul(pct(5)).Sub(charged).Abs()
	require.True(t, diff.LTE(math.LegacyNewDecWithPrec(1, 15)),
		"commission %s is 5%% of the %s A received (off by %s)", charged, gained, diff)

	// A stock step: D is created at the floor rate and a delegator brings it
	// to A's stake; the step admits it as the exempt entrant.
	create, err := stakingtypes.NewMsgCreateValidator(c.fourth.val.String(), newConsKey("fourth").PubKey(),
		scnCoin(20_000), stakingtypes.Description{Moniker: "fourth"},
		stakingtypes.NewCommissionRates(pct(5), testMaxCommission(), testMaxChangeCommission()), math.OneInt())
	require.NoError(t, err)
	d := c.delegators[0]
	res = c.nextBlock(time.Second, c.signedTx(c.fourth, create),
		c.signedTx(d, msgDelegate(d.addr.String(), c.fourth.val.String(), scnInt(validatorSelfSCN-20_000))))
	for _, r := range res.TxResults {
		require.Equal(t, uint32(0), r.Code, r.Log)
	}
	stepOK(res)
	ev := requireOnlyOne(t, res, selectiontypes.EventTypeStockStep)
	require.Equal(t, c.fourth.val.String(), attrOf(ev, selectiontypes.AttributeKeyAdmitted))
	c.comet.requireNames("A", "fourth")

	// The round-2 rotation applies.
	for c.height < 30 {
		stepOK(c.nextBlock(time.Second))
	}
	c.submitGenesis(0)
	for c.height < 40 {
		stepOK(c.nextBlock(time.Second))
	}
	rec := c.rotationOf(2)
	require.Equal(t, selectiontypes.RotationOutcome_ROTATION_OUTCOME_APPLIED, rec.Outcome, rec.Reason)
	require.Equal(t, c.vals[0].val.String(), rec.Seats[0].OperatorAddress)
	require.Equal(t, selectiontypes.Mode_MODE_SELECTED, c.selectionState().Mode)
	for c.height < 43 {
		stepOK(c.nextBlock(time.Second))
	}
	c.requireSelectionInvariant()
	c.requireAllInvariants()
}
