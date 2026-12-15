package app

import (
	"bytes"
	"encoding/json"
	"sort"
	"strings"
	"testing"
	"time"

	"cosmossdk.io/math"
	abci "github.com/cometbft/cometbft/abci/types"
	"github.com/cosmos/cosmos-sdk/codec"
	stakingtypes "github.com/cosmos/cosmos-sdk/x/staking/types"
	"github.com/stretchr/testify/require"

	selectiontypes "github.com/saicon-network/saicon/chain/x/selection/types"
)

// S11 W3b: what the consensus set does when a step cannot keep the set it
// holds: a failed step, a set none of whose validators stays, and x/staking
// bonding no validator at all. Every block carries a last commit from the set
// CometBFT holds (cometset_test.go), so a block the online validators could
// not have committed fails the test.

// valName is the consensus key name of genesis validator idx.
func valName(idx int) string { return string(rune('A' + idx)) }

// haltingDoubleSign is haltingBlock whose misbehaviour is genesis validator
// idx's double-sign of the last block: x/slashing jails it and x/staking
// unbonds it in the same block. Since v0.12.0 (ADR-0017) an operator cannot
// take out its whole stake outside an exit, and the last bonded validator's
// exit is deferred, so on a one-validator chain jailing is how x/staking comes
// to bond no validator.
func (c *testChain) haltingDoubleSign(idx int) (*abci.ResponseFinalizeBlock, error) {
	c.t.Helper()
	return c.haltingBlockWith(time.Second, c.misbehaviour(c.offenceNow(idx)))
}

// ejectOnlyChain is the reviewer's W3b-F1 chain: from cOutOfConsensus, C's
// node is off and x/selection is switched off, so block 101 moves toward the
// stock set: A and B keep their stock power, and C enters as the exempt
// entrant limited to a quarter of the power, two thirds of A's.
func ejectOnlyChain(t *testing.T) *testChain {
	t.Helper()
	c := cOutOfConsensus(t)
	c.comet.setOffline("C", true)
	c.setSelectionParams(func(p *selectiontypes.Params) { p.Enabled = false })
	c.nextBlock(time.Second) // 101
	c.comet.requireNames("A", "B", "C")
	require.True(t, c.comet.isUnwatched("C"))
	require.Equal(t, int64(2*stockPower/3), c.comet.power("C"))
	require.Equal(t, "0.250000000000000000", c.comet.unwatchedShare().String())
	return c
}

// W3b-F1. In a block whose full step fails, B is jailed: the eject-only step
// removes B and limits C, which has not signed, to a quarter of what is left
// (a third of A's power), so A alone commits every block. Before the fix C
// kept two fifths of the set and the chain stalled.
func TestS11EjectOnlyKeepsTheUnwatchedWithinTheCap(t *testing.T) {
	c := ejectOnlyChain(t)
	require.NoError(t, c.app.SelectionKeeper.State.Remove(c.ctx()))
	res := c.doubleSign(1) // 102: the step cannot read its state
	requireOnlyOne(t, res, selectiontypes.EventTypeStepFailed)
	require.Equal(t, map[int]int64{1: 0, 2: stockPower / 3}, c.updatesByValidator(res))
	c.comet.requireNames("A", "C")
	require.True(t, c.comet.isUnwatched("C"))
	require.Equal(t, "0.250000000000000000", c.comet.unwatchedShare().String())

	// The step keeps failing and nothing more leaves: the set stays.
	res = c.nextBlock(time.Second) // 103
	requireOnlyOne(t, res, selectiontypes.EventTypeStepFailed)
	require.Empty(t, res.ValidatorUpdates)
	c.requireAlive()
}

// W3b-F1. The same block with the state back at once: the full step runs
// again, C stays limited while its node is off, and A alone commits every
// block.
func TestS11EjectOnlyBlockNeverStallsTheChain(t *testing.T) {
	c := ejectOnlyChain(t)
	st := c.selectionState()
	require.NoError(t, c.app.SelectionKeeper.State.Remove(c.ctx()))
	res := c.doubleSign(1) // 102
	requireOnlyOne(t, res, selectiontypes.EventTypeStepFailed)
	require.NoError(t, c.app.SelectionKeeper.State.Set(c.ctx(), st))
	for i := 0; i < 5; i++ {
		res = c.nextBlock(time.Second)
		require.Empty(t, eventsOf(res, selectiontypes.EventTypeStepFailed))
		require.Equal(t, int64(stockPower/3), c.comet.power("C"), "height %d", c.height)
	}
	c.comet.requireNames("A", "C")
	c.requireSelectionInvariant()
}

