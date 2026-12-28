package app

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/cosmos/cosmos-sdk/codec"

	sdk "github.com/cosmos/cosmos-sdk/types"
	slashingtypes "github.com/cosmos/cosmos-sdk/x/slashing/types"
	stakingtypes "github.com/cosmos/cosmos-sdk/x/staking/types"
	"github.com/stretchr/testify/require"

	participationtypes "github.com/saicon-network/saicon/chain/x/participation/types"
	vrtypes "github.com/saicon-network/saicon/chain/x/validatorregistry/types"
)

// fastEpoch is x/participation's epoch length under withFastRounds.
const fastEpoch = 5

// withoutEpochs turns x/participation's epoch off (length 0): no epoch closes,
// so no reward is minted, and a requested exit takes effect in the next block's
// BeginBlock.
func withoutEpochs() func(cdc codec.Codec, gen map[string]json.RawMessage) {
	return func(cdc codec.Codec, gen map[string]json.RawMessage) {
		var pGen participationtypes.GenesisState
		cdc.MustUnmarshalJSON(gen[participationtypes.ModuleName], &pGen)
		pGen.Params.EpochLengthBlocks = 0
		gen[participationtypes.ModuleName] = cdc.MustMarshalJSON(&pGen)
	}
}

// leave has op's operator request an exit and runs the chain through T0, the
// first block after the next epoch boundary, in whose BeginBlock the exit takes
// effect. It returns T0.
func (c *testChain) leave(op acct) int64 {
	c.t.Helper()
	res := c.deliverTx(op, &vrtypes.MsgRequestExit{Operator: op.addr.String()})
	require.Equal(c.t, uint32(0), res.Code, res.Log)
	epochLen, err := c.app.ParticipationKeeper.EpochLengthBlocks(c.ctx())
	require.NoError(c.t, err)
	t0 := c.height + 1 // epochs off: every block is a boundary for the requests before it
	if epochLen > 0 {
		t0 = (c.height/int64(epochLen)+1)*int64(epochLen) + 1
	}
	c.runTo(t0)
	md, _, err := c.app.ValidatorregistryKeeper.GetValidatorMetadata(c.ctx(), op.val)
	require.NoError(c.t, err)
	require.Equal(c.t, t0, md.Exit.GetEffectiveHeight(), "the exit took effect in the first block after the boundary")
	return t0
}

// exitAtBoundary takes validator C past its legacy lock-up, has its operator
// request an exit, and runs the chain through the next epoch boundary, where
// the exit is still pending, and through the block after it, T0, in whose
// BeginBlock it takes effect. It returns the validator and T0.
func exitAtBoundary(t *testing.T, c *testChain) (sdk.ValAddress, int64) {
	t.Helper()
	op := c.vals[2]
	v := op.val
	c.nextBlock(61 * 24 * time.Hour) // the genesis 60-day lock-up has run out

	res := c.deliverTx(op, &vrtypes.MsgRequestExit{Operator: op.addr.String()})
	require.Equal(t, uint32(0), res.Code, res.Log)
	requested := c.height
	pending, err := c.app.ValidatorregistryKeeper.PendingExits(c.ctx())
	require.NoError(t, err)
	require.Len(t, pending, 1)
	require.Equal(t, sdk.AccAddress(v).String(), pending[0].ValidatorAddress, "the registry keys records by the account form")
	require.Equal(t, requested, pending[0].Exit.RequestedHeight)

	boundary := (requested/fastEpoch + 1) * fastEpoch
	c.runTo(boundary)
	md, _, err := c.app.ValidatorregistryKeeper.GetValidatorMetadata(c.ctx(), v)
	require.NoError(t, err)
	require.True(t, md.Exit.IsPending(), "nothing happens up to and including the boundary block")
	sv, err := c.app.StakingKeeper.GetValidator(c.ctx(), v)
	require.NoError(t, err)
	require.True(t, sv.IsBonded())

	c.runTo(boundary + 1)
	md, _, err = c.app.ValidatorregistryKeeper.GetValidatorMetadata(c.ctx(), v)
	require.NoError(t, err)
	require.True(t, md.Exit.IsEffective())
	require.Equal(t, boundary+1, md.Exit.EffectiveHeight, "T0 is the first block after the boundary")
	require.Equal(t, c.time, md.Exit.EffectiveTime)
	require.Equal(t, scnInt(validatorSelfSCN), md.Exit.UnbondedAmount)
	require.False(t, c.hasDelegation(c.ctx(), op.addr, v), "all of the own stake left at T0")
	sv, err = c.app.StakingKeeper.GetValidator(c.ctx(), v)
	require.NoError(t, err)
	require.False(t, sv.IsBonded(), "x/staking took it out of its bonded set in T0's EndBlock")
	return v, boundary + 1
}

