package app

import (
	"fmt"
	"testing"
	"time"

	"cosmossdk.io/log"
	"cosmossdk.io/math"
	abci "github.com/cometbft/cometbft/abci/types"
	dbm "github.com/cosmos/cosmos-db"
	"github.com/cosmos/cosmos-sdk/baseapp"
	"github.com/cosmos/cosmos-sdk/client/flags"
	simtestutil "github.com/cosmos/cosmos-sdk/testutil/sims"
	sdk "github.com/cosmos/cosmos-sdk/types"
	slashingtypes "github.com/cosmos/cosmos-sdk/x/slashing/types"
	stakingtypes "github.com/cosmos/cosmos-sdk/x/staking/types"
	"github.com/stretchr/testify/require"

	vrtypes "github.com/saicon-network/saicon/chain/x/validatorregistry/types"
)

// The 50-day return of an exit's own stake (ADR-0017, project decision
// 2026-12-03, v0.12.0) on the full app, with block time moved by days: x/staking
// creates the exit's unbonding entry at T0 (the first block after the epoch
// boundary, in its BeginBlock) and holds it; the entry matures at
// T0 + 21 days and stays held; the registry releases it at the first block at or
// past T0 + 50 days. Everything goes through the real ante handler, message
// router, staking hooks, x/evidence and EndBlockers.

// requestExit has op's operator request an exit in a block of its own and
// returns the height at which it takes effect: T0, the first block after the
// next epoch boundary.
func (c *testChain) requestExit(op acct) int64 {
	c.t.Helper()
	res := c.deliverTx(op, &vrtypes.MsgRequestExit{Operator: op.addr.String()})
	require.Equal(c.t, uint32(0), res.Code, res.Log)
	return (c.height/fastEpoch+1)*fastEpoch + 1
}

// to finalizes one block whose time is tm and returns its response.
func (c *testChain) to(tm time.Time) *abci.ResponseFinalizeBlock {
	c.t.Helper()
	require.True(c.t, tm.After(c.time), "%s is not after the last block's time %s", tm, c.time)
	return c.nextBlock(tm.Sub(c.time))
}

func (c *testChain) exitOf(v sdk.ValAddress) *vrtypes.ValidatorExit {
	c.t.Helper()
	md, found, err := c.app.ValidatorregistryKeeper.GetValidatorMetadata(c.ctx(), v)
	require.NoError(c.t, err)
	require.True(c.t, found)
	return md.Exit
}

// ownEntry is the operator's own unbonding entry from v that carries id, or
// false when there is none.
func (c *testChain) ownEntry(op acct, v sdk.ValAddress, id uint64) (stakingtypes.UnbondingDelegationEntry, bool) {
	c.t.Helper()
	ubd, err := c.app.StakingKeeper.GetUnbondingDelegation(c.ctx(), op.addr, v)
	if err != nil {
		require.ErrorIs(c.t, err, stakingtypes.ErrNoUnbondingDelegation)
		return stakingtypes.UnbondingDelegationEntry{}, false
	}
	for _, e := range ubd.Entries {
		if e.UnbondingId == id {
			return e, true
		}
	}
	return stakingtypes.UnbondingDelegationEntry{}, false
}

// returnedEvents lists the validator_exit_stake_returned events of a block as
// validator -> amount.
func returnedEvents(res *abci.ResponseFinalizeBlock) map[string]string {
	out := map[string]string{}
	for _, e := range res.Events {
		if e.Type != vrtypes.EventTypeExitStakeReturned {
			continue
		}
		var v, a string
		for _, attr := range e.Attributes {
			switch attr.Key {
			case vrtypes.AttributeKeyValidator:
				v = attr.Value
			case vrtypes.AttributeKeyAmount:
				a = attr.Value
			}
		}
		out[v] = a
	}
	return out
}

// requireHeld checks that v's exit still holds its own stake: the exit says so,
// and x/staking's entry is there with its hold.
func (c *testChain) requireHeld(op acct, v sdk.ValAddress, balance math.Int, msg string) {
	c.t.Helper()
	e := c.exitOf(v)
	require.True(c.t, e.StakeHeld(), msg)
	entry, ok := c.ownEntry(op, v, e.UnbondingId)
	require.True(c.t, ok, "%s: the entry is there", msg)
	require.True(c.t, entry.OnHold(), "%s: the entry is held", msg)
	require.Equal(c.t, balance, entry.Balance, msg)
}