// requireNoBondedValidator checks the block in which A, the only validator,
// was jailed: x/staking bonds no validator, x/selection removes A and says
// why, and CometBFT refuses the empty set, as it refuses x/staking's own
// updates on a stock chain. The chain stops at this block, as it did before
// v0.12.0 (S11 W3b-F2).
func requireNoBondedValidator(t *testing.T, c *testChain, res *abci.ResponseFinalizeBlock, refused error) {
	t.Helper()
	v, err := c.app.StakingKeeper.GetValidator(c.ctx(), c.vals[0].val)
	require.NoError(t, err)
	require.False(t, v.IsBonded())
	require.Equal(t, map[int]int64{0: 0}, c.updatesByValidator(res))
	ev := requireOnlyOne(t, res, selectiontypes.EventTypeNoBondedValidator)
	require.Equal(t, c.vals[0].val.String(), attrOf(ev, selectiontypes.AttributeKeyRemoved))
	require.ErrorContains(t, refused, "empty set")
	held := 0
	require.NoError(t, c.app.SelectionLedger.Mirror.Walk(c.ctx(), nil, func([]byte, selectiontypes.ConsensusValidator) (bool, error) {
		held++
		return false, nil
	}))
	require.Zero(t, held, "x/selection wrote the removal of every validator")
}

// oneValidatorChain is a chain whose only validator is A.
func oneValidatorChain(t *testing.T, selection ...uint32) *testChain {
	t.Helper()
	opts := []func(codec.Codec, map[string]json.RawMessage){withFastRounds(), withDoubleSignReady(), withOnlyValidatorA(testCapFloorSCN)}
	if len(selection) > 0 {
		opts = append(opts, withSelection(selection[0], 0, 1, "0.25"))
	}
	c := newTestChain(t, opts...)
	c.comet.signing = true
	return c
}

// W3b-F2, the reviewer's kept-set probe turned around: in stock mode A is
// jailed, and the block removes it.
func TestS11NoBondedValidatorStopsTheChainAsAStockChainStops(t *testing.T) {
	c := oneValidatorChain(t)
	c.runTo(5)
	require.Equal(t, selectiontypes.Mode_MODE_STOCK, c.selectionState().Mode)
	logs := captureBlockLogs(t, c.app)
	res, refused := c.haltingDoubleSign(0) // 6
	require.Empty(t, eventsOf(res, selectiontypes.EventTypeStepFailed))
	requireNoBondedValidator(t, c, res, refused)
	require.Contains(t, logs.String(), "x/staking bonds no validator")
}

// W3b-F2 through the eject-only step: the full step fails in the same block.
func TestS11NoBondedValidatorStopsTheChainFromTheEjectOnlyStep(t *testing.T) {
	c := oneValidatorChain(t)
	c.runTo(5)
	require.NoError(t, c.app.SelectionKeeper.State.Remove(c.ctx()))
	res, refused := c.haltingDoubleSign(0) // 6
	requireOnlyOne(t, res, selectiontypes.EventTypeStepFailed)
	requireNoBondedValidator(t, c, res, refused)
}

// W3b-F2 from selected mode: A holds the one seat; its seat is ejected, the
// module moves to the stock set, and x/staking bonds no validator.
func TestS11NoBondedValidatorStopsTheChainFromSelectedMode(t *testing.T) {
	c := oneValidatorChain(t, 1)
	c.runTo(30)
	c.submitGenesis(0) // 31
	c.runTo(42)
	rec := c.rotationOf(2)
	require.Equal(t, selectiontypes.RotationOutcome_ROTATION_OUTCOME_APPLIED, rec.Outcome, rec.Reason)
	require.Equal(t, selectiontypes.Mode_MODE_SELECTED, c.selectionState().Mode)
	c.runTo(45)
	res, refused := c.haltingDoubleSign(0) // 46
	ej := requireOnlyOne(t, res, selectiontypes.EventTypeSeatEjected)
	require.Equal(t, selectiontypes.ReasonJailed, attrOf(ej, selectiontypes.AttributeKeyReason))
	st := c.selectionState()
	require.Equal(t, selectiontypes.Mode_MODE_STOCK, st.Mode)
	require.Equal(t, "seats below min_seats", st.ModeReason)
	requireNoBondedValidator(t, c, res, refused)
}

