package app

import (
	"context"
	"errors"
	"testing"
	"time"

	"cosmossdk.io/core/comet"
	"cosmossdk.io/math"
	evidencetypes "cosmossdk.io/x/evidence/types"
	abci "github.com/cometbft/cometbft/abci/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	stakingtypes "github.com/cosmos/cosmos-sdk/x/staking/types"
	"github.com/stretchr/testify/require"
)

// The x/evidence BeginBlock filter (app/evidence_wiring.go, v0.12.0, INT-S1):
// misbehaviour against a validator x/staking has removed is dropped and
// reported; everything else reaches x/evidence as before.

// withoutEvidenceFilter puts x/evidence's own module back in the manager, as
// the chain ran before v0.12.0.
func (c *testChain) withoutEvidenceFilter() {
	c.t.Helper()
	f, ok := c.app.ModuleManager.Modules[evidencetypes.ModuleName].(evidenceBeginBlockFilter)
	require.True(c.t, ok, "the app wires the filter, got %T", c.app.ModuleManager.Modules[evidencetypes.ModuleName])
	c.app.ModuleManager.Modules[evidencetypes.ModuleName] = f.AppModule
}

// removedWithLateEvidence is the path the 250-block simulation took (INT-S1):
// validator A double-signs at two heights and the first is reported at once,
// so A is jailed and tombstoned; past the 21-day unbonding (and the genesis
// 60-day lock-up) its operator leaves, the exit takes the rest of its stake out
// at T0, and x/staking removes the unbonded validator, which has no shares left.
// It returns A's second duplicate vote, which CometBFT still admits: it is
// older than max_age_duration but within max_age_num_blocks.
func removedWithLateEvidence(t *testing.T, c *testChain) offence {
	t.Helper()
	a := c.vals[0]
	first := c.offenceNow(0)
	c.nextBlock(time.Second)
	late := c.offenceNow(0)
	c.misbehave(first)
	require.True(t, c.app.SlashingKeeper.IsTombstoned(c.ctx(), c.consAddr(0)))

	c.nextBlock(61 * 24 * time.Hour)
	c.leave(a)
	_, err := c.app.StakingKeeper.GetValidator(c.ctx(), a.val)
	require.ErrorIs(t, err, stakingtypes.ErrNoValidatorFound, "x/staking removed A")

	p := consensusParams(t, c, c.ctx())
	require.Greater(t, c.time.Sub(late.time), p.Evidence.MaxAgeDuration, "older than the time limit")
	require.LessOrEqual(t, c.height+1-late.height, p.Evidence.MaxAgeNumBlocks, "within the block limit")
	return late
}

// (a) One block carries misbehaviour against the removed validator A and
// against the bonded validator B. The block succeeds: B is jailed, tombstoned
// and slashed as before, and A's item is dropped with one event.
func TestMisbehaviourAgainstARemovedValidatorIsDropped(t *testing.T) {
	c := newTestChain(t, withDoubleSignReady(), withoutEpochs())
	late := removedWithLateEvidence(t, c)

	b := c.vals[1].val
	live := c.offenceNow(1)
	before := c.tokens(c.ctx(), b)
	res := c.misbehave(late, live)

	ctx := c.ctx()
	bv, err := c.app.StakingKeeper.GetValidator(ctx, b)
	require.NoError(t, err)
	require.True(t, bv.IsJailed(), "B is jailed")
	require.True(t, c.app.SlashingKeeper.IsTombstoned(ctx, c.consAddr(1)), "B is tombstoned")
	require.Equal(t, before.Sub(before.QuoRaw(10)), c.tokens(ctx, b), "B loses the 10% double-sign fraction")
	stored, err := c.app.EvidenceKeeper.Evidences.Has(ctx, c.hashOfBytes(live))
	require.NoError(t, err)
	require.True(t, stored, "x/evidence stored B's equivocation")
	recorded, err := c.app.ComplianceKeeper.Offences.Has(ctx, c.hashOfBytes(live))
	require.NoError(t, err)
	require.True(t, recorded, "x/compliance recorded B's offence")

	dropped := eventsOf(res, EventTypeMisbehaviorDropped)
	require.Len(t, dropped, 1, "one event for the one dropped item")
	require.Equal(t, c.consAddr(0).String(), attrOf(dropped[0], AttributeKeyConsensusAddress))
	require.Equal(t, late.height, mustInt64(t, attrOf(dropped[0], AttributeKeyInfractionHeight)))
	require.Equal(t, dropReasonValidatorNotInStaking, attrOf(dropped[0], AttributeKeyDropReason))
	stored, err = c.app.EvidenceKeeper.Evidences.Has(ctx, c.hashOfBytes(late))
	require.NoError(t, err)
	require.False(t, stored, "A's item never reached x/evidence")
	recorded, err = c.app.ComplianceKeeper.Offences.Has(ctx, c.hashOfBytes(late))
	require.NoError(t, err)
	require.False(t, recorded, "x/compliance records only what x/evidence stored")
	c.requireInvariants()

	// The chain goes on.
	c.nextBlock(5 * time.Second)
}