// C1. An exit at T0: not returned at day 20, 21 (the entry has matured but is
// held) or 49; returned at day 50, to the nanoscn. A delegator of the same
// validator who unbonds in the boundary block is paid at day 21 as always.
func TestTheOwnStakeComesBack50DaysAfterT0(t *testing.T) {
	c := newTestChain(t, withFastRounds())
	op, d := c.vals[2], c.delegators[0]
	v := op.val
	c.nextBlock(61 * 24 * time.Hour) // the genesis lock-up has run out
	res := c.deliverTx(d, msgDelegate(d.addr.String(), v.String(), scnInt(1_000)))
	require.Equal(t, uint32(0), res.Code, res.Log)

	h := c.requestExit(op)
	c.runTo(h - 1)
	// The delegator's undelegation goes into T0 itself, after the exit's.
	res = c.deliverTx(d, stakingtypes.NewMsgUndelegate(d.addr.String(), v.String(), scnCoin(1_000)))
	require.Equal(t, uint32(0), res.Code, res.Log)
	require.Equal(t, h, c.height)

	e := c.exitOf(v)
	require.True(t, e.IsEffective())
	require.Equal(t, h, e.EffectiveHeight)
	t0 := e.EffectiveTime
	require.Equal(t, c.time, t0)
	require.Equal(t, t0.Add(50*24*time.Hour), e.StakeReturnTime, "T0 + 50 days")
	require.Equal(t, scnInt(validatorSelfSCN), e.UnbondedAmount)
	require.False(t, e.StakeReturned)
	c.requireHeld(op, v, scnInt(validatorSelfSCN), "T0")
	require.Equal(t, t0.Add(21*24*time.Hour), e.UnbondingCompleteTime, "x/staking's 21 days")

	// The delegator's entry of the same block is not held.
	dUbd, err := c.app.StakingKeeper.GetUnbondingDelegation(c.ctx(), d.addr, v)
	require.NoError(t, err)
	require.Len(t, dUbd.Entries, 1)
	require.False(t, dUbd.Entries[0].OnHold(), "only the exit's own entry is held")

	held, err := c.app.ValidatorregistryKeeper.HeldExits(c.ctx())
	require.NoError(t, err)
	require.Len(t, held, 1)

	opBal, dBal := c.balance(op.addr), c.balance(d.addr)

	c.to(t0.Add(20 * 24 * time.Hour))
	c.requireHeld(op, v, scnInt(validatorSelfSCN), "day 20")
	require.Equal(t, opBal, c.balance(op.addr), "day 20: nothing back")
	require.Equal(t, dBal, c.balance(d.addr), "day 20: the delegator waits too")

	c.to(t0.Add(21 * 24 * time.Hour))
	c.requireHeld(op, v, scnInt(validatorSelfSCN), "day 21: matured but held")
	require.Equal(t, opBal, c.balance(op.addr), "day 21: nothing back")
	require.Equal(t, dBal.Add(scnInt(1_000)), c.balance(d.addr), "day 21: the delegator is paid")
	c.requireInvariants()

	c.to(t0.Add(49 * 24 * time.Hour))
	c.requireHeld(op, v, scnInt(validatorSelfSCN), "day 49")
	require.Equal(t, opBal, c.balance(op.addr), "day 49: nothing back")

	c.to(t0.Add(50*24*time.Hour - time.Second))
	c.requireHeld(op, v, scnInt(validatorSelfSCN), "one second before")

	res50 := c.to(t0.Add(50 * 24 * time.Hour))
	e = c.exitOf(v)
	require.True(t, e.StakeReturned, "day 50")
	require.Equal(t, t0.Add(50*24*time.Hour), e.StakeReturnedTime)
	require.Equal(t, opBal.Add(scnInt(validatorSelfSCN)), c.balance(op.addr), "exactly the own stake")
	_, ok := c.ownEntry(op, v, e.UnbondingId)
	require.False(t, ok, "the entry is gone")
	require.Equal(t, map[string]string{v.String(): scnInt(validatorSelfSCN).String()}, returnedEvents(res50))
	held, err = c.app.ValidatorregistryKeeper.HeldExits(c.ctx())
	require.NoError(t, err)
	require.Empty(t, held)

	c.nextBlock(time.Second)
	require.Equal(t, opBal.Add(scnInt(validatorSelfSCN)), c.balance(op.addr), "paid once")
	c.requireInvariants()
}

