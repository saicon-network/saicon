package app

import (
	"testing"
	"time"

	"cosmossdk.io/math"
	abci "github.com/cometbft/cometbft/abci/types"
	authtypes "github.com/cosmos/cosmos-sdk/x/auth/types"
	govtypes "github.com/cosmos/cosmos-sdk/x/gov/types"
	"github.com/stretchr/testify/require"

	compliancetypes "github.com/saicon-network/saicon/chain/x/compliance/types"
	selectiontypes "github.com/saicon-network/saicon/chain/x/selection/types"
	vrtypes "github.com/saicon-network/saicon/chain/x/validatorregistry/types"
)

// S11 W3 transitions: every move of the consensus set goes through the change
// cap, counted on the validators that have not signed since they entered
// (S11 design R5). Every block of these tests carries a last commit from the
// set CometBFT holds (cometset_test.go), so the replay also fails any block
// that the online validators could not have committed.

func (c *testChain) setCompliant(idx int, compliant bool) {
	c.t.Helper()
	ev := compliancetypes.ComplianceEventType_COMPLIANCE_EVENT_TYPE_EXTERNAL_FLAG
	if compliant {
		ev = compliancetypes.ComplianceEventType_COMPLIANCE_EVENT_TYPE_RESTORED
	}
	require.NoError(c.t, c.app.ComplianceKeeper.SetCompliance(c.ctx(), c.vals[idx].val, compliant, ev, "test"))
}

// setDowntimeWindow sets x/slashing's window and the share of it a validator
// must sign.
func (c *testChain) setDowntimeWindow(blocks int64, minSigned string) {
	c.t.Helper()
	ctx := c.ctx()
	sp, err := c.app.SlashingKeeper.GetParams(ctx)
	require.NoError(c.t, err)
	sp.SignedBlocksWindow = blocks
	sp.MinSignedPerWindow = math.LegacyMustNewDecFromStr(minSigned)
	require.NoError(c.t, c.app.SlashingKeeper.SetParams(ctx, sp))
}

func (c *testChain) setSelectionParams(mutate func(*selectiontypes.Params)) {
	c.t.Helper()
	params, err := c.app.SelectionKeeper.Params.Get(c.ctx())
	require.NoError(c.t, err)
	mutate(&params)
	gov := authtypes.NewModuleAddress(govtypes.ModuleName).String()
	require.NoError(c.t, c.deliverViaRouter(c.ctx(), &selectiontypes.MsgUpdateParams{Authority: gov, Params: params}))
}

// cOutOfConsensus is the reviewer's W3-F1 chain: seats A and B selected,
// min_seats 2, the cap at its default 0.25, and C bonded in x/staking but out
// of CometBFT since block 43 (C = 0 at block 41 ejected its seat), so no
// commit has carried C's vote for some 60 blocks.
func cOutOfConsensus(t *testing.T) *testChain {
	t.Helper()
	c := newTestChain(t, withDoubleSignReady(), withFastRounds(), withSelection(2, 1, 2, "0.25"))
	c.comet.signing = true
	c.selectAtForty()
	c.setCompliant(2, false)
	res := c.nextBlock(time.Second) // 41
	ej := requireOnlyOne(t, res, selectiontypes.EventTypeSeatEjected)
	require.Equal(t, selectiontypes.ReasonNonCompliant, attrOf(ej, selectiontypes.AttributeKeyReason))
	c.runTo(100)
	c.comet.requireNames("A", "B")
	require.Equal(t, selectiontypes.Mode_MODE_SELECTED, c.selectionState().Mode)
	v, err := c.app.StakingKeeper.GetValidator(c.ctx(), c.vals[2].val)
	require.NoError(t, err)
	require.True(t, v.IsBonded(), "C is in x/staking's set")
	return c
}

// requireExemptStockStep checks a block's stock step: C admitted as the one
// exempt entrant, the cap reported not met.
func requireExemptStockStep(t *testing.T, c *testChain, res *abci.ResponseFinalizeBlock) {
	t.Helper()
	ev := requireOnlyOne(t, res, selectiontypes.EventTypeStockStep)
	require.Equal(t, c.vals[2].val.String(), attrOf(ev, selectiontypes.AttributeKeyAdmitted))
	require.Equal(t, c.vals[2].val.String(), attrOf(ev, selectiontypes.AttributeKeyExempt))
	require.Equal(t, "false", attrOf(ev, selectiontypes.AttributeKeyCapMet))
}