// ADR-0017 end to end: no lock-up for a new validator, an exit due at the
// epoch boundary and carried out in the block after it (T0), the epoch closing
// at the boundary paid, nothing after it, and the own-stake rule on every path.
func TestValidatorExitAtTheEpochBoundary(t *testing.T) {
	// Real commits (PS v2): on the bare harness the validators are in no
	// commit, so the boundary epoch would be a telemetry-grace epoch with no PS.
	c := newTestChain(t, withFastRounds(), withDoubleSignReady())

	// A validator created after genesis carries no lock-up.
	require.Equal(t, uint32(0), c.createValidatorTx(c.fourth, "fourth", 2_000).Code)
	md, found, err := c.app.ValidatorregistryKeeper.GetValidatorMetadata(c.ctx(), c.fourth.val)
	require.NoError(t, err)
	require.True(t, found)
	require.Zero(t, md.LockupDurationSeconds)

	v, t0 := exitAtBoundary(t, c)
	boundary := t0 - 1
	epoch := uint64(boundary / fastEpoch)

	// The epoch that closed at the boundary, the block before T0, is paid to
	// the validator.
	snap, found, err := c.app.RewardsKeeper.GetRewardSnapshot(c.ctx(), epoch, v)
	require.NoError(t, err)
	require.True(t, found, "the epoch closing at the boundary has a reward decision")
	require.True(t, snap.Eligible, snap.Reason)
	ps, found, err := c.app.ParticipationKeeper.GetSnapshot(c.ctx(), epoch, v)
	require.NoError(t, err)
	require.True(t, found, "and a participation score")
	require.True(t, ps.ComputedScore.IsPositive())

	// T0+1: x/staking took it out of its bonded set in T0's EndBlock, and an
	// unjail through the ante is refused.
	res := c.deliverTx(c.vals[2], &slashingtypes.MsgUnjail{ValidatorAddr: v.String()})
	requireTxError(t, res, vrtypes.ErrExitEffective)
	require.Equal(t, vrtypes.Status_STATUS_UNBONDING, c.regStatus(v))
	sv, err := c.app.StakingKeeper.GetValidator(c.ctx(), v)
	require.NoError(t, err)
	require.Equal(t, stakingtypes.Unbonding, sv.Status)

	// The next epoch has no reward decision for it: it is not in the set.
	c.runTo(boundary + fastEpoch)
	_, found, err = c.app.RewardsKeeper.GetRewardSnapshot(c.ctx(), epoch+1, v)
	require.NoError(t, err)
	require.False(t, found, "no reward after T0")
	_, found, err = c.app.RewardsKeeper.GetRewardSnapshot(c.ctx(), epoch+1, c.vals[0].val)
	require.NoError(t, err)
	require.True(t, found, "the validators that stayed are still decided")

	// Another live validator cannot leave by withdrawing all of its own stake.
	a := c.vals[0]
	res = c.deliverTx(a, stakingtypes.NewMsgUndelegate(a.addr.String(), a.val.String(), scnCoin(validatorSelfSCN)))
	requireTxError(t, res, vrtypes.ErrExitNotPossible)
	// Nor on the gov / group / ICA path, through the staking hook.
	err = c.deliverViaRouter(c.ctx(), stakingtypes.NewMsgUndelegate(a.addr.String(), a.val.String(), scnCoin(validatorSelfSCN)))
	require.ErrorIs(t, err, vrtypes.ErrExitNotPossible)
	c.requireInvariants()
}