// oneSeatChain is DevNet's shape: B holds the one seat CometBFT holds, and A
// and C are bonded in x/staking but out of CometBFT. Round 2 seats all three
// (min_seats 1, cap a quarter); A's and C's seats are then ejected for
// non-compliance at block 41, and their compliance is restored, so nothing but
// a rotation would seat them again.
func oneSeatChain(t *testing.T) *testChain {
	t.Helper()
	c := newTestChain(t, withDoubleSignReady(), withFastRounds(), withSelection(2, 1, 1, "0.25"))
	c.comet.signing = true
	c.selectAtForty()
	c.setCompliant(0, false)
	c.setCompliant(2, false)
	res := c.nextBlock(time.Second) // 41
	require.Len(t, eventsOf(res, selectiontypes.EventTypeSeatEjected), 2)
	c.setCompliant(0, true)
	c.setCompliant(2, true)
	c.runTo(45)
	c.comet.requireNames("B")
	require.Equal(t, selectiontypes.Mode_MODE_SELECTED, c.selectionState().Mode)
	for _, i := range []int{0, 2} {
		v, err := c.app.StakingKeeper.GetValidator(c.ctx(), c.vals[i].val)
		require.NoError(t, err)
		require.True(t, v.IsBonded(), "%s is in x/staking's set", valName(i))
	}
	return c
}

// requireReplaced checks the block in which B, the last validator CometBFT
// holds, leaves: the module moves to the stock set, and since no validator
// held stays, A and C are seated in full at their stock power rather than one
// at a time (S11 W3b-F3). Neither has signed yet; both sign the blocks they
// hold, and the chain goes on.
func requireReplaced(t *testing.T, c *testChain, res *abci.ResponseFinalizeBlock) {
	t.Helper()
	ej := requireOnlyOne(t, res, selectiontypes.EventTypeSeatEjected)
	require.Equal(t, c.vals[1].val.String(), attrOf(ej, selectiontypes.AttributeKeyValidator))
	require.Equal(t, selectiontypes.ReasonJailed, attrOf(ej, selectiontypes.AttributeKeyReason))
	st := c.selectionState()
	require.Equal(t, selectiontypes.Mode_MODE_STOCK, st.Mode)
	require.Equal(t, "seats below min_seats", st.ModeReason)
	ev := requireOnlyOne(t, res, selectiontypes.EventTypeStockStep)
	require.Equal(t, "true", attrOf(ev, selectiontypes.AttributeKeyReplaced))
	require.Empty(t, attrOf(ev, selectiontypes.AttributeKeyExempt))
	require.Empty(t, attrOf(ev, selectiontypes.AttributeKeyDeferred))
	require.Equal(t, map[int]int64{0: stockPower, 1: 0, 2: stockPower}, c.updatesByValidator(res))
	requireSetReplaced(t, res, "stock step", c.vals[0].val.String(), c.vals[2].val.String())
	c.comet.requireNames("A", "C")
	require.Equal(t, "1.000000000000000000", c.comet.unwatchedShare().String())

	c.runTo(c.height + 3) // A and C sign the first block they hold
	require.False(t, c.comet.isUnwatched("A"))
	require.False(t, c.comet.isUnwatched("C"))
	c.requireAlive()
	c.requireSelectionInvariant()
	got := c.activeSet()
	require.Empty(t, got.Pending)
	for _, e := range got.Validators {
		require.True(t, e.Signed, e.OperatorAddress)
	}
}

// W3b-F3 on DevNet's shape: the seated validator double-signs and is jailed.
func TestS11LastSeatJailedSeatsTheStockSetInFull(t *testing.T) {
	c := oneSeatChain(t)
	res := c.doubleSign(1) // 46
	requireReplaced(t, c, res)
}