// (b), kept as a test: without the filter the same block fails FinalizeBlock
// with x/staking's "validator does not exist", which halts every node. If an
// SDK upgrade stops x/evidence from failing here, this test says so.
func TestWithoutTheFilterARemovedValidatorsMisbehaviourFailsTheBlock(t *testing.T) {
	c := newTestChain(t, withDoubleSignReady(), withoutEpochs())
	late := removedWithLateEvidence(t, c)
	live := c.offenceNow(1)
	c.withoutEvidenceFilter()

	commit, proposer := c.lastCommit()
	_, err := c.app.FinalizeBlock(&abci.RequestFinalizeBlock{
		Height:            c.height + 1,
		Time:              c.time.Add(time.Second),
		Misbehavior:       c.misbehaviour(late, live),
		DecidedLastCommit: commit,
		ProposerAddress:   proposer,
	})
	require.ErrorIs(t, err, stakingtypes.ErrNoValidatorFound)
	require.ErrorContains(t, err, "validator does not exist")
}

// (c) A block whose misbehaviour is all against validators x/staking holds has
// the same result with the filter as without it: the same app hash, events and
// validator updates.
func TestLiveMisbehaviourIsHandledAsWithoutTheFilter(t *testing.T) {
	run := func(filter bool) (*testChain, *abci.ResponseFinalizeBlock, math.Int) {
		c := newTestChain(t, withDoubleSignReady(), withoutEpochs())
		if !filter {
			c.withoutEvidenceFilter()
		}
		c.nextBlock(time.Second)
		before := c.tokens(c.ctx(), c.vals[1].val)
		return c, c.misbehave(c.offenceNow(1)), before
	}
	with, resWith, before := run(true)
	without, resWithout, beforeWithout := run(false)
	require.Equal(t, beforeWithout, before)

	require.Equal(t, resWithout.AppHash, resWith.AppHash)
	require.Equal(t, resWithout.Events, resWith.Events)
	require.Equal(t, resWithout.ValidatorUpdates, resWith.ValidatorUpdates)
	require.Empty(t, eventsOf(resWith, EventTypeMisbehaviorDropped))
	for _, c := range []*testChain{with, without} {
		ctx := c.ctx()
		bv, err := c.app.StakingKeeper.GetValidator(ctx, c.vals[1].val)
		require.NoError(t, err)
		require.True(t, bv.IsJailed())
		require.True(t, c.app.SlashingKeeper.IsTombstoned(ctx, c.consAddr(1)))
		require.Equal(t, before.Sub(before.QuoRaw(10)), bv.GetTokens())
	}
}

// (d) A light-client attack against the removed validator A is dropped like a
// duplicate vote: x/evidence handles both types with the same x/staking lookup.
func TestALightClientAttackAgainstARemovedValidatorIsDropped(t *testing.T) {
	c := newTestChain(t, withDoubleSignReady(), withoutEpochs())
	late := removedWithLateEvidence(t, c)
	mb := c.misbehaviour(late)
	mb[0].Type = abci.MisbehaviorType_LIGHT_CLIENT_ATTACK

	res := c.finalizeBlock(time.Second, mb)
	dropped := eventsOf(res, EventTypeMisbehaviorDropped)
	require.Len(t, dropped, 1, "one event for the light-client attack")
	require.Equal(t, c.consAddr(0).String(), attrOf(dropped[0], AttributeKeyConsensusAddress))
	require.Equal(t, late.height, mustInt64(t, attrOf(dropped[0], AttributeKeyInfractionHeight)))
	c.nextBlock(5 * time.Second)
}

// (e) The items kept reach x/evidence in their order. One block carries B's
// first duplicate vote, the removed validator A's, and B's second: x/evidence
// stores the B vote it handles first and ignores the other, since B is then
// tombstoned, so the stored one shows the order.
func TestKeptMisbehaviourReachesXEvidenceInOrder(t *testing.T) {
	c := newTestChain(t, withDoubleSignReady(), withoutEpochs())
	late := removedWithLateEvidence(t, c)
	first := c.offenceNow(1)
	c.nextBlock(time.Second)
	second := c.offenceNow(1)

	res := c.misbehave(first, late, second)
	require.Len(t, eventsOf(res, EventTypeMisbehaviorDropped), 1, "A's item is dropped")
	ctx := c.ctx()
	stored, err := c.app.EvidenceKeeper.Evidences.Has(ctx, c.hashOfBytes(first))
	require.NoError(t, err)
	require.True(t, stored, "B's first vote reached x/evidence first")
	stored, err = c.app.EvidenceKeeper.Evidences.Has(ctx, c.hashOfBytes(second))
	require.NoError(t, err)
	require.False(t, stored, "B's second vote found B tombstoned")
}