// No way back on the paths the ante does not see (gov, group, the ICA host):
// since v0.12.0 the operator cannot delegate to its exited validator while the
// exit's own stake is held (the registry's BeforeDelegationCreated hook), so it
// has no self-delegation to unjail with; x/staking refuses a cancellation while
// the validator is jailed, and the hook would refuse one even if it were not
// (x/staking carries a cancellation out as a delegation). The registry's
// EndBlock backstop (EnforceEffectiveExits) stays behind it; its keeper test
// unjails a stubbed validator directly.
func TestNoWayBackOnTheRouterPathAfterT0(t *testing.T) {
	c := newTestChain(t, withFastRounds())
	v, t0 := exitAtBoundary(t, c)
	op := c.vals[2]

	ctx := c.ctx() // T0+1
	require.ErrorIs(t, c.delegate(ctx, op, v, scnInt(2_000)), vrtypes.ErrExitEffective)
	require.Error(t, c.deliverViaRouter(ctx, &slashingtypes.MsgUnjail{ValidatorAddr: v.String()}), "no self-delegation")
	// x/staking itself refuses a cancellation on a jailed validator, and the
	// operator cannot unjail; the hook is the second lock should it ever be
	// unjailed (a delegation, an unjail and a cancellation in one block).
	err := c.deliverViaRouter(ctx, stakingtypes.NewMsgCancelUnbondingDelegation(op.addr.String(), v.String(), t0, scnCoin(validatorSelfSCN)))
	require.ErrorIs(t, err, stakingtypes.ErrValidatorJailed)

	c.nextBlock(time.Second) // T0+1
	c.nextBlock(time.Second) // T0+2
	sv, err := c.app.StakingKeeper.GetValidator(c.ctx(), v)
	require.NoError(t, err)
	require.False(t, sv.IsBonded(), "left the set")
	md, _, err := c.app.ValidatorregistryKeeper.GetValidatorMetadata(c.ctx(), v)
	require.NoError(t, err)
	require.True(t, md.Exit.StakeHeld(), "the exit and its hold stand")
	c.requireInvariants()
}

// T0's own transactions run after its BeginBlock carried the exit out: they see
// the exit in effect and the validator jailed, still bonded until x/staking's
// EndBlock of T0. An unjail among them is refused in the ante.
func TestAnUnjailInT0ItselfIsRefused(t *testing.T) {
	c := newTestChain(t, withFastRounds())
	op := c.vals[2]
	v := op.val
	c.nextBlock(61 * 24 * time.Hour)
	t0 := c.requestExit(op)
	c.runTo(t0 - 1)
	require.True(t, c.exitOf(v).IsPending(), "the boundary block itself leaves it pending")
	res := c.deliverTx(op, &slashingtypes.MsgUnjail{ValidatorAddr: v.String()})
	require.Equal(t, t0, c.height)
	requireTxError(t, res, vrtypes.ErrExitEffective)
	require.Equal(t, t0, c.exitOf(v).EffectiveHeight)
	sv, err := c.app.StakingKeeper.GetValidator(c.ctx(), v)
	require.NoError(t, err)
	require.True(t, sv.IsJailed())
	require.Equal(t, stakingtypes.Unbonding, sv.Status, "out of x/staking's bonded set from T0's EndBlock")
	c.requireInvariants()
}

// Spec §4.5: queued stake is not placed on a validator that is leaving. The
// exit's own undelegation in T0's BeginBlock opens room under the global cap,
// and the queue fills in EndBlock: it must not place the waiting stake on the
// exited validator, at T0 or after. (A validator with a pending exit, still
// ACTIVE at the boundary, is skipped too: TestFillQueue_SkipsAPendingExit.)
func TestTheQueueDoesNotFillAValidatorThatExitsAtT0(t *testing.T) {
	c := newTestChain(t, withFastRounds(), fivePercent)
	filler, queuer := c.delegators[0], c.delegators[1]
	op := c.vals[2]
	c.nextBlock(61 * 24 * time.Hour) // the genesis lock-up has run out

	headroom, err := c.app.StakeengineKeeper.Headroom(c.ctx())
	require.NoError(t, err)
	res := c.deliverTx(filler, msgDelegate(filler.addr.String(), c.vals[0].val.String(), scnInt(100_000)))
	require.Equal(t, uint32(0), res.Code, res.Log)
	res = c.deliverTx(filler, msgDelegate(filler.addr.String(), c.vals[1].val.String(), headroom.Sub(scnInt(100_000))))
	require.Equal(t, uint32(0), res.Code, res.Log)
	res = c.deliverTx(queuer, c.routed(queuer, op.val, 10_000))
	require.Equal(t, uint32(0), res.Code, res.Log)
	require.Len(t, c.queue(), 1, "the global cap is full: the stake waits in the queue")

	t0 := c.leave(op)
	require.True(t, c.staked(queuer.addr, op.val).IsZero(), "nothing filled onto the validator at T0 (%d)", t0)
	c.nextBlock(time.Second)
	require.True(t, c.staked(queuer.addr, op.val).IsZero(), "nor after it left the set")
	require.Len(t, c.queue(), 1, "the queued stake keeps its place")
	c.requireInvariants()
}