// W3b-F3 on DevNet's shape: the seated validator leaves by an exit (ADR-0017)
// after the lock-up. W1's "the last bonded validator never leaves" counts
// x/staking's bonded set, A, B and C, so B's exit goes although B is the only
// validator CometBFT holds. While it is pending B keeps its seat; at T0, the
// block after the boundary, x/stakeengine undelegates B's own stake, x/staking
// jails a validator whose self-delegation falls below its minimum and unbonds
// it, and x/selection seats A and C in full in the same block.
func TestS11LastSeatExitSeatsTheStockSetInFull(t *testing.T) {
	c := oneSeatChain(t)
	c.nextBlock(61 * 24 * time.Hour) // 46: past the 60-day lock-up
	t0 := c.requestExit(c.vals[1])   // 47
	require.Equal(t, int64(51), t0)
	c.runTo(t0 - 1)
	c.comet.requireNames("B")
	require.True(t, c.exitOf(c.vals[1].val).IsPending(), "nothing happens up to the boundary")
	res := c.nextBlock(time.Second) // T0
	require.True(t, c.exitOf(c.vals[1].val).IsEffective())
	requireReplaced(t, c, res)
}

// A validator CometBFT holds that has not signed since it entered counts in
// the cap as an entrant does. Toward the stock set A, B, C and D (all at
// stock power), neither entrant fits under the cap (a quarter): the first
// enters as the exempt entrant and the second is deferred. While the first is
// held and has not signed, the second waits, though its own share is exactly
// the cap; it enters under the cap in the block that carries the first's
// vote.
func TestS11HeldUnwatchedValidatorCountsInTheCap(t *testing.T) {
	c := cOutOfConsensus(t)
	create, err := stakingtypes.NewMsgCreateValidator(c.fourth.val.String(), newConsKey("fourth").PubKey(),
		scnCoin(20_000), stakingtypes.Description{Moniker: "fourth"},
		stakingtypes.NewCommissionRates(math.LegacyZeroDec(), testMaxCommission(), testMaxChangeCommission()), math.OneInt())
	require.NoError(t, err)
	d := c.delegators[0]
	res := c.nextBlock(time.Second, c.signedTx(c.fourth, create),
		c.signedTx(d, msgDelegate(d.addr.String(), c.fourth.val.String(), scnInt(validatorSelfSCN-20_000)))) // 101
	for _, r := range res.TxResults {
		require.Equal(t, uint32(0), r.Code, r.Log)
	}
	c.comet.requireNames("A", "B")
	c.setSelectionParams(func(p *selectiontypes.Params) { p.Enabled = false })

	res = c.nextBlock(time.Second) // 102
	ev := requireOnlyOne(t, res, selectiontypes.EventTypeStockStep)
	require.Equal(t, "false", attrOf(ev, selectiontypes.AttributeKeyCapMet))
	first, second := attrOf(ev, selectiontypes.AttributeKeyAdmitted), attrOf(ev, selectiontypes.AttributeKeyDeferred)
	require.Equal(t, first, attrOf(ev, selectiontypes.AttributeKeyExempt))
	names := map[string]string{c.vals[2].val.String(): "C", c.fourth.val.String(): "fourth"}
	require.Len(t, names, 2)
	require.Contains(t, names, first)
	require.Contains(t, names, second)
	require.NotEqual(t, first, second)
	require.Equal(t, []string{second}, c.activeSet().Pending)

	waited := 0
	for c.comet.isUnwatched(names[first]) || waited == 0 {
		require.Less(t, waited, 5, "the first entrant never signed")
		if waited > 0 {
			require.Empty(t, eventsOf(res, selectiontypes.EventTypeStockStep), "height %d", c.height)
			require.Equal(t, []string{second}, c.activeSet().Pending)
			require.Zero(t, c.comet.power(names[second]))
		}
		res = c.nextBlock(time.Second)
		waited++
	}
	require.Greater(t, waited, 1, "the second waited while the first was held and had not signed")
	ev = requireOnlyOne(t, res, selectiontypes.EventTypeStockStep)
	require.Equal(t, second, attrOf(ev, selectiontypes.AttributeKeyAdmitted))
	require.Equal(t, "true", attrOf(ev, selectiontypes.AttributeKeyCapMet))
	require.Equal(t, "0.250000000000000000", attrOf(ev, selectiontypes.AttributeKeyInShare))
	require.Empty(t, attrOf(ev, selectiontypes.AttributeKeyExempt))
	c.comet.requireNames("A", "B", "C", "fourth")
	require.Empty(t, c.activeSet().Pending)
	c.requireAlive()
	c.requireSelectionInvariant()
}