// removedInsideTheTimeLimit is the one-block window, open at any block
// interval: A's duplicate vote at N-1 is reported in block N, whose EndBlock
// takes A's power out and starts its 21-day unbonding; A still signs N+1, the
// last block it signs, and its operator leaves at once. x/staking removes A in
// the first block whose time reaches t_N + 21 days, and in the next block A's
// N+1 vote is still younger than max_age_duration (21 days, the unbonding
// period). It returns that vote.
func removedInsideTheTimeLimit(t *testing.T, c *testChain) offence {
	t.Helper()
	a := c.vals[0]
	c.nextBlock(61 * 24 * time.Hour) // past the genesis 60-day lock-up
	c.misbehave(c.offenceNow(0))     // block N
	tN := c.time
	c.nextBlock(5 * time.Second) // block N+1: A is still in CometBFT's set
	last := c.offenceNow(0)
	c.leave(a)
	av, err := c.app.StakingKeeper.GetValidator(c.ctx(), a.val)
	require.NoError(t, err)
	require.True(t, av.IsUnbonding(), "A waits for its unbonding, status %s", av.Status)
	require.True(t, av.DelegatorShares.IsZero(), "A has no shares left")

	c.to(tN.Add(21 * 24 * time.Hour)) // A's unbonding completes
	_, err = c.app.StakingKeeper.GetValidator(c.ctx(), a.val)
	require.ErrorIs(t, err, stakingtypes.ErrNoValidatorFound, "x/staking removed A")

	// CometBFT measures the age against the last block's time.
	p := consensusParams(t, c, c.ctx())
	require.Less(t, c.time.Sub(last.time), p.Evidence.MaxAgeDuration, "younger than the time limit")
	require.Less(t, c.height+1-last.height, p.Evidence.MaxAgeNumBlocks, "and within the block limit")
	return last
}

// (f) The one-block window: evidence for the last block a removed validator
// signed, inside max_age_duration, is dropped, and the chain goes on.
func TestTheLastSignedBlockOfARemovedValidatorIsDroppedInsideTheTimeLimit(t *testing.T) {
	c := newTestChain(t, withDoubleSignReady(), withoutEpochs())
	last := removedInsideTheTimeLimit(t, c)

	res := c.misbehave(last)
	dropped := eventsOf(res, EventTypeMisbehaviorDropped)
	require.Len(t, dropped, 1)
	require.Equal(t, c.consAddr(0).String(), attrOf(dropped[0], AttributeKeyConsensusAddress))
	require.Equal(t, last.height, mustInt64(t, attrOf(dropped[0], AttributeKeyInfractionHeight)))
	c.nextBlock(5 * time.Second)
}

// (g), the premise of (f): without the filter the same block fails, at any
// block interval.
func TestWithoutTheFilterTheLastSignedBlockOfARemovedValidatorFailsTheBlock(t *testing.T) {
	c := newTestChain(t, withDoubleSignReady(), withoutEpochs())
	last := removedInsideTheTimeLimit(t, c)
	c.withoutEvidenceFilter()

	commit, proposer := c.lastCommit()
	_, err := c.app.FinalizeBlock(&abci.RequestFinalizeBlock{
		Height:            c.height + 1,
		Time:              c.time.Add(5 * time.Second),
		Misbehavior:       c.misbehaviour(last),
		DecidedLastCommit: commit,
		ProposerAddress:   proposer,
	})
	require.ErrorIs(t, err, stakingtypes.ErrNoValidatorFound)
}

// (h) A lookup error other than "not found" is returned, as x/evidence returns
// it, rather than read as a removed validator.
func TestALookupErrorOtherThanNotFoundIsReturned(t *testing.T) {
	c := newTestChain(t, withDoubleSignReady(), withoutEpochs())
	f, ok := c.app.ModuleManager.Modules[evidencetypes.ModuleName].(evidenceBeginBlockFilter)
	require.True(t, ok, "the app wires the filter")
	errRead := errors.New("x/staking store read failed")
	f.staking = failingValidatorReader{err: errRead}

	ctx := c.ctx().WithCometInfo(filteredBlockInfo{evidence: evidenceList{stubEvidence{cons: c.consAddr(1)}}})
	require.ErrorIs(t, f.BeginBlock(ctx), errRead)
}

// failingValidatorReader answers every lookup with err.
type failingValidatorReader struct{ err error }

func (r failingValidatorReader) GetValidatorByConsAddr(context.Context, sdk.ConsAddress) (stakingtypes.Validator, error) {
	return stakingtypes.Validator{}, r.err
}

// stubEvidence is a duplicate vote by the validator with consensus address cons.
type stubEvidence struct{ cons []byte }

func (e stubEvidence) Type() comet.MisbehaviorType { return comet.DuplicateVote }
func (e stubEvidence) Validator() comet.Validator  { return stubValidator(e.cons) }
func (e stubEvidence) Height() int64               { return 1 }
func (e stubEvidence) Time() time.Time             { return time.Time{} }
func (e stubEvidence) TotalVotingPower() int64     { return 1 }

type stubValidator []byte

func (v stubValidator) Address() []byte { return v }
func (v stubValidator) Power() int64    { return 1 }

func mustInt64(t *testing.T, s string) int64 {
	t.Helper()
	n, ok := math.NewIntFromString(s)
	require.True(t, ok, "%q is not an integer", s)
	return n.Int64()
}