// C3. A double-sign at T0-1 proven at day 10 slashes the held entry; the slashed
// balance is what comes back at day 50.
func TestADoubleSignBeforeT0SlashesTheHeldEntry(t *testing.T) {
	c := newTestChain(t, withFastRounds(), withDoubleSignReady())
	op := c.vals[2]
	v := op.val
	c.nextBlock(61 * 24 * time.Hour)
	h := c.requestExit(op)
	c.runTo(h - 1)
	o := c.offenceNow(2) // a duplicate vote at T0-1
	require.Equal(t, h-1, o.height)
	c.runTo(h)
	e := c.exitOf(v)
	t0 := e.EffectiveTime
	opBal := c.balance(op.addr)

	c.to(t0.Add(10*24*time.Hour - time.Second))
	c.misbehave(o)                                                         // day 10
	slashed := scnInt(validatorSelfSCN).Sub(scnInt(validatorSelfSCN / 10)) // double-sign fraction 0.10
	c.requireHeld(op, v, slashed, "slashed and still held")
	info, err := c.app.SlashingKeeper.GetValidatorSigningInfo(c.ctx(), sdk.ConsAddress(c.consKeys[2].PubKey().Address()))
	require.NoError(t, err)
	require.True(t, info.Tombstoned)
	c.requireInvariants()

	res := c.to(t0.Add(50 * 24 * time.Hour))
	require.True(t, c.exitOf(v).StakeReturned)
	require.Equal(t, opBal.Add(slashed), c.balance(op.addr), "the slashed balance comes back")
	require.Equal(t, slashed.String(), returnedEvents(res)[v.String()])
	c.requireInvariants()
}

// After the entry matures the evidence window (the unbonding period, as
// applyEvidenceWindow sets it) has passed too, and x/evidence ignores a
// double-sign that old. x/staking itself does not skip a mature entry that is
// held: SlashUnbondingDelegation skips only an entry that is mature and not on
// hold, so the window is what protects the held stake after day 21.
func TestAfterTheEvidenceWindowTheHeldEntryIsNotSlashed(t *testing.T) {
	c := newTestChain(t, withFastRounds(), withDoubleSignReady())
	op, d := c.vals[2], c.delegators[0]
	v := op.val
	c.nextBlock(61 * 24 * time.Hour)
	// The harness makes one block per jump of days, so the block limit of the
	// window is set to one block and the time limit decides, as it does on a
	// live chain (evidenceWindow sizes the block limit for 6-second blocks).
	ctx := c.ctx()
	p := consensusParams(t, c, ctx)
	p.Evidence.MaxAgeNumBlocks = 1
	p.Evidence.MaxAgeDuration = 21 * 24 * time.Hour
	setConsensusParams(t, c, ctx, p)
	// Another delegator keeps the validator in x/staking, so the evidence finds
	// it unbonding rather than removed.
	res := c.deliverTx(d, msgDelegate(d.addr.String(), v.String(), scnInt(1_000)))
	require.Equal(t, uint32(0), res.Code, res.Log)

	h := c.requestExit(op)
	c.runTo(h - 1)
	o := c.offenceNow(2)
	c.runTo(h)
	e := c.exitOf(v)
	t0 := e.EffectiveTime
	ubdBefore, err := c.app.StakingKeeper.GetUnbondingDelegation(c.ctx(), op.addr, v)
	require.NoError(t, err)

	// The entry and the validator's own unbonding both began at T0, so both
	// mature in the first block at or past T0 + 21 days. The evidence goes into
	// that very block, whose x/evidence BeginBlock still finds the validator
	// unbonding (x/staking's EndBlock completes it afterwards): only the window
	// can refuse it.
	c.to(t0.Add(21*24*time.Hour - 500*time.Millisecond))
	sv, err := c.app.StakingKeeper.GetValidator(c.ctx(), v)
	require.NoError(t, err)
	require.Equal(t, stakingtypes.Unbonding, sv.Status)
	c.requireHeld(op, v, scnInt(validatorSelfSCN), "about to mature")

	// x/staking would slash it in that block: probed at its time in a cache
	// context, nothing written.
	probe, _ := c.ctx().CacheContext()
	require.True(t, probe.BlockTime().After(t0.Add(21*24*time.Hour)), "the probe is past the entry's maturity")
	amt, err := c.app.StakingKeeper.SlashUnbondingDelegation(probe, ubdBefore, o.height, math.LegacyNewDecWithPrec(1, 1))
	require.NoError(t, err)
	require.Equal(t, scnInt(validatorSelfSCN/10), amt, "a mature held entry is still slashable in x/staking")

	c.misbehave(o) // proven after the window, in the block the entry matures
	c.requireHeld(op, v, scnInt(validatorSelfSCN), "matured, held")
	c.requireHeld(op, v, scnInt(validatorSelfSCN), "too old: ignored")
	info, err := c.app.SlashingKeeper.GetValidatorSigningInfo(c.ctx(), sdk.ConsAddress(c.consKeys[2].PubKey().Address()))
	require.NoError(t, err)
	require.False(t, info.Tombstoned)

	opBal := c.balance(op.addr)
	c.to(t0.Add(50 * 24 * time.Hour))
	require.Equal(t, opBal.Add(scnInt(validatorSelfSCN)), c.balance(op.addr))
	c.requireInvariants()
}