// No cancellation after T0 (spec §1, §4.5): an exited validator cannot come
// back through MsgUnjail while its exit's unbonding runs — otherwise a return
// clears the exit, and with it the guard on MsgCancelUnbondingDelegation that
// keeps the exited stake from being pulled straight back. Once the unbonding
// has completed, a return works and clears the exit.
func TestAnExitedValidatorReturnsOnlyAfterItsStakeIsBack(t *testing.T) {
	c := newTestChain(t, withFastRounds())
	// Another delegator keeps the validator in x/staking after its own stake has
	// unbonded; without one, x/staking deletes it and a return is a fresh
	// registration.
	require.NoError(t, c.delegate(c.ctx(), c.delegators[0], c.vals[2].val, scnInt(1_000)))
	v, t0 := exitAtBoundary(t, c)
	op := c.vals[2]
	c.nextBlock(time.Second) // T0+1: x/staking moved it out in T0's EndBlock
	sv, err := c.app.StakingKeeper.GetValidator(c.ctx(), v)
	require.NoError(t, err)
	require.False(t, sv.IsBonded())

	res := c.deliverTx(op, msgDelegate(op.addr.String(), v.String(), scnInt(2_000)), &slashingtypes.MsgUnjail{ValidatorAddr: v.String()})
	requireTxError(t, res, vrtypes.ErrExitEffective)
	res = c.deliverTx(op, stakingtypes.NewMsgCancelUnbondingDelegation(op.addr.String(), v.String(), t0, scnCoin(validatorSelfSCN)))
	requireTxError(t, res, vrtypes.ErrExitEffective)

	// v0.12.0: the 21-day unbonding has matured but the own stake is held until
	// 50 days after the exit, and the way back stays closed until then.
	c.nextBlock(22 * 24 * time.Hour)
	c.nextBlock(time.Second)
	res = c.deliverTx(op, msgDelegate(op.addr.String(), v.String(), scnInt(2_000)), &slashingtypes.MsgUnjail{ValidatorAddr: v.String()})
	requireTxError(t, res, vrtypes.ErrExitEffective)

	c.nextBlock(vrtypes.ExitStakeReturnPeriod - 22*24*time.Hour) // past the return time
	c.nextBlock(time.Second)
	md, _, err := c.app.ValidatorregistryKeeper.GetValidatorMetadata(c.ctx(), v)
	require.NoError(t, err)
	require.True(t, md.Exit.StakeReturned, "the own stake is back")
	res = c.deliverTx(op, msgDelegate(op.addr.String(), v.String(), scnInt(2_000)), &slashingtypes.MsgUnjail{ValidatorAddr: v.String()})
	require.Equal(t, uint32(0), res.Code, res.Log)
	c.nextBlock(time.Second)
	sv, err = c.app.StakingKeeper.GetValidator(c.ctx(), v)
	require.NoError(t, err)
	require.True(t, sv.IsBonded(), "back in the set")
	md, _, err = c.app.ValidatorregistryKeeper.GetValidatorMetadata(c.ctx(), v)
	require.NoError(t, err)
	require.Nil(t, md.Exit, "a real return clears the exit")
	c.requireInvariants()
}

// A and B together have less than a third of the stake. The rotation at
// the boundary gives them more than a third of consensus power.
func TestExitUsesBoundaryRotation(t *testing.T) {
	c := newTestChain(t, withDoubleSignReady(), withFastRounds(), withSelection(2, 1, 1, "0.10"))
	c.nextBlock(61 * 24 * time.Hour)
	for _, op := range c.vals[:2] {
		r := c.deliverTx(op, stakingtypes.NewMsgUndelegate(op.addr.String(), op.val.String(), scnCoin(226000)))
		require.Zero(t, r.Code, r.Log)
	}
	c.runTo(28)
	c.setWarp(2, "70")
	c.runTo(30)
	c.submitGenesis(0, 1, 2)
	c.runTo(36)
	for _, op := range c.vals[:2] {
		r := c.deliverTx(op, &vrtypes.MsgRequestExit{Operator: op.addr.String()})
		require.Zero(t, r.Code, r.Log)
	}
	c.runTo(40)
	as := c.activeSet()
	require.Equal(t, int64(40), as.LastRotationHeight)
	by := c.activeByValidator(as)
	require.Greater(t, 3*(by[0].Power+by[1].Power), as.TotalPower)
	a, b, d := c.vals[0].val, c.vals[1].val, c.vals[2].val
	require.True(t, c.tokens(c.ctx(), a).Add(c.tokens(c.ctx(), b)).MulRaw(2).LT(c.tokens(c.ctx(), d)))
	require.NotNil(t, c.comet)
	c.runTo(44)
	require.True(t, c.exitOf(a).IsEffective())
	require.True(t, c.exitOf(b).IsPending())
	c.requireSelectionInvariant()
}