// W3-F1 turned around. B's double-sign leaves one seat, below min_seats, and
// the module moves to the stock set, A and C. C has not signed for 60 blocks:
// it enters as the one exempt entrant at a third of A's power (a quarter of
// the total), never at half, and gets its full power once a commit carries
// its vote. The set is never empty and the chain never stalls.
func TestS11FaultMovesTowardTheStockSetUnderTheCap(t *testing.T) {
	c := cOutOfConsensus(t)
	res := c.doubleSign(1) // 101: B is jailed and ejected
	st := c.selectionState()
	require.Equal(t, selectiontypes.Mode_MODE_STOCK, st.Mode)
	require.Equal(t, "seats below min_seats", st.ModeReason)
	requireExemptStockStep(t, c, res)

	// In force from 103: A at its stock power, C limited to a quarter.
	c.comet.requireNames("A", "C")
	require.True(t, c.comet.isUnwatched("C"))
	require.Equal(t, int64(stockPower), c.comet.power("A"))
	require.Equal(t, int64(stockPower/3), c.comet.power("C"))
	require.Equal(t, "0.250000000000000000", c.comet.unwatchedShare().String())
	as := c.activeByValidator(c.activeSet())
	require.False(t, as[2].Signed)
	require.True(t, as[0].Signed)

	// C signs block 103; block 104 carries that commit, and its step gives C
	// its full power.
	c.runTo(103)
	require.True(t, c.comet.isUnwatched("C"))
	c.nextBlock(time.Second) // 104
	require.False(t, c.comet.isUnwatched("C"))
	require.Equal(t, int64(stockPower), c.comet.power("C"))
	c.comet.dump()
	got := c.activeSet()
	require.Empty(t, got.Pending, "the set is x/staking's set")
	for _, e := range got.Validators {
		require.True(t, e.Signed, e.OperatorAddress)
	}
	c.requireAlive()
	c.requireSelectionInvariant()
}

// The same fault with C's node off. C enters limited to a quarter of the
// power, so A alone still commits every block (the replay fails the test the
// first block the online validators hold 2/3 or less). x/slashing then jails
// C for downtime and the set lets it go. Before S11 W3's fix C entered with
// half of the power and the chain stalled.
func TestS11OfflineEntrantNeverStallsTheChain(t *testing.T) {
	c := cOutOfConsensus(t)
	c.setDowntimeWindow(10, "0.5")
	c.comet.setOffline("C", true)
	c.doubleSign(1) // 101
	c.comet.requireNames("A", "C")
	require.Equal(t, int64(stockPower/3), c.comet.power("C"))

	for n := 0; n < 40 && c.comet.power("C") > 0; n++ {
		c.nextBlock(time.Second)
		if c.comet.power("C") > 0 {
			require.Equal(t, int64(stockPower/3), c.comet.power("C"), "C never signs, its power stays limited")
		}
	}
	c.comet.dump()
	require.Zero(t, c.comet.power("C"), "x/slashing jailed C and the set let it go")
	v, err := c.app.StakingKeeper.GetValidator(c.ctx(), c.vals[2].val)
	require.NoError(t, err)
	require.True(t, v.IsJailed())
	c.comet.requireNames("A")
	c.requireAlive()
	c.requireSelectionInvariant()
}

// Switching selection off by governance is the same move: toward the stock
// set, under the cap. A and B take their stock power at once (they have
// signed), C enters as the exempt entrant limited to a quarter of the power.
func TestS11SwitchOffMovesTowardTheStockSetUnderTheCap(t *testing.T) {
	c := cOutOfConsensus(t)
	c.setSelectionParams(func(p *selectiontypes.Params) { p.Enabled = false })
	res := c.nextBlock(time.Second) // 101
	require.Equal(t, "selection disabled", c.selectionState().ModeReason)
	requireExemptStockStep(t, c, res)
	c.comet.requireNames("A", "B", "C")
	require.Equal(t, int64(stockPower), c.comet.power("A"))
	require.Equal(t, int64(2*stockPower/3), c.comet.power("C"), "a quarter of A + B + C")
	c.runTo(104)
	require.Equal(t, int64(stockPower), c.comet.power("C"))
	c.requireSelectionInvariant()
}