// C4. Cancel-unbonding and unjail are refused through the ante while the stake
// is held — before the entry matures (day 10) and after (day 30) — and the way
// back opens only once the stake is returned.
func TestCancelAndUnjailAreRefusedUntilTheStakeIsBack(t *testing.T) {
	c := newTestChain(t, withFastRounds())
	op, d := c.vals[2], c.delegators[0]
	v := op.val
	c.nextBlock(61 * 24 * time.Hour)
	// Another delegator keeps the validator in x/staking, so there is something
	// to unjail.
	res := c.deliverTx(d, msgDelegate(d.addr.String(), v.String(), scnInt(1_000)))
	require.Equal(t, uint32(0), res.Code, res.Log)
	h := c.requestExit(op)
	c.runTo(h)
	t0 := c.exitOf(v).EffectiveTime

	for _, day := range []time.Duration{10, 30} {
		c.to(t0.Add(day*24*time.Hour - time.Second))
		res = c.deliverTx(op, stakingtypes.NewMsgCancelUnbondingDelegation(op.addr.String(), v.String(), h, scnCoin(validatorSelfSCN)))
		requireTxError(t, res, vrtypes.ErrExitEffective)
		res = c.deliverTx(op, stakingtypes.NewMsgCancelUnbondingDelegation(op.addr.String(), v.String(), h, scnCoin(1)))
		requireTxError(t, res, vrtypes.ErrExitEffective)
		res = c.deliverTx(op, &slashingtypes.MsgUnjail{ValidatorAddr: v.String()})
		requireTxError(t, res, vrtypes.ErrExitEffective)
		// A self-delegation to unjail with is refused on its own, too.
		res = c.deliverTx(op, msgDelegate(op.addr.String(), v.String(), scnInt(2_000)))
		requireTxError(t, res, vrtypes.ErrExitEffective)
		c.requireHeld(op, v, scnInt(validatorSelfSCN), fmt.Sprintf("day %d", day))
	}

	c.to(t0.Add(50 * 24 * time.Hour))
	require.True(t, c.exitOf(v).StakeReturned)
	res = c.deliverTx(op, msgDelegate(op.addr.String(), v.String(), scnInt(2_000)), &slashingtypes.MsgUnjail{ValidatorAddr: v.String()})
	require.Equal(t, uint32(0), res.Code, res.Log)
	c.nextBlock(time.Second)
	sv, err := c.app.StakingKeeper.GetValidator(c.ctx(), v)
	require.NoError(t, err)
	require.True(t, sv.IsBonded(), "back in the set")
	require.Nil(t, c.exitOf(v), "a real return clears the exit")
	c.requireInvariants()
}