// requireSetReplaced checks the block's one selection_set_replaced event:
// the step that seated its targets in full, and the seats.
func requireSetReplaced(t *testing.T, res *abci.ResponseFinalizeBlock, step string, seats ...string) {
	t.Helper()
	ev := requireOnlyOne(t, res, selectiontypes.EventTypeSetReplaced)
	require.Equal(t, step, attrOf(ev, selectiontypes.AttributeKeyStep))
	got := strings.Split(attrOf(ev, selectiontypes.AttributeKeySeats), ",")
	sort.Strings(got)
	sort.Strings(seats)
	require.Equal(t, seats, got)
}

// unsignedHeldChain is the reviewer's W3c2-F1 chain: stock mode, CometBFT
// holds A and B, which have signed, and D (20,000 SCN), which entered under
// the cap and whose node never started, so it has not signed. C (300,000
// SCN, online) is bonded and deferred behind D: while D is held and has not
// signed, it counts in the cap.
func unsignedHeldChain(t *testing.T) *testChain {
	t.Helper()
	c := cOutOfConsensus(t)
	create, err := stakingtypes.NewMsgCreateValidator(c.fourth.val.String(), newConsKey("fourth").PubKey(),
		scnCoin(20_000), stakingtypes.Description{Moniker: "fourth"},
		stakingtypes.NewCommissionRates(math.LegacyZeroDec(), testMaxCommission(), testMaxChangeCommission()), math.OneInt())
	require.NoError(t, err)
	res := c.nextBlock(time.Second, c.signedTx(c.fourth, create)) // 101
	require.Equal(t, uint32(0), res.TxResults[0].Code, res.TxResults[0].Log)
	c.comet.setOffline("fourth", true)
	c.setSelectionParams(func(p *selectiontypes.Params) { p.Enabled = false })
	res = c.nextBlock(time.Second) // 102
	ev := requireOnlyOne(t, res, selectiontypes.EventTypeStockStep)
	require.Equal(t, c.fourth.val.String(), attrOf(ev, selectiontypes.AttributeKeyAdmitted))
	require.Equal(t, c.vals[2].val.String(), attrOf(ev, selectiontypes.AttributeKeyDeferred))
	c.runTo(110)
	c.comet.requireNames("A", "B", "fourth")
	require.True(t, c.comet.isUnwatched("fourth"))
	return c
}

// W3c2-F1. A and B double-sign in one block. x/staking then bonds D (2e6) and
// C (3e7), and no validator that has signed stays: the step seats both in
// full, as a stock chain does, and C alone (15/16 of the power) commits every
// block though D's node is off. Before the fix the set was D alone, and the
// chain stalled.
func TestS11UnsignedHeldValidatorIsNotLeftAlone(t *testing.T) {
	c := unsignedHeldChain(t)
	res := c.doubleSign(0, 1) // 111
	require.Empty(t, eventsOf(res, selectiontypes.EventTypeStepFailed))
	require.Equal(t, map[int]int64{0: 0, 1: 0, 2: stockPower}, c.updatesByValidator(res))
	requireSetReplaced(t, res, "stock step", c.vals[2].val.String(), c.fourth.val.String())
	ev := requireOnlyOne(t, res, selectiontypes.EventTypeStockStep)
	require.Equal(t, "true", attrOf(ev, selectiontypes.AttributeKeyReplaced))
	c.comet.requireNames("C", "fourth")
	c.requireAlive()
	c.requireAlive()
	require.False(t, c.comet.isUnwatched("C"))
	require.True(t, c.comet.isUnwatched("fourth"))
	c.requireSelectionInvariant()
}

// W3c2-F1 through the eject-only step: the full step fails in the same block,
// and the eject-only step writes x/staking's set in full.
func TestS11UnsignedHeldValidatorIsNotLeftAloneByTheEjectOnlyStep(t *testing.T) {
	c := unsignedHeldChain(t)
	st := c.selectionState()
	require.NoError(t, c.app.SelectionKeeper.State.Remove(c.ctx()))
	res := c.doubleSign(0, 1) // 111
	requireOnlyOne(t, res, selectiontypes.EventTypeStepFailed)
	require.Equal(t, map[int]int64{0: 0, 1: 0, 2: stockPower}, c.updatesByValidator(res))
	requireSetReplaced(t, res, "eject-only", c.vals[2].val.String(), c.fourth.val.String())
	require.NoError(t, c.app.SelectionKeeper.State.Set(c.ctx(), st))
	for i := 0; i < 4; i++ {
		res = c.nextBlock(time.Second)
		require.Empty(t, eventsOf(res, selectiontypes.EventTypeStepFailed))
	}
	c.comet.requireNames("C", "fourth")
	c.requireAlive()
	c.requireSelectionInvariant()
}