// W3-F2 on the app: the reviewer's lockout probe turned around. C loses its
// seat for one block (C = 0, then restored) and is back in the pool, but in a
// set of two an equal entrant is a third of the power, above 0.25: before,
// it was deferred at every rotation with cap_met true. Now it is the
// rotation's one exempt entrant, with cap_met false and an exempt attribute
// on the rotation event, limited in CometBFT until it signs.
func TestS11EqualNewcomerIsSeatedAsTheExemptEntrant(t *testing.T) {
	c := newTestChain(t, withDoubleSignReady(), withFastRounds(), withSelection(2, 1, 2, "0.25"))
	c.comet.signing = true
	c.selectAtForty()
	c.setCompliant(2, false)
	c.nextBlock(time.Second) // 41: C ejected
	c.setCompliant(2, true)
	c.runTo(50)
	require.Equal(t, vrtypes.Status_STATUS_ACTIVE, c.regStatus(c.vals[2].val))
	c.comet.requireNames("A", "B")

	c.submitGenesis(0, 1, 2) // 51
	res := c.runTo(60)
	rec := c.rotationOf(3)
	require.Equal(t, selectiontypes.RotationOutcome_ROTATION_OUTCOME_APPLIED, rec.Outcome, rec.Reason)
	require.Equal(t, c.vals[2].val.String(), rec.Exempt)
	require.False(t, rec.CapMet)
	require.Equal(t, "exempt entrant", rec.Reason)
	require.Empty(t, rec.Deferred)
	require.Len(t, rec.Seats, 3)
	ev := requireOnlyOne(t, res, selectiontypes.EventTypeRotation)
	require.Equal(t, c.vals[2].val.String(), attrOf(ev, selectiontypes.AttributeKeyExempt))
	require.Equal(t, "false", attrOf(ev, selectiontypes.AttributeKeyCapMet))

	ctx := c.ctx()
	full := c.vpPower(ctx, 2)
	require.True(t, c.comet.isUnwatched("C"))
	require.Less(t, c.comet.power("C"), full)
	require.False(t, c.comet.unwatchedShare().GT(math.LegacyMustNewDecFromStr("0.25")))

	c.runTo(63) // C signs 62; 63 carries that commit
	require.False(t, c.comet.isUnwatched("C"))
	require.Equal(t, full, c.comet.power("C"))
	c.requireSelectionInvariant()
}

// W3-F6: a registry status other than ACTIVE keeps a validator out of the
// pool, not out of its seat. C keeps its seat and power in the block, and
// leaves at the next rotation, where the cap lets it go (its share is below
// 0.33).
func TestS11RegistryStatusLeavesAtTheNextRotation(t *testing.T) {
	c := newTestChain(t, withDoubleSignReady(), withFastRounds(), withSelection(2, 1, 1, "0.33"))
	c.comet.signing = true
	c.selectAtForty()
	before := c.comet.power("C")
	setRegistryStatus(t, c, c.ctx(), c.vals[2].val, vrtypes.Status_STATUS_QUARANTINED)
	res := c.nextBlock(time.Second) // 41
	require.Empty(t, eventsOf(res, selectiontypes.EventTypeSeatEjected))
	require.Empty(t, res.ValidatorUpdates)
	c.runTo(50)
	c.comet.requireNames("A", "B", "C")
	require.Equal(t, before, c.comet.power("C"))
	_, err := c.app.SelectionKeeper.Seats.Get(c.ctx(), c.vals[2].val)
	require.NoError(t, err, "C still holds its seat")

	c.submitGenesis(0, 1) // 51: C is no longer a designated submitter
	res = c.runTo(60)
	rec := c.rotationOf(3)
	require.Equal(t, selectiontypes.RotationOutcome_ROTATION_OUTCOME_APPLIED, rec.Outcome, rec.Reason)
	require.True(t, rec.CapMet)
	require.Empty(t, rec.HeldOver)
	for _, s := range rec.Seats {
		require.NotEqual(t, c.vals[2].val.String(), s.OperatorAddress)
	}
	require.True(t, rec.OutShare.IsPositive())
	require.Equal(t, int64(0), c.updatesByValidator(res)[2])
	c.comet.requireNames("A", "B")
	c.requireSelectionInvariant()
}