// C5. A zero-height export and import at day 30 keeps the hold, and the stake
// still comes back at T0 + 50 days. x/staking's InitGenesis restores the entry
// with its unbonding id and hold count but not the id index (nor the id
// counter), so the release indexes the entry again before releasing it.
func TestTheHoldSurvivesAZeroHeightRestart(t *testing.T) {
	c := newTestChain(t, withFastRounds())
	v, _ := exitAtBoundary(t, c)
	op := c.vals[2]
	e := c.exitOf(v)
	t0 := e.EffectiveTime
	c.to(t0.Add(30 * 24 * time.Hour))
	c.requireHeld(op, v, scnInt(validatorSelfSCN), "day 30, before the export")
	opBal := c.balance(op.addr)

	exported, err := c.app.ExportAppStateAndValidators(true, nil, nil)
	require.NoError(t, err)
	fresh := New(log.NewNopLogger(), dbm.NewMemDB(), nil, true,
		simtestutil.AppOptionsMap{flags.FlagHome: t.TempDir()}, baseapp.SetChainID(testChainID))
	_, err = fresh.InitChain(&abci.RequestInitChain{
		ChainId:         testChainID,
		Time:            c.time,
		InitialHeight:   1,
		ConsensusParams: &exported.ConsensusParams,
		AppStateBytes:   exported.AppState,
	})
	require.NoError(t, err)
	f := &testChain{
		t: t, app: fresh, vals: c.vals, fourth: c.fourth, delegators: c.delegators, consKeys: c.consKeys,
		height: 0, time: c.time,
	}
	f.nextBlock(time.Second)

	got := f.exitOf(v)
	require.True(t, got.StakeHeld(), "the exit record came through")
	require.Equal(t, e.UnbondingId, got.UnbondingId)
	require.Equal(t, e.StakeReturnTime, got.StakeReturnTime)
	f.requireHeld(op, v, scnInt(validatorSelfSCN), "after the import: the entry keeps its id and its hold")
	_, err = fresh.StakingKeeper.GetUnbondingDelegationByUnbondingID(f.ctx(), e.UnbondingId)
	require.Error(t, err, "x/staking's InitGenesis does not restore the unbonding-id index")
	msg, broken := fresh.ValidatorregistryKeeper.ExitStakeHoldInvariant(f.ctx())
	require.False(t, broken, msg)
	require.Equal(t, opBal, f.balance(op.addr))

	f.to(t0.Add(50*24*time.Hour - time.Second))
	f.requireHeld(op, v, scnInt(validatorSelfSCN), "one second before")
	res := f.to(t0.Add(50 * 24 * time.Hour))
	require.True(t, f.exitOf(v).StakeReturned)
	require.Equal(t, opBal.Add(scnInt(validatorSelfSCN)), f.balance(op.addr), "exactly the own stake, after the restart")
	require.Equal(t, scnInt(validatorSelfSCN).String(), returnedEvents(res)[v.String()])
	f.requireInvariants()
}