// W3c2-F1 between rotations. Round 3 seats A, B and C, C as an entrant that
// has not signed yet; D is bonded and unseated. A and B double-sign in the
// next block: the seat left, C, has not signed, so the module moves to the
// stock set at once (no signed seat stays), and its stock step seats
// x/staking's set, C and D, in full, as the eject-only step would.
func TestS11LastSignedSeatsEjectedMoveToTheStockSet(t *testing.T) {
	c := newTestChain(t, withDoubleSignReady(), withFastRounds(), withSelection(2, 1, 1, "0.25"))
	c.comet.signing = true
	c.selectAtForty()
	c.setCompliant(2, false)
	res := c.nextBlock(time.Second) // 41: C's seat is ejected
	requireOnlyOne(t, res, selectiontypes.EventTypeSeatEjected)
	c.setCompliant(2, true)
	require.NoError(t, c.createFourthValidator(c.ctx(), 5_000))
	c.runTo(50)
	c.submitGenesis(0, 1, 2) // 51
	c.runTo(60)
	rec := c.rotationOf(3)
	require.Equal(t, selectiontypes.RotationOutcome_ROTATION_OUTCOME_APPLIED, rec.Outcome, rec.Reason)
	require.Len(t, rec.Seats, 3)
	require.Equal(t, c.vals[2].val.String(), rec.Exempt, "C re-enters as the exempt entrant")
	c.comet.requireNames("A", "B", "C") // in force from 62
	require.True(t, c.comet.isUnwatched("C"))

	res = c.doubleSign(0, 1) // 61
	st := c.selectionState()
	require.Equal(t, selectiontypes.Mode_MODE_STOCK, st.Mode)
	require.Equal(t, "no signed seat stays", st.ModeReason)
	requireSetReplaced(t, res, "stock step", c.vals[2].val.String(), c.fourth.val.String())
	got := c.updatesByValidatorAndFourth(res)
	require.Equal(t, int64(0), got["A"])
	require.Equal(t, int64(0), got["B"])
	require.Equal(t, int64(stockPower), got["C"])
	require.Equal(t, int64(5_000*scn/1_000_000), got["fourth"])
	c.runTo(64)
	c.comet.requireNames("C", "fourth")
	c.requireAlive()
	c.requireSelectionInvariant()
}

// shrunkCChain is the chain of the W3d probes: selected mode from round 3
// (block 60) with seats A, B (signed) and C (an entrant that has not signed,
// its node off, 100,000 SCN); the fourth validator (300,000 SCN, online) is
// bonded and unseated, three quarters of x/staking's set once A and B leave.
func shrunkCChain(t *testing.T) *testChain {
	t.Helper()
	c := newTestChain(t, withDoubleSignReady(), withFastRounds(), withSelection(2, 1, 1, "0.25"))
	c.comet.signing = true
	c.selectAtForty()
	c.setCompliant(2, false)
	res := c.nextBlock(time.Second) // 41: C's seat is ejected
	requireOnlyOne(t, res, selectiontypes.EventTypeSeatEjected)
	c.setCompliant(2, true)
	require.NoError(t, c.createFourthValidator(c.ctx(), 20_000))
	d := c.delegators[0]
	require.NoError(t, c.deliverViaRouter(c.ctx(), msgDelegate(d.addr.String(), c.fourth.val.String(), scnInt(280_000))))
	c.nextBlock(61 * 24 * time.Hour) // 42: past the 60-day lock-up
	ctx := c.ctx()
	shares, err := c.app.StakingKeeper.ValidateUnbondAmount(ctx, c.vals[2].addr, c.vals[2].val, scnInt(200_000))
	require.NoError(t, err)
	_, _, err = c.app.StakingKeeper.Undelegate(ctx, c.vals[2].addr, c.vals[2].val, shares)
	require.NoError(t, err) // C down to 100,000 SCN, a third of the fourth
	c.runTo(50)
	c.submitGenesis(0, 1, 2) // 51
	c.runTo(60)
	rec := c.rotationOf(3)
	require.Equal(t, selectiontypes.RotationOutcome_ROTATION_OUTCOME_APPLIED, rec.Outcome, rec.Reason)
	require.Len(t, rec.Seats, 3)
	c.comet.requireNames("A", "B", "C")
	require.True(t, c.comet.isUnwatched("C"))
	c.comet.setOffline("C", true)
	return c
}