// W3-F8: a step that fails keeps the set CometBFT holds, less the validators
// x/staking has jailed or no longer bonds, which leave in that same block;
// the failed step leaves no write of its own.
func TestS11FailedStepKeepsTheSet(t *testing.T) {
	c := newTestChain(t, withDoubleSignReady(), withFastRounds(), withSelection(2, 1, 1, "0.33"))
	c.comet.signing = true
	c.selectAtForty()
	c.runTo(42)
	st := c.selectionState()
	require.NoError(t, c.app.SelectionKeeper.State.Remove(c.ctx()))

	res := c.nextBlock(time.Second) // 43: the step cannot read its state
	failed := requireOnlyOne(t, res, selectiontypes.EventTypeStepFailed)
	require.Contains(t, attrOf(failed, selectiontypes.AttributeKeyError), "not found")
	require.Empty(t, res.ValidatorUpdates)
	_, err := c.app.SelectionKeeper.State.Get(c.ctx())
	require.Error(t, err, "the failed step wrote nothing")
	c.comet.requireNames("A", "B", "C")

	// B double-signs while the step keeps failing: the eject-only step lets
	// B go, and its seat with it.
	res = c.doubleSign(1) // 44
	requireOnlyOne(t, res, selectiontypes.EventTypeStepFailed)
	require.Equal(t, map[int]int64{1: 0}, c.updatesByValidator(res))
	_, err = c.app.SelectionKeeper.Seats.Get(c.ctx(), c.vals[1].val)
	require.Error(t, err, "B's seat went with it")
	c.comet.requireNames("A", "C")

	// With its state back, the step runs again.
	require.NoError(t, c.app.SelectionKeeper.State.Set(c.ctx(), st))
	res = c.nextBlock(time.Second)
	require.Empty(t, eventsOf(res, selectiontypes.EventTypeStepFailed))
	c.requireAlive()
	c.requireSelectionInvariant()
}

// A validator x/staking leaves at power 0 leaves CometBFT in that very block
// although the selection step fails in it: it signs the next two blocks and
// no more. Here it is W1's exit (ADR-0017): at T0, the block after the epoch
// boundary, x/stakeengine's BeginBlock undelegates the operator's own stake,
// x/staking jails and unbonds the validator in T0's EndBlock, and the exit's
// slashing rule needs CometBFT to drop it there (it signs T0 and T0 + 1 for
// the last time), whatever x/selection's step does in that block.
func TestS11PowerZeroLeavesInTheBlockAlthoughTheStepFails(t *testing.T) {
	c := newTestChain(t, withDoubleSignReady(), withFastRounds(), withSelection(2, 1, 1, "0.33"))
	c.comet.signing = true
	c.selectAtForty()
	c.nextBlock(61 * 24 * time.Hour) // 41: past the 60-day lock-up
	cv := c.vals[2]
	t0 := c.requestExit(cv) // 42
	require.Equal(t, int64(46), t0)
	c.runTo(t0 - 1)
	require.True(t, c.exitOf(cv.val).IsPending())
	c.comet.requireNames("A", "B", "C")
	require.NoError(t, c.app.SelectionKeeper.State.Remove(c.ctx()))

	res := c.nextBlock(time.Second) // 46 = T0
	require.True(t, c.exitOf(cv.val).IsEffective())
	require.Equal(t, t0, c.exitOf(cv.val).EffectiveHeight)
	requireOnlyOne(t, res, selectiontypes.EventTypeStepFailed)
	v, err := c.app.StakingKeeper.GetValidator(c.ctx(), cv.val)
	require.NoError(t, err)
	require.False(t, v.IsBonded())
	require.Equal(t, map[int]int64{2: 0}, c.updatesByValidator(res), "C leaves CometBFT in the block x/staking unbonds it")
	// x/staking also jails a validator whose self-delegation falls below its
	// minimum, and jailed is the first reason.
	ej := requireOnlyOne(t, res, selectiontypes.EventTypeSeatEjected)
	require.Equal(t, selectiontypes.ReasonJailed, attrOf(ej, selectiontypes.AttributeKeyReason))
	require.Zero(t, v.GetConsensusPower(c.app.StakingKeeper.PowerReduction(c.ctx())))
	c.comet.requireNames("A", "B")
	require.Equal(t, int64(0), c.comet.power("C"))
	// C validates blocks T0 and T0 + 1 and none after.
	_, atT0 := c.comet.at(t0).GetByAddress(c.consAddr(2))
	require.NotNil(t, atT0)
	_, atT1 := c.comet.at(t0 + 1).GetByAddress(c.consAddr(2))
	require.NotNil(t, atT1)
	_, atT2 := c.comet.at(t0 + 2).GetByAddress(c.consAddr(2))
	require.Nil(t, atT2)
	c.requireAlive()
}