// C6. Two exits at one boundary: both held from the same T0, both returned in
// the same block 50 days later, each to the nanoscn.
func TestTwoExitsAtOneBoundary(t *testing.T) {
	c := newTestChain(t, withFastRounds())
	fifth := newAcct("fifth")
	c.fundAccount(c.delegators[3], fifth.addr, 20_000)
	require.Equal(t, uint32(0), c.createValidatorTx(c.fourth, "fourth", 2_000).Code)
	require.Equal(t, uint32(0), c.createValidatorTx(fifth, "fifth", 2_000).Code)
	for c.height%fastEpoch >= fastEpoch-2 { // both requests in the same epoch
		c.nextBlock(time.Second)
	}
	h := c.requestExit(c.fourth)
	require.Equal(t, h, c.requestExit(fifth))
	c.runTo(h)

	e4, e5 := c.exitOf(c.fourth.val), c.exitOf(fifth.val)
	require.Equal(t, h, e4.EffectiveHeight)
	require.Equal(t, h, e5.EffectiveHeight)
	require.Equal(t, e4.StakeReturnTime, e5.StakeReturnTime)
	require.NotEqual(t, e4.UnbondingId, e5.UnbondingId)
	c.requireHeld(c.fourth, c.fourth.val, scnInt(2_000), "D")
	c.requireHeld(fifth, fifth.val, scnInt(2_000), "E")
	held, err := c.app.ValidatorregistryKeeper.HeldExits(c.ctx())
	require.NoError(t, err)
	require.Len(t, held, 2)
	b4, b5 := c.balance(c.fourth.addr), c.balance(fifth.addr)

	res := c.to(e4.StakeReturnTime)
	require.True(t, c.exitOf(c.fourth.val).StakeReturned)
	require.True(t, c.exitOf(fifth.val).StakeReturned)
	require.Equal(t, b4.Add(scnInt(2_000)), c.balance(c.fourth.addr))
	require.Equal(t, b5.Add(scnInt(2_000)), c.balance(fifth.addr))
	require.Equal(t, map[string]string{
		c.fourth.val.String(): scnInt(2_000).String(),
		fifth.val.String():    scnInt(2_000).String(),
	}, returnedEvents(res))
	c.requireInvariants()
}

// C7. A legacy-locked validator (a genesis record with the 60-day lock-up from
// before the upgrade) cannot exit while locked; once the lock expires it exits
// and its own stake is held for 50 days from its own T0, not from the lock.
func TestALegacyLockedValidatorExitsAfterItsLockAndGets50Days(t *testing.T) {
	c := newTestChain(t, withFastRounds())
	op := c.vals[1]
	md, _, err := c.app.ValidatorregistryKeeper.GetValidatorMetadata(c.ctx(), op.val)
	require.NoError(t, err)
	require.Equal(t, int64(lockupSeconds), md.LockupDurationSeconds, "a legacy lock-up")

	res := c.deliverTx(op, &vrtypes.MsgRequestExit{Operator: op.addr.String()})
	requireTxError(t, res, vrtypes.ErrLockupActive)

	c.nextBlock(61 * 24 * time.Hour)
	h := c.leave(op)
	e := c.exitOf(op.val)
	require.Equal(t, h, e.EffectiveHeight)
	require.Equal(t, e.EffectiveTime.Add(50*24*time.Hour), e.StakeReturnTime)
	c.requireHeld(op, op.val, scnInt(validatorSelfSCN), "T0")
	bal := c.balance(op.addr)

	c.to(e.StakeReturnTime.Add(-time.Second))
	c.requireHeld(op, op.val, scnInt(validatorSelfSCN), "day 50 minus a second")
	c.to(e.StakeReturnTime)
	require.True(t, c.exitOf(op.val).StakeReturned)
	require.Equal(t, bal.Add(scnInt(validatorSelfSCN)), c.balance(op.addr))
	c.requireInvariants()
}

// An operator's ordinary undelegation (part of its own stake, no exit) is never
// held: it is paid at day 21.
func TestAnOrdinaryOwnUndelegationIsNotHeld(t *testing.T) {
	c := newTestChain(t, withFastRounds())
	op := c.vals[0]
	c.nextBlock(61 * 24 * time.Hour)
	res := c.deliverTx(op, stakingtypes.NewMsgUndelegate(op.addr.String(), op.val.String(), scnCoin(1_000)))
	require.Equal(t, uint32(0), res.Code, res.Log)
	ubd, err := c.app.StakingKeeper.GetUnbondingDelegation(c.ctx(), op.addr, op.val)
	require.NoError(t, err)
	require.Len(t, ubd.Entries, 1)
	require.False(t, ubd.Entries[0].OnHold())
	bal := c.balance(op.addr)
	c.to(ubd.Entries[0].CompletionTime)
	require.Equal(t, bal.Add(scnInt(1_000)), c.balance(op.addr), "paid at day 21")
	c.requireInvariants()
}