// W3d-F1 at a rotation: A and B double-sign two blocks before round 4's
// rotation (block 80). The module moves to the stock set and seats
// x/staking's set, C and the fourth, in full. At the rotation neither has
// signed yet: seating the round's targets (the fourth alone) would drop C,
// which x/staking still bonds, from a set none of which has signed, and with
// other targets could leave only validators that are offline. The rotation
// keeps the set instead, and the chain goes on as a stock chain.
func TestS11RotationRightAfterAFullReplacementKeepsTheSet(t *testing.T) {
	c := shrunkCChain(t)
	c.runTo(70)
	c.submitGenesis(0, 1, 2) // 71: round 4 is drawn
	c.runTo(77)
	res := c.doubleSign(0, 1) // 78
	requireSetReplaced(t, res, "stock step", c.vals[2].val.String(), c.fourth.val.String())
	require.Equal(t, selectiontypes.Mode_MODE_STOCK, c.selectionState().Mode)
	res = c.runTo(80)
	rec := c.rotationOf(4)
	require.Equal(t, selectiontypes.RotationOutcome_ROTATION_OUTCOME_SKIPPED, rec.Outcome)
	require.Equal(t, "no validator held has signed yet", rec.Reason)
	require.Empty(t, res.ValidatorUpdates)
	require.Equal(t, selectiontypes.Mode_MODE_STOCK, c.selectionState().Mode)
	c.comet.requireNames("C", "fourth")
	c.requireAlive()
	c.requireAlive()
	c.comet.requireNames("C", "fourth")
	require.False(t, c.comet.isUnwatched("fourth"))
	c.requireSelectionInvariant()
}

// W3d-F1, the reviewer's probe. Selected mode, seats A, B (signed) and C (an
// entrant that has not signed, its node off, 100,000 SCN); the fourth
// validator (300,000 SCN, online) is bonded and unseated. A and B double-sign
// in a block whose full step fails: the eject-only step writes x/staking's
// set, C and the fourth, in full, and clears the seats, so the next full step
// does not write C's seat alone again. The state the full step failed on
// cannot be read in that block, so the mode is left to the next full step,
// which moves to the stock set (the seats are below min_seats) and keeps
// x/staking's set, as a stock chain holds it.
func TestS11EjectOnlyReplacementIsNotUndoneInSelectedMode(t *testing.T) {
	c := newTestChain(t, withDoubleSignReady(), withFastRounds(), withSelection(2, 1, 1, "0.25"))
	c.comet.signing = true
	c.selectAtForty()
	c.setCompliant(2, false)
	res := c.nextBlock(time.Second) // 41: C's seat is ejected
	requireOnlyOne(t, res, selectiontypes.EventTypeSeatEjected)
	c.setCompliant(2, true)
	require.NoError(t, c.createFourthValidator(c.ctx(), 20_000))
	d := c.delegators[0]
	require.NoError(t, c.deliverViaRouter(c.ctx(), msgDelegate(d.addr.String(), c.fourth.val.String(), scnInt(280_000))))
	c.nextBlock(61 * 24 * time.Hour) // 42: past the 60-day lock-up
	ctx := c.ctx()
	shares, err := c.app.StakingKeeper.ValidateUnbondAmount(ctx, c.vals[2].addr, c.vals[2].val, scnInt(200_000))
	require.NoError(t, err)
	_, _, err = c.app.StakingKeeper.Undelegate(ctx, c.vals[2].addr, c.vals[2].val, shares)
	require.NoError(t, err) // C down to 100,000 SCN, a third of the fourth
	c.runTo(50)
	c.submitGenesis(0, 1, 2) // 51
	c.runTo(60)
	rec := c.rotationOf(3)
	require.Equal(t, selectiontypes.RotationOutcome_ROTATION_OUTCOME_APPLIED, rec.Outcome, rec.Reason)
	require.Len(t, rec.Seats, 3)
	c.comet.requireNames("A", "B", "C")
	require.True(t, c.comet.isUnwatched("C"))
	c.comet.setOffline("C", true)

	st := c.selectionState()
	require.Equal(t, selectiontypes.Mode_MODE_SELECTED, st.Mode)
	require.NoError(t, c.app.SelectionKeeper.State.Remove(c.ctx()))
	res = c.doubleSign(0, 1) // 61: the full step fails
	requireOnlyOne(t, res, selectiontypes.EventTypeStepFailed)
	requireSetReplaced(t, res, "eject-only", c.vals[2].val.String(), c.fourth.val.String())
	c.comet.requireNames("C", "fourth")
	seats := 0
	require.NoError(t, c.app.SelectionKeeper.Seats.Walk(c.ctx(), nil, func([]byte, selectiontypes.Seat) (bool, error) {
		seats++
		return false, nil
	}))
	require.Zero(t, seats, "the eject-only step clears the seats")
	require.NoError(t, c.app.SelectionKeeper.State.Set(c.ctx(), st))

	res = c.nextBlock(time.Second) // 62: the full step runs again
	require.Empty(t, eventsOf(res, selectiontypes.EventTypeStepFailed))
	require.Empty(t, eventsOf(res, selectiontypes.EventTypeSetReplaced))
	require.Equal(t, selectiontypes.Mode_MODE_STOCK, c.selectionState().Mode)
	require.Equal(t, "seats below min_seats", c.selectionState().ModeReason)
	require.Empty(t, res.ValidatorUpdates, "x/staking's set stays as the eject-only step wrote it")
	c.comet.requireNames("C", "fourth")
	require.Equal(t, int64(300_000*scn/1_000_000), c.comet.power("fourth"))
	require.Equal(t, int64(100_000*scn/1_000_000), c.comet.power("C"))
	c.requireAlive()
	c.requireAlive()
	c.comet.requireNames("C", "fourth")
	c.requireSelectionInvariant()
}

// S11 W3e, the reviewer's probe: the chain above, but the full step fails on
// something other than the state (a seat record it cannot parse), so the
// eject-only step reads the state. It moves to stock mode itself and reports
// selection_fallback once; the next blocks keep x/staking's set with no
// second fallback.
func TestS11EjectOnlyReplacementWithAReadableStateMovesToStock(t *testing.T) {
	c := shrunkCChain(t)
	require.Equal(t, selectiontypes.Mode_MODE_SELECTED, c.selectionState().Mode)
	require.NoError(t, c.app.SelectionKeeper.Seats.Set(c.ctx(), []byte{0xff, 0xfe}, selectiontypes.Seat{OperatorAddress: "junk"}))
	res := c.doubleSign(0, 1) // 61: the full step fails on the junk seat
	requireOnlyOne(t, res, selectiontypes.EventTypeStepFailed)
	requireSetReplaced(t, res, "eject-only", c.vals[2].val.String(), c.fourth.val.String())
	fb := eventsOf(res, selectiontypes.EventTypeFallback)
	require.Len(t, fb, 1)
	require.Equal(t, "no signed seat stays", attrOf(fb[0], selectiontypes.AttributeKeyReason))
	require.Equal(t, selectiontypes.Mode_MODE_STOCK, c.selectionState().Mode)
	require.Equal(t, "no signed seat stays", c.selectionState().ModeReason)
	for i := 0; i < 4; i++ {
		res = c.nextBlock(time.Second)
		require.Empty(t, eventsOf(res, selectiontypes.EventTypeStepFailed))
		require.Empty(t, eventsOf(res, selectiontypes.EventTypeFallback))
		require.Empty(t, eventsOf(res, selectiontypes.EventTypeSetReplaced))
	}
	c.comet.requireNames("C", "fourth")
	c.requireSelectionInvariant()
}

// updatesByValidatorAndFourth keys a block's validator updates by consensus
// key name, the fourth validator included.
func (c *testChain) updatesByValidatorAndFourth(res *abci.ResponseFinalizeBlock) map[string]int64 {
	c.t.Helper()
	out := map[string]int64{}
	for _, u := range res.ValidatorUpdates {
		found := false
		for _, n := range []string{"A", "B", "C", "fourth"} {
			if bytes.Equal(newConsKey(n).PubKey().Bytes(), u.PubKey.GetEd25519()) {
				out[n] = u.Power
				found = true
			}
		}
		require.True(c.t, found, "an update for an unknown key")
	}
	return out
}
