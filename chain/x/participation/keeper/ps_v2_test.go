package keeper_test

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"cosmossdk.io/collections"
	"cosmossdk.io/core/comet"
	"cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"
	stakingtypes "github.com/cosmos/cosmos-sdk/x/staking/types"
	"github.com/stretchr/testify/require"

	"github.com/saicon-network/saicon/chain/x/participation/keeper"
	"github.com/saicon-network/saicon/chain/x/participation/types"
	vrtypes "github.com/saicon-network/saicon/chain/x/validatorregistry/types"
)

// Participation Score v2 in ComputeEpoch (S11): block quality, governance,
// renormalisation, the outage freeze and the telemetry grace. Expected
// decimals were computed with Python's decimal module at 18 places, half to
// even, which is LegacyDec's rounding.

// psVal is one validator of a PS v2 fixture.
type psVal struct {
	val  sdk.ValAddress
	cons sdk.ConsAddress
}

// fakeGov is x/gov as the governance signal reads it. open is the voting
// period; exists is the proposal store (a cancelled proposal leaves both);
// votes is the vote store, which a tally empties.
type fakeGov struct {
	open   map[uint64]bool
	exists map[uint64]bool
	votes  map[uint64]map[string]bool
	err    error
}

func newFakeGov() *fakeGov {
	return &fakeGov{open: map[uint64]bool{}, exists: map[uint64]bool{}, votes: map[uint64]map[string]bool{}}
}

func (g *fakeGov) HasVote(_ context.Context, id uint64, voter sdk.AccAddress) (bool, error) {
	return g.votes[id][voter.String()], g.err
}

// vote stores the vote in x/gov and fires the hook x/gov fires after it.
func (g *fakeGov) vote(t *testing.T, f *fixture, id uint64, v sdk.ValAddress) {
	t.Helper()
	if g.votes[id] == nil {
		g.votes[id] = map[string]bool{}
	}
	g.votes[id][sdk.AccAddress(v).String()] = true
	require.NoError(t, f.keeper.GovHooks().AfterProposalVote(f.ctx, id, sdk.AccAddress(v)))
}

// tally deletes the proposal's votes, as every x/gov tally does; open says
// whether the proposal stays in its voting period (an expedited proposal that
// fails its expedited tally becomes a regular one).
func (g *fakeGov) tally(id uint64, open bool) {
	delete(g.votes, id)
	g.open[id] = open
}

func (g *fakeGov) InVotingPeriod(_ context.Context, id uint64) (bool, error) {
	return g.open[id], g.err
}

func (g *fakeGov) ProposalExists(_ context.Context, id uint64) (bool, error) {
	return g.exists[id], g.err
}

func (g *fakeGov) VotingPeriodProposalIDs(_ context.Context) ([]uint64, error) {
	if g.err != nil {
		return nil, g.err
	}
	var ids []uint64
	for id, ok := range g.open {
		if ok {
			ids = append(ids, id)
		}
	}
	return ids, nil
}

// activate puts a proposal into its voting period, as the deposit that
// reaches min_deposit does, and fires the hook x/gov fires after it.
func (g *fakeGov) activate(t *testing.T, f *fixture, id uint64) {
	t.Helper()
	g.open[id], g.exists[id] = true, true
	require.NoError(t, f.keeper.GovHooks().AfterProposalDeposit(f.ctx, id, sdk.AccAddress("depositor")))
}

// registryVR knows only the listed operators, all ACTIVE; any other account is
// no validator. err makes every read fail.
type registryVR struct {
	known map[string]bool
	err   error
}

func (r registryVR) GetValidatorStatus(_ context.Context, addr sdk.ValAddress) (vrtypes.Status, bool, error) {
	if r.err != nil {
		return 0, false, r.err
	}
	if r.known[addr.String()] {
		return vrtypes.Status_STATUS_ACTIVE, true, nil
	}
	return 0, false, nil
}

// newPSFixture is n bonded, ACTIVE validators that the staking mock resolves by
// consensus address too, so RecordEpochVotes and RecordProposer see them.
func newPSFixture(t *testing.T, n int, gov types.GovKeeper) (*fixture, []psVal) {
	t.Helper()
	return newPSFixtureWithVR(t, n, gov, mockVRKeeper{})
}

// newPSFixtureWithVR is newPSFixture with the registry statuses vr gives
// (ACTIVE for a validator it does not list).
func newPSFixtureWithVR(t *testing.T, n int, gov types.GovKeeper, vr mockVRKeeper) (*fixture, []psVal) {
	t.Helper()
	vals := make([]psVal, n)
	sk := signingMockStakingKeeper{consToVal: map[string]stakingtypes.Validator{}}
	for i := range vals {
		v, fv := valFor(fmt.Sprintf("ps2-op-seed-%08d", i), fmt.Sprintf("ps2-cons-seed-%06d", i))
		vals[i] = psVal{val: v, cons: fv.consAddr}
		sk.validators = append(sk.validators, fv)
		sk.consToVal[fv.consAddr.String()] = makeStakingVal(v)
	}
	return initEpochFixtureWithGov(t, sk, vr, gov), vals
}

// runBlocks records one block per proposer index: every validator commits at
// power 100, and vals[proposer] is the header's proposer.
func runBlocks(t *testing.T, f *fixture, vals []psVal, proposers ...int) {
	t.Helper()
	votes := make([]comet.VoteInfo, len(vals))
	for i, v := range vals {
		votes[i] = fakeVoteInfo{validator: fakeVoteValidator{addr: v.cons, power: 100}, flag: comet.BlockIDFlagCommit}
	}
	for _, p := range proposers {
		require.NoError(t, f.keeper.RecordEpochVotes(f.ctx, votes))
		require.NoError(t, f.keeper.RecordProposer(f.ctx, vals[p].cons))
	}
}

// repeat is n copies of i.
func repeat(i, n int) []int {
	out := make([]int, n)
	for k := range out {
		out[k] = i
	}
	return out
}

// freshEvents gives the fixture a new event manager and returns it.
func freshEvents(f *fixture) *sdk.EventManager {
	em := sdk.NewEventManager()
	f.ctx = sdk.UnwrapSDKContext(f.ctx).WithEventManager(em)
	return em
}

func snapOf(t *testing.T, f *fixture, epoch uint64, val sdk.ValAddress) types.ParticipationScoreSnapshot {
	t.Helper()
	s, found, err := f.keeper.GetSnapshot(f.ctx, epoch, val)
	require.NoError(t, err)
	require.True(t, found, "no snapshot of %s in epoch %d", val, epoch)
	return s
}

func requireDec(t *testing.T, want string, got *math.LegacyDec, what string) {
	t.Helper()
	require.NotNil(t, got, "%s: absent, want %s", what, want)
	require.Equal(t, math.LegacyMustNewDecFromStr(want).String(), got.String(), what)
}

func requireV16b(t *testing.T, f *fixture, epoch uint64) {
	t.Helper()
	msg, broken := f.keeper.PSv2Invariant(f.ctx, epoch)
	require.False(t, broken, msg)
}

// Ruling 1, block quality: five equal validators over 40 blocks expect 8 turns
// each, and block quality is proposed / (8 − 2⅛). Proposing all eight is 100;
// six, two short, is within what proposer selection produces and is 100 too;
// three is graded against the 5⅞ turns due; none is 0; and 23 is capped at
// 100. With no proposal open there is no governance input, so uptime and block
// quality are renormalised to 0.50/0.85 and 0.35/0.85.
func TestPSv2_BlockQualityFullShortNothingAndCap(t *testing.T) {
	f, vals := newPSFixture(t, 5, nil)
	var proposers []int
	proposers = append(proposers, repeat(0, 8)...)
	proposers = append(proposers, repeat(1, 6)...)
	proposers = append(proposers, repeat(2, 3)...)
	proposers = append(proposers, repeat(4, 23)...)
	runBlocks(t, f, vals, proposers...)
	require.NoError(t, f.keeper.ComputeEpoch(f.ctx, 1))

	for i, want := range []struct {
		proposed uint64
		bq, ps   string
	}{
		{8, "100", "100"},
		{6, "100", "100"},
		{3, "51.063829787234042553", "79.849812265331664581"},
		{0, "0", "58.823529411764705882"},
		{23, "100", "100"},
	} {
		s := snapOf(t, f, 1, vals[i].val)
		require.Equal(t, types.PSVersion, s.PsVersion)
		require.Equal(t, uint64(40), s.BlocksSigned)
		require.Equal(t, want.proposed, s.BlocksProposed, "validator %d", i)
		requireDec(t, "8", s.ProposerTurnsExpected, "expected turns")
		requireDec(t, "100", s.UptimeSignal, "uptime signal")
		requireDec(t, want.bq, s.BlockQualitySignal, "block quality")
		require.Nil(t, s.GovernanceSignal, "no proposal, no governance input")
		requireDec(t, "0.588235294117647059", s.WeightUptime, "weight_uptime")
		requireDec(t, "0.411764705882352941", s.WeightBlockQuality, "weight_block_quality")
		requireDec(t, "0", s.WeightGovernance, "weight_governance")
		requireDec(t, want.ps, s.Ps, "ps")
		require.Equal(t, types.ComputedScore(*s.Ps), s.ComputedScore)
		require.False(t, s.Outage)
		require.False(t, s.TelemetryMissing)
		require.False(t, s.TelemetryGrace)
	}
	requireV16b(t, f, 1)
}

// The floor: four equal validators expect exactly 3 turns in 12 blocks, which
// is block_quality_min_expected, so the signal has input; in 8 blocks they
// expect 2, below it, so the signal is dropped and uptime carries the whole
// weight. A floor raised to 4 drops 12 blocks' 3 turns too.
func TestPSv2_BlockQualityFloor(t *testing.T) {
	f, vals := newPSFixture(t, 4, nil)
	rr := func(n int) []int {
		out := make([]int, n)
		for i := range out {
			out[i] = i % 4
		}
		return out
	}

	runBlocks(t, f, vals, rr(12)...)
	require.NoError(t, f.keeper.ComputeEpoch(f.ctx, 1))
	s := snapOf(t, f, 1, vals[0].val)
	requireDec(t, "3", s.ProposerTurnsExpected, "expected turns")
	requireDec(t, "100", s.BlockQualitySignal, "at the floor the signal has input")
	requireDec(t, "100", s.Ps, "ps")

	runBlocks(t, f, vals, rr(8)...)
	require.NoError(t, f.keeper.ComputeEpoch(f.ctx, 2))
	s = snapOf(t, f, 2, vals[0].val)
	requireDec(t, "2", s.ProposerTurnsExpected, "expected turns")
	require.Equal(t, uint64(2), s.BlocksProposed)
	require.Nil(t, s.BlockQualitySignal, "below the floor there is no input")
	requireDec(t, "1", s.WeightUptime, "uptime alone")
	requireDec(t, "0", s.WeightBlockQuality, "weight_block_quality")
	requireDec(t, "100", s.Ps, "ps")

	p, err := f.keeper.Params.Get(f.ctx)
	require.NoError(t, err)
	p.BlockQualityMinExpected = math.LegacyNewDec(4)
	require.NoError(t, f.keeper.Params.Set(f.ctx, p))
	runBlocks(t, f, vals, rr(12)...)
	require.NoError(t, f.keeper.ComputeEpoch(f.ctx, 3))
	require.Nil(t, snapOf(t, f, 3, vals[0].val).BlockQualitySignal, "3 turns under a floor of 4")
	for e := uint64(1); e <= 3; e++ {
		requireV16b(t, f, e)
	}
}

// A block whose proposer no validator holds is skipped, as an unknown voter is.
func TestPSv2_RecordProposerSkipsAnUnknownAddress(t *testing.T) {
	f, vals := newPSFixture(t, 1, nil)
	require.NoError(t, f.keeper.RecordProposer(f.ctx, sdk.ConsAddress("nobody-nobody-nobody")))
	require.NoError(t, f.keeper.RecordProposer(f.ctx, nil))
	_, err := f.keeper.EpochBlocksProposed.Get(f.ctx, vals[0].val.Bytes())
	require.ErrorIs(t, err, collections.ErrNotFound)
}

// Ruling 2, governance, across five epochs with x/gov behind a fake:
//
//  1. no proposal overlaps: no input;
//  2. proposal 1 opens and A votes: A 100, B and C 0;
//  3. proposal 1 is still open (carry-over: A's vote counts again) and
//     proposal 2 opens, B votes on it: A 50, B 50, C 0;
//  4. C votes on 1, then x/gov tallies 1 (its votes are gone from x/gov) before
//     the close: the proposal left its voting period, so the record made at
//     vote time still counts, and A, B and C all have 1 of 2; at the close the
//     votes on 1 are pruned;
//  5. proposal 2 is cancelled: x/gov no longer holds it, so it leaves the
//     denominator, and there is no input again.
func TestPSv2_GovernanceSignal(t *testing.T) {
	gov := newFakeGov()
	f, vals := newPSFixture(t, 3, gov)
	a, b, c := vals[0].val, vals[1].val, vals[2].val
	healthy := func() {
		for _, v := range vals {
			seedCounters(t, f, v.val, 100, 0)
		}
	}
	vote := func(id uint64, v sdk.ValAddress) { gov.vote(t, f, id, v) }
	type row struct {
		voted uint64
		sig   string // "" is no input
		ps    string
	}
	check := func(epoch, proposals uint64, rows ...row) {
		t.Helper()
		for i, r := range rows {
			s := snapOf(t, f, epoch, vals[i].val)
			require.Equal(t, proposals, s.GovProposals, "epoch %d validator %d", epoch, i)
			require.Equal(t, r.voted, s.GovProposalsVoted, "epoch %d validator %d", epoch, i)
			if r.sig == "" {
				require.Nil(t, s.GovernanceSignal, "epoch %d validator %d", epoch, i)
				requireDec(t, "0", s.WeightGovernance, "weight_governance")
				requireDec(t, "1", s.WeightUptime, "weight_uptime")
			} else {
				requireDec(t, r.sig, s.GovernanceSignal, fmt.Sprintf("epoch %d validator %d governance", epoch, i))
				requireDec(t, "0.769230769230769231", s.WeightUptime, "weight_uptime")
				requireDec(t, "0.230769230769230769", s.WeightGovernance, "weight_governance")
			}
			requireDec(t, r.ps, s.Ps, fmt.Sprintf("epoch %d validator %d ps", epoch, i))
		}
		requireV16b(t, f, epoch)
	}

	healthy()
	require.NoError(t, f.keeper.ComputeEpoch(f.ctx, 1))
	check(1, 0, row{0, "", "100"}, row{0, "", "100"}, row{0, "", "100"})

	gov.activate(t, f, 1)
	vote(1, a)
	healthy()
	require.NoError(t, f.keeper.ComputeEpoch(f.ctx, 2))
	check(2, 1, row{1, "100", "100"}, row{0, "0", "76.923076923076923077"}, row{0, "0", "76.923076923076923077"})

	gov.activate(t, f, 2)
	vote(2, b)
	healthy()
	require.NoError(t, f.keeper.ComputeEpoch(f.ctx, 3))
	check(3, 2, row{1, "50", "88.461538461538461538"}, row{1, "50", "88.461538461538461538"}, row{0, "0", "76.923076923076923077"})

	vote(1, c)
	gov.tally(1, false) // tallied: out of its voting period, still held, no votes
	healthy()
	require.NoError(t, f.keeper.ComputeEpoch(f.ctx, 4))
	check(4, 2, row{1, "50", "88.461538461538461538"}, row{1, "50", "88.461538461538461538"}, row{1, "50", "88.461538461538461538"})
	for _, v := range []sdk.ValAddress{a, c} {
		has, err := f.keeper.GovVotes.Has(f.ctx, collections.Join(uint64(1), v.Bytes()))
		require.NoError(t, err)
		require.False(t, has, "a vote on a closed proposal is pruned at the close")
	}
	has, err := f.keeper.GovVotes.Has(f.ctx, collections.Join(uint64(2), b.Bytes()))
	require.NoError(t, err)
	require.True(t, has, "a vote on an open proposal stands")

	gov.open[2], gov.exists[2] = false, false // cancelled
	healthy()
	require.NoError(t, f.keeper.ComputeEpoch(f.ctx, 5))
	check(5, 0, row{0, "", "100"}, row{0, "", "100"}, row{0, "", "100"})
	n := 0
	require.NoError(t, f.keeper.GovVotes.Walk(f.ctx, nil, func(collections.Pair[uint64, []byte]) (bool, error) {
		n++
		return false, nil
	}))
	require.Zero(t, n, "nothing is left once no proposal is open")
}

// Decision F3: at the close, a recorded vote on a proposal still in its voting
// period counts only while x/gov holds it. An expedited proposal that fails
// its expedited tally stays in its voting period as a regular one, and the
// tally deleted every vote:
//  1. A and B vote on 1: both 100;
//  2. the expedited tally deletes the votes, 1 stays open: neither vote
//     counts, and the close drops both records;
//  3. A votes again: A counts, B does not;
//  4. the same inside one epoch: B votes, the votes are deleted, B votes
//     again before the close: B counts; A's vote, deleted, does not.
func TestPSv2_GovernanceDropsAVoteXGovNoLongerHolds(t *testing.T) {
	gov := newFakeGov()
	f, vals := newPSFixture(t, 2, gov)
	a, b := vals[0].val, vals[1].val
	healthy := func() {
		for _, v := range vals {
			seedCounters(t, f, v.val, 100, 0)
		}
	}
	check := func(epoch uint64, voted ...uint64) {
		t.Helper()
		for i, want := range voted {
			s := snapOf(t, f, epoch, vals[i].val)
			require.Equal(t, uint64(1), s.GovProposals, "epoch %d validator %d", epoch, i)
			require.Equal(t, want, s.GovProposalsVoted, "epoch %d validator %d", epoch, i)
			requireDec(t, fmt.Sprintf("%d", 100*want), s.GovernanceSignal, fmt.Sprintf("epoch %d validator %d governance", epoch, i))
		}
		requireV16b(t, f, epoch)
	}
	recorded := func(v sdk.ValAddress) bool {
		has, err := f.keeper.GovVotes.Has(f.ctx, collections.Join(uint64(1), v.Bytes()))
		require.NoError(t, err)
		return has
	}

	gov.activate(t, f, 1)
	gov.vote(t, f, 1, a)
	gov.vote(t, f, 1, b)
	healthy()
	require.NoError(t, f.keeper.ComputeEpoch(f.ctx, 1))
	check(1, 1, 1)

	gov.tally(1, true)
	healthy()
	require.NoError(t, f.keeper.ComputeEpoch(f.ctx, 2))
	check(2, 0, 0)
	require.False(t, recorded(a), "a vote x/gov no longer holds is dropped at the close")
	require.False(t, recorded(b))

	gov.vote(t, f, 1, a)
	healthy()
	require.NoError(t, f.keeper.ComputeEpoch(f.ctx, 3))
	check(3, 1, 0)

	gov.vote(t, f, 1, b)
	gov.tally(1, true)
	gov.vote(t, f, 1, b)
	healthy()
	require.NoError(t, f.keeper.ComputeEpoch(f.ctx, 4))
	check(4, 0, 1)
	require.False(t, recorded(a))
	require.True(t, recorded(b), "a vote cast again stands")
}

// A proposal that opens and closes inside one epoch overlapped it, so it
// counts in that epoch's denominator even though nobody voted.
func TestPSv2_GovernanceCountsAProposalOpenOnlyInsideTheEpoch(t *testing.T) {
	gov := newFakeGov()
	f, vals := newPSFixture(t, 1, gov)
	gov.activate(t, f, 7)
	gov.open[7] = false
	seedCounters(t, f, vals[0].val, 100, 0)
	require.NoError(t, f.keeper.ComputeEpoch(f.ctx, 1))
	s := snapOf(t, f, 1, vals[0].val)
	require.Equal(t, uint64(1), s.GovProposals)
	requireDec(t, "0", s.GovernanceSignal, "governance")
	requireDec(t, "76.923076923076923077", s.Ps, "ps")
}

// The hooks never fail a governance message: a vote or deposit is recorded
// when it can be, and anything else is logged and returns nil. An account that
// is no validator's operator is not recorded at all.
func TestPSv2_GovHooksNeverFail(t *testing.T) {
	val, fv := valFor("ps2-hooks-op-seed-aa", "ps2-hooks-cons-seedaa")
	sk := mockStakingKeeper{validators: []stakingtypes.ValidatorI{fv}}
	gov := newFakeGov()
	f := initEpochFixtureWithGov(t, sk, registryVR{known: map[string]bool{val.String(): true}}, gov)
	h := f.keeper.GovHooks()

	stranger := sdk.AccAddress("ps2-not-a-validator!")
	gov.open[1], gov.exists[1] = true, true
	require.NoError(t, h.AfterProposalVote(f.ctx, 1, stranger))
	has, err := f.keeper.GovVotes.Has(f.ctx, collections.Join(uint64(1), stranger.Bytes()))
	require.NoError(t, err)
	require.False(t, has, "a non-validator's vote is not recorded")

	require.NoError(t, h.AfterProposalVote(f.ctx, 1, sdk.AccAddress(val)))
	has, err = f.keeper.GovVotes.Has(f.ctx, collections.Join(uint64(1), val.Bytes()))
	require.NoError(t, err)
	require.True(t, has)

	gov.err = errors.New("gov store unreadable")
	require.NoError(t, h.AfterProposalDeposit(f.ctx, 2, stranger))
	inSet, err := f.keeper.EpochGovProposals.Has(f.ctx, 2)
	require.NoError(t, err)
	require.False(t, inSet)

	broken := initEpochFixtureWithGov(t, sk, registryVR{err: errors.New("registry unreadable")}, nil)
	bh := broken.keeper.GovHooks()
	require.NoError(t, bh.AfterProposalVote(broken.ctx, 1, sdk.AccAddress(val)))
	require.NoError(t, bh.AfterProposalDeposit(broken.ctx, 1, stranger), "no x/gov view: a no-op")
	require.NoError(t, bh.AfterProposalSubmission(broken.ctx, 1))
	require.NoError(t, bh.AfterProposalFailedMinDeposit(broken.ctx, 1))
	require.NoError(t, bh.AfterProposalVotingPeriodEnded(broken.ctx, 1))
}

// commitEpoch feeds blocks through RecordEpochVotes and RecordProposer as
// BeginBlock does. Every validator with power is in each commit at that power,
// signing unless absent(b, i) says otherwise; a validator of power 0 is in no
// commit (missing telemetry). The proposer is chosen among the block's signers
// by a smooth weighted round-robin, CometBFT's rule without its rescaling, so
// a validator that signs every block proposes its share.
func commitEpoch(t *testing.T, f *fixture, vals []psVal, powers []int64, blocks int, absent func(b, i int) bool) {
	t.Helper()
	commitShaped(t, f, vals, powers, blocks, func(b, i int) int {
		if absent != nil && absent(b, i) {
			return absentVote
		}
		return signs
	})
}

// A validator's place in one block's commit, for commitShaped.
const (
	signs = iota
	absentVote
	outOfSet // in no commit: not in the CometBFT set
)

// commitShaped is commitEpoch with each validator's place in each block's
// commit given by place(b, i). Each block is recorded at the next height, as
// BeginBlock records it, so an epoch closed right after closes at the height
// of its last block.
func commitShaped(t *testing.T, f *fixture, vals []psVal, powers []int64, blocks int, place func(b, i int) int) {
	t.Helper()
	prio := make([]int64, len(vals))
	for b := 0; b < blocks; b++ {
		sdkCtx := sdk.UnwrapSDKContext(f.ctx)
		f.ctx = sdkCtx.WithBlockHeight(sdkCtx.BlockHeight() + 1)
		var votes []comet.VoteInfo
		var signerTotal int64
		signing := make([]bool, len(vals))
		for i, v := range vals {
			if powers[i] == 0 || place(b, i) == outOfSet {
				continue
			}
			flag := comet.BlockIDFlagCommit
			if place(b, i) == absentVote {
				flag = comet.BlockIDFlagAbsent
			} else {
				signing[i] = true
				signerTotal += powers[i]
			}
			votes = append(votes, fakeVoteInfo{validator: fakeVoteValidator{addr: v.cons, power: powers[i]}, flag: flag})
		}
		require.NoError(t, f.keeper.RecordEpochVotes(f.ctx, votes))
		best := -1
		for i := range vals {
			if !signing[i] {
				continue
			}
			prio[i] += powers[i]
			if best < 0 || prio[i] > prio[best] {
				best = i
			}
		}
		if best >= 0 {
			prio[best] -= signerTotal
			require.NoError(t, f.keeper.RecordProposer(f.ctx, vals[best].cons))
		}
	}
}

func eventsOf(em *sdk.EventManager, typ string) []sdk.Event {
	var out []sdk.Event
	for _, e := range em.Events() {
		if e.Type == typ {
			out = append(out, e)
		}
	}
	return out
}

// Ruling 4, the outage freeze, at its boundaries, by consensus power. Each case
// starts from a healthy epoch 1 of 100 blocks that puts every WARP at 82, then
// scores epoch 2, in which the validators listed as below sign 49 of 100 blocks
// (uptime 0.49 < 0.50), those at the floor 50, and those listed as down none.
// A validator's power is its summed share of the commit power over the epoch.
func TestPSv2_OutageBoundaries(t *testing.T) {
	const blocks = 100
	for _, tc := range []struct {
		name      string
		powers    []int64 // epoch 2's; a 0 is out of every commit
		below     []int   // 49 of 100 signed
		atFloor   []int   // 50 of 100 signed
		down      []int   // none signed
		threshold string
		outage    bool
		// event attributes when there is an outage
		valsBelow, valsCounted, powerBelow, powerCounted, share string
	}{
		{name: "a third of the power below is not more than a third", powers: []int64{100, 100, 100}, below: []int{0}},
		{name: "two thirds of the power below", powers: []int64{100, 100, 100}, below: []int{0, 1}, outage: true,
			valsBelow: "2", valsCounted: "3", powerBelow: "66.666666666666666600", powerCounted: "99.999999999999999900", share: "0.666666666666666667"},
		{name: "uptime exactly at the floor is not below it", powers: []int64{100, 100, 100}, atFloor: []int{0, 1}},
		{name: "missing telemetry is not counted", powers: []int64{100, 100, 0, 0}, below: []int{0}, outage: true,
			valsBelow: "1", valsCounted: "2", powerBelow: "50.000000000000000000", powerCounted: "100.000000000000000000", share: "0.500000000000000000"},
		{name: "four of ten by count are a fifth of the power", powers: []int64{200, 200, 200, 200, 200, 200, 75, 75, 75, 75}, down: []int{6, 7, 8, 9}},
		{name: "two validators, the one down holds a quarter", powers: []int64{300, 100}, down: []int{1}},
		{name: "two equal validators, one down: half the power", powers: []int64{100, 100}, down: []int{1}, outage: true,
			valsBelow: "1", valsCounted: "2", powerBelow: "50.000000000000000000", powerCounted: "100.000000000000000000", share: "0.500000000000000000"},
		{name: "a share equal to a raised threshold", powers: []int64{100, 100, 100, 100}, below: []int{0, 1}, threshold: "0.5"},
		{name: "a share above a raised threshold", powers: []int64{100, 100, 100, 100}, below: []int{0, 1, 2}, threshold: "0.5", outage: true,
			valsBelow: "3", valsCounted: "4", powerBelow: "75.000000000000000000", powerCounted: "100.000000000000000000", share: "0.750000000000000000"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n := len(tc.powers)
			f, vals := newPSFixture(t, n, nil)
			if tc.threshold != "" {
				p, err := f.keeper.Params.Get(f.ctx)
				require.NoError(t, err)
				p.OutageShareThreshold = math.LegacyMustNewDecFromStr(tc.threshold)
				require.NoError(t, f.keeper.Params.Set(f.ctx, p))
			}
			healthy := make([]int64, n)
			for i, p := range tc.powers {
				healthy[i] = p
				if p == 0 {
					healthy[i] = 100
				}
			}
			commitEpoch(t, f, vals, healthy, blocks, nil)
			require.NoError(t, f.keeper.ComputeEpoch(f.ctx, 1))
			for _, v := range vals {
				requireWarp(t, f, v.val, "82", 1)
			}

			signs := map[int]int{}
			for _, i := range tc.below {
				signs[i] = 49
			}
			for _, i := range tc.atFloor {
				signs[i] = 50
			}
			for _, i := range tc.down {
				signs[i] = 0
			}
			commitEpoch(t, f, vals, tc.powers, blocks, func(b, i int) bool {
				k, ok := signs[i]
				return ok && b >= k
			})
			em := freshEvents(f)
			require.NoError(t, f.keeper.ComputeEpoch(f.ctx, 2))
			outs := eventsOf(em, types.EventTypeOutage)
			held := eventsOf(em, types.EventTypeWarpHeld)
			if !tc.outage {
				require.Empty(t, outs)
				for i, v := range vals {
					s := snapOf(t, f, 2, v.val)
					require.False(t, s.Outage)
					if tc.powers[i] == 0 {
						continue
					}
					w, _, err := f.keeper.GetWarp(f.ctx, v.val)
					require.NoError(t, err)
					require.Equal(t, uint64(2), w.LastEpoch, "WARP steps when there is no outage")
					if k, ok := signs[i]; ok && k < 50 {
						require.True(t, w.Value.LT(math.LegacyNewDec(82)), "validator %d below the floor: WARP falls, got %s", i, w.Value)
					} else if !ok {
						require.True(t, w.Value.GT(math.LegacyNewDec(82)), "validator %d healthy: WARP rises, got %s", i, w.Value)
					}
				}
				requireV16b(t, f, 2)
				return
			}
			require.Len(t, outs, 1)
			ev := outs[0]
			require.True(t, hasAttr(ev, types.AttributeKeyEpochID, "2"))
			require.True(t, hasAttr(ev, types.AttributeKeyValidatorsBelow, tc.valsBelow))
			require.True(t, hasAttr(ev, types.AttributeKeyValidatorsCounted, tc.valsCounted))
			require.True(t, hasAttr(ev, types.AttributeKeyPowerBelow, tc.powerBelow))
			require.True(t, hasAttr(ev, types.AttributeKeyPowerCounted, tc.powerCounted))
			require.True(t, hasAttr(ev, types.AttributeKeyOutageShare, tc.share))
			require.True(t, hasAttr(ev, types.AttributeKeyUptimeFloor, "0.500000000000000000"))
			require.Len(t, held, n, "every scored validator's WARP is held")
			for i, v := range vals {
				s := snapOf(t, f, 2, v.val)
				require.True(t, s.Outage, "validator %d", i)
				requireWarp(t, f, v.val, "82", 1)
				requireSnapshotWarp(t, f, 2, v.val, "82")
				require.True(t, hasAttr(held[i], types.AttributeKeyReason, types.WarpHeldReasonOutage))
				require.True(t, hasAttr(held[i], types.AttributeKeyWarp, "82.000000000000000000"))
				if tc.powers[i] != 0 {
					require.NotNil(t, s.Ps, "the epoch is scored as any other")
					ep, found, err := f.keeper.GetEP(f.ctx, v.val)
					require.NoError(t, err)
					require.True(t, found)
					want := int64(0)
					if s.Ps.IsPositive() {
						want = 1
					}
					require.Equal(t, want, ep.AccumulatedEp.Int64(), "EP follows the PS as in any epoch")
				}
			}
			requireV16b(t, f, 2)
		})
	}
}

// Ruling 5, the telemetry grace, through a validator's run of epochs beside two
// healthy ones (so no epoch is an outage):
//
//	1, 2  healthy: WARP 82, 83.8; EP 0 (first seen), then 1
//	3     missing: grace. No PS, WARP held at 83.8, EP unchanged
//	4     missing again: PS 0 on telemetry alone; WARP falls to 29.33
//	5     healthy
//	6     missing: a new run, so grace again
//	7     not ACTIVE: no snapshot
//	8     missing: the previous epoch has no snapshot, so a new run: grace
func TestPSv2_TelemetryGraceThenZero(t *testing.T) {
	x, fx := valFor("ps2-grace-op-seed-xx", "ps2-grace-cons-seedxx")
	h1, fh1 := valFor("ps2-grace-op-seed-h1", "ps2-grace-cons-seedh1")
	h2, fh2 := valFor("ps2-grace-op-seed-h2", "ps2-grace-cons-seedh2")
	vr := mockVRKeeper{statuses: map[string]vrtypes.Status{}}
	f := initEpochFixtureWithVR(t, mockStakingKeeper{validators: []stakingtypes.ValidatorI{fx, fh1, fh2}}, vr)
	epoch := func(e uint64, xSigned bool) *sdk.EventManager {
		t.Helper()
		seedCounters(t, f, h1, 100, 0)
		seedCounters(t, f, h2, 100, 0)
		if xSigned {
			seedCounters(t, f, x, 100, 0)
		}
		em := freshEvents(f)
		require.NoError(t, f.keeper.ComputeEpoch(f.ctx, e))
		requireV16b(t, f, e)
		return em
	}
	requireEP := func(ep int64, last uint64) {
		t.Helper()
		st, found, err := f.keeper.GetEP(f.ctx, x)
		require.NoError(t, err)
		require.True(t, found)
		require.Equal(t, ep, st.AccumulatedEp.Int64(), "EP")
		require.Equal(t, last, st.LastEpochUpdate, "EP last_epoch_update")
	}

	epoch(1, true)
	epoch(2, true)
	requireWarp(t, f, x, "83.8", 2)
	requireEP(1, 2)

	em := epoch(3, false)
	s := snapOf(t, f, 3, x)
	require.True(t, s.TelemetryMissing)
	require.True(t, s.TelemetryGrace)
	require.Nil(t, s.Ps, "a grace epoch has no PS")
	require.Nil(t, s.UptimeSignal)
	require.True(t, s.ComputedScore.IsZero())
	requireDec(t, "0", s.WeightUptime, "weight_uptime")
	requireWarp(t, f, x, "83.8", 2)
	requireSnapshotWarp(t, f, 3, x, "83.8")
	requireEP(1, 3)
	held := eventsOf(em, types.EventTypeWarpHeld)
	require.Len(t, held, 1)
	require.True(t, hasAttr(held[0], types.AttributeKeyReason, types.WarpHeldReasonTelemetryGrace))
	require.True(t, hasAttr(held[0], types.AttributeKeyValidator, x.String()))
	scored := eventsOf(em, types.EventTypeScoreComputed)
	require.True(t, hasAttr(scored[0], types.AttributeKeyTelemetryGrace, "true"))
	require.True(t, hasAttr(scored[0], types.AttributeKeyPS, ""))

	epoch(4, false)
	s = snapOf(t, f, 4, x)
	require.True(t, s.TelemetryMissing)
	require.False(t, s.TelemetryGrace)
	requireDec(t, "0", s.Ps, "ps")
	requireDec(t, "0", s.UptimeSignal, "uptime signal")
	requireDec(t, "1", s.WeightUptime, "weight_uptime")
	requireWarp(t, f, x, "29.33", 4)
	requireEP(1, 4)

	epoch(5, true)
	require.False(t, snapOf(t, f, 5, x).TelemetryMissing)
	epoch(6, false)
	require.True(t, snapOf(t, f, 6, x).TelemetryGrace, "a new run starts with grace")

	vr.statuses[x.String()] = vrtypes.Status_STATUS_QUARANTINED
	epoch(7, false)
	_, found, err := f.keeper.GetSnapshot(f.ctx, 7, x)
	require.NoError(t, err)
	require.False(t, found)
	vr.statuses[x.String()] = vrtypes.Status_STATUS_ACTIVE
	epoch(8, false)
	require.True(t, snapOf(t, f, 8, x).TelemetryGrace, "an unscored epoch breaks the run")
}

// Legacy F7 regression. Before v0.13.0 ids were height / length, so doubling the
// length reuses ids. Validator x is graced in epoch 2, healthy in 3 and 4; the
// length then doubles, and the next close is epoch 3 again. Missing telemetry
// there starts a new run (grace), although the snapshot under epoch 2 is a
// missing one: x's last close was epoch 4, not 2. Missing again at the next
// close (epoch 4, last close 3) continues the run: PS 0.
func TestPSv2_GraceIgnoresAStaleSnapshotAfterTheEpochLengthGrows(t *testing.T) {
	f, vals := newPSFixture(t, 3, nil)
	x := vals[2].val
	epoch := func(e uint64, xUp bool) types.ParticipationScoreSnapshot {
		t.Helper()
		seedCounters(t, f, vals[0].val, 100, 0)
		seedCounters(t, f, vals[1].val, 100, 0)
		if xUp {
			seedCounters(t, f, x, 100, 0)
		}
		require.NoError(t, f.keeper.ComputeEpoch(f.ctx, e))
		requireV16b(t, f, e)
		return snapOf(t, f, e, x)
	}
	epoch(1, true)
	require.True(t, epoch(2, false).TelemetryGrace)
	epoch(3, true)
	epoch(4, true)

	s := epoch(3, false) // the first close after the length doubled
	require.True(t, s.TelemetryMissing)
	require.True(t, s.TelemetryGrace, "a stale snapshot of epoch 2 does not continue a run")
	require.Nil(t, s.Ps)

	s = epoch(4, false)
	require.True(t, s.TelemetryMissing)
	require.False(t, s.TelemetryGrace, "the run goes on from the close just before")
	requireDec(t, "0", s.Ps, "ps")
}

// A validator scored for the first time with missing telemetry is graced and
// its EP is created at 0, as any first observation.
func TestPSv2_GraceOnTheFirstObservation(t *testing.T) {
	f, vals := newPSFixture(t, 1, nil)
	require.NoError(t, f.keeper.ComputeEpoch(f.ctx, 1))
	s := snapOf(t, f, 1, vals[0].val)
	require.True(t, s.TelemetryGrace)
	_, found, err := f.keeper.GetWarp(f.ctx, vals[0].val)
	require.NoError(t, err)
	require.False(t, found, "no WARP is started by an epoch without evidence")
	require.Nil(t, s.Warp)
	ep, found, err := f.keeper.GetEP(f.ctx, vals[0].val)
	require.NoError(t, err)
	require.True(t, found)
	require.True(t, ep.AccumulatedEp.IsZero())
	requireV16b(t, f, 1)
}

// Decision F4: a validator in every commit that signed none of them, with a
// vote on the open proposal (as the others have) and its share of the turns,
// scores PS 0 on uptime alone, epoch after epoch: no block quality and no
// governance input, EP never earned and its WARP falling. Before the decision
// it kept PS 15 from its vote and earned EP every epoch. Its power is under a
// third (90 of 290), so no epoch is an outage. Signing one block brings the
// other signals back.
func TestPSv2_SigningNothingScoresZeroWhateverElse(t *testing.T) {
	gov := newFakeGov()
	f, vals := newPSFixture(t, 3, gov)
	off := vals[2]
	gov.activate(t, f, 1)
	for _, v := range vals {
		gov.vote(t, f, 1, v.val)
	}
	powers := []int64{100, 100, 90}
	prevWarp := types.DefaultWarpInitial()
	for e := uint64(1); e <= 4; e++ {
		commitEpoch(t, f, vals, powers, 100, func(_, i int) bool { return i == 2 })
		em := freshEvents(f)
		require.NoError(t, f.keeper.ComputeEpoch(f.ctx, e))
		require.Empty(t, eventsOf(em, types.EventTypeOutage), "epoch %d", e)
		requireV16b(t, f, e)
		s := snapOf(t, f, e, off.val)
		require.Equal(t, uint64(0), s.BlocksSigned)
		require.Equal(t, uint64(100), s.BlocksMissed)
		require.True(t, s.ProposerTurnsExpected.GT(math.LegacyNewDec(30)), "it had its turns: %s", s.ProposerTurnsExpected)
		require.Equal(t, uint64(1), s.GovProposalsVoted)
		requireDec(t, "0", s.Ps, "ps")
		requireDec(t, "0", s.UptimeSignal, "uptime signal")
		require.Nil(t, s.BlockQualitySignal)
		require.Nil(t, s.GovernanceSignal)
		requireDec(t, "1", s.WeightUptime, "weight_uptime")
		requireDec(t, "0", s.WeightBlockQuality, "weight_block_quality")
		requireDec(t, "0", s.WeightGovernance, "weight_governance")
		require.True(t, s.ComputedScore.IsZero())
		require.NotNil(t, s.Warp)
		require.True(t, s.Warp.LT(prevWarp), "epoch %d: WARP %s does not fall from %s", e, s.Warp, prevWarp)
		prevWarp = *s.Warp
		ep, found, err := f.keeper.GetEP(f.ctx, off.val)
		require.NoError(t, err)
		require.True(t, found)
		require.True(t, ep.AccumulatedEp.IsZero(), "epoch %d: EP %s", e, ep.AccumulatedEp)
		healthy := snapOf(t, f, e, vals[0].val)
		requireDec(t, "100", healthy.Ps, "a signer's ps")
	}

	commitEpoch(t, f, vals, powers, 100, func(b, i int) bool { return i == 2 && b > 0 })
	require.NoError(t, f.keeper.ComputeEpoch(f.ctx, 5))
	requireV16b(t, f, 5)
	s := snapOf(t, f, 5, off.val)
	require.Equal(t, uint64(1), s.BlocksSigned)
	requireDec(t, "100", s.GovernanceSignal, "governance")
	require.NotNil(t, s.BlockQualitySignal)
	require.True(t, s.Ps.IsPositive())
}

// S11 review, W2b-F1: a validator missing from a commit of the epoch after its
// first one left the CometBFT set and entered it again, or entered it twice.
// Proposer selection restarted it each time, so its block quality has no input
// for the epoch, renormalised like any missing signal; one that only joined
// mid-epoch, or stayed in, keeps it. Four validators of equal power over 100
// blocks (heights 1 to 100); validator 3 signs whenever it is in the set.
func TestPSv2_ReenteringTheSetDropsBlockQuality(t *testing.T) {
	for _, tc := range []struct {
		name      string
		in        func(b int) bool
		first     uint64 // the height of its first commit
		reentered bool
	}{
		{"in all epoch", func(int) bool { return true }, 1, false},
		{"joined at block 40", func(b int) bool { return b >= 40 }, 41, false},
		{"left at block 40, back at 60", func(b int) bool { return b < 40 || b >= 60 }, 1, true},
		{"joined at 10, left at 30, joined again at 70", func(b int) bool { return (b >= 10 && b < 30) || b >= 70 }, 11, true},
		{"out for one block only", func(b int) bool { return b != 50 }, 1, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, vals := newPSFixture(t, 4, nil)
			x := vals[3].val
			commitShaped(t, f, vals, []int64{100, 100, 100, 100}, 100, func(b, i int) int {
				if i == 3 && !tc.in(b) {
					return outOfSet
				}
				return signs
			})
			first, err := f.keeper.EpochFirstCommit.Get(f.ctx, x.Bytes())
			require.NoError(t, err)
			require.Equal(t, tc.first, first, "first commit")

			require.NoError(t, f.keeper.ComputeEpoch(f.ctx, 1))
			requireV16b(t, f, 1)
			s := snapOf(t, f, 1, x)
			require.Equal(t, tc.reentered, s.ReenteredSet)
			require.False(t, s.TelemetryMissing)
			require.True(t, s.ProposerTurnsExpected.GTE(math.LegacyNewDec(3)), "turns enough for input: %s", s.ProposerTurnsExpected)
			if tc.reentered {
				require.Nil(t, s.BlockQualitySignal)
				requireDec(t, "0", s.WeightBlockQuality, "weight_block_quality")
				requireDec(t, "1", s.WeightUptime, "weight_uptime")
				requireDec(t, "100", s.Ps, "ps on uptime alone")
			} else {
				requireDec(t, "100", s.BlockQualitySignal, "block quality")
			}
			for _, v := range vals[:3] {
				o := snapOf(t, f, 1, v.val)
				require.False(t, o.ReenteredSet)
				require.NotNil(t, o.BlockQualitySignal)
			}
			_, err = f.keeper.EpochFirstCommit.Get(f.ctx, x.Bytes())
			require.ErrorIs(t, err, collections.ErrNotFound, "the next epoch starts afresh")
		})
	}
}

// S11 review, W2b-F4: uptime observations too few to be evidence are missing
// telemetry (the grace path), not "signed nothing". After two healthy epochs,
// validator 3 is out of the set in epoch 3 until its last k blocks and absent
// from those. The most observations are 100, so fewer than 10 are too few:
// k = 1, 2 or 9 is graced, with no PS, its WARP held and EP unchanged. k = 10
// is evidence: in ten commits and signing none scores PS 0 and its WARP steps
// down, as does being present all epoch and signing nothing (k = 100).
func TestPSv2_TooFewObservationsAreMissingTelemetry(t *testing.T) {
	for _, tc := range []struct {
		k     int
		grace bool
	}{{1, true}, {2, true}, {9, true}, {10, false}, {100, false}} {
		t.Run(fmt.Sprintf("in the last %d blocks", tc.k), func(t *testing.T) {
			f, vals := newPSFixture(t, 4, nil)
			x := vals[3].val
			powers := []int64{100, 100, 100, 100}
			for e := uint64(1); e <= 2; e++ {
				commitEpoch(t, f, vals, powers, 100, nil)
				require.NoError(t, f.keeper.ComputeEpoch(f.ctx, e))
				requireV16b(t, f, e)
			}
			before := snapOf(t, f, 2, x).Warp
			require.NotNil(t, before)
			epBefore, found, err := f.keeper.GetEP(f.ctx, x)
			require.NoError(t, err)
			require.True(t, found)
			require.Equal(t, int64(1), epBefore.AccumulatedEp.Int64())

			commitShaped(t, f, vals, powers, 100, func(b, i int) int {
				switch {
				case i != 3:
					return signs
				case b < 100-tc.k:
					return outOfSet
				default:
					return absentVote
				}
			})
			em := freshEvents(f)
			require.NoError(t, f.keeper.ComputeEpoch(f.ctx, 3))
			require.Empty(t, eventsOf(em, types.EventTypeOutage))
			requireV16b(t, f, 3)
			s := snapOf(t, f, 3, x)
			require.Equal(t, uint64(0), s.BlocksSigned)
			require.Equal(t, uint64(tc.k), s.BlocksMissed)
			require.False(t, s.ReenteredSet)
			require.Equal(t, tc.grace, s.TelemetryMissing, "telemetry missing")
			require.Equal(t, tc.grace, s.TelemetryGrace, "telemetry grace")
			ep, found, err := f.keeper.GetEP(f.ctx, x)
			require.NoError(t, err)
			require.True(t, found)
			if tc.grace {
				require.Nil(t, s.Ps)
				require.Nil(t, s.UptimeSignal)
				requireWarp(t, f, x, before.String(), 2)
				requireSnapshotWarp(t, f, 3, x, before.String())
				require.Equal(t, int64(1), ep.AccumulatedEp.Int64(), "EP unchanged")
				held := eventsOf(em, types.EventTypeWarpHeld)
				require.Len(t, held, 1)
				require.True(t, hasAttr(held[0], types.AttributeKeyReason, types.WarpHeldReasonTelemetryGrace))
			} else {
				requireDec(t, "0", s.Ps, "ps")
				requireDec(t, "0", s.UptimeSignal, "uptime signal")
				require.Nil(t, s.BlockQualitySignal)
				require.NotNil(t, s.Warp)
				require.True(t, s.Warp.LT(*before), "WARP %s does not step down from %s", s.Warp, before)
				require.Equal(t, int64(1), ep.AccumulatedEp.Int64(), "no EP earned")
				require.Empty(t, eventsOf(em, types.EventTypeWarpHeld))
			}
		})
	}
}

// S11 review, W2c-F2: a second short epoch in a row scores PS 0 only when the
// validator signed none of its blocks. After two healthy epochs, validator 3
// is in the set only for the last 9 blocks of epochs 3 and 4 (100 blocks, so
// fewer than 10 observations is too few). Signing them, it is graced both
// times and its WARP held; absent from them, it is graced in epoch 3 and
// scores PS 0 in epoch 4, its WARP falling. Absent in epoch 3 and signing in
// epoch 4, it is graced both times.
func TestPSv2_ShortEpochsInARow(t *testing.T) {
	for _, tc := range []struct {
		name         string
		signs        [2]bool // in epochs 3 and 4
		zeroInSecond bool
	}{
		{"signing in both", [2]bool{true, true}, false},
		{"signing in neither", [2]bool{false, false}, true},
		{"signing in the second only", [2]bool{false, true}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, vals := newPSFixture(t, 4, nil)
			x := vals[3].val
			powers := []int64{100, 100, 100, 100}
			for e := uint64(1); e <= 2; e++ {
				commitEpoch(t, f, vals, powers, 100, nil)
				require.NoError(t, f.keeper.ComputeEpoch(f.ctx, e))
			}
			held := snapOf(t, f, 2, x).Warp
			require.NotNil(t, held)
			for k, e := range []uint64{3, 4} {
				commitShaped(t, f, vals, powers, 100, func(b, i int) int {
					switch {
					case i != 3:
						return signs
					case b < 91:
						return outOfSet
					case tc.signs[k]:
						return signs
					default:
						return absentVote
					}
				})
				require.NoError(t, f.keeper.ComputeEpoch(f.ctx, e))
				requireV16b(t, f, e)
				s := snapOf(t, f, e, x)
				require.True(t, s.TelemetryMissing, "epoch %d", e)
				require.Equal(t, uint64(9), s.BlocksSigned+s.BlocksMissed)
				if e == 4 && tc.zeroInSecond {
					require.False(t, s.TelemetryGrace)
					requireDec(t, "0", s.Ps, "ps")
					require.True(t, s.Warp.LT(*held), "WARP %s does not fall from %s", s.Warp, held)
					continue
				}
				require.True(t, s.TelemetryGrace, "epoch %d", e)
				require.Nil(t, s.Ps)
				requireWarp(t, f, x, held.String(), 2)
			}
		})
	}
}

// S11 review, W2c-F5: a graced epoch decays the idle epochs before it, as a
// scored one does, and holds only itself. Validator 3 earns EP for 40 epochs
// (EP 39), is quarantined and out of the set for 30, then returns in epoch 71:
// for the last 9 blocks (graced) or for all 100 (scored). With ep_decay 0.05,
// both decay the 30 idle epochs: 39 × 0.95^30 truncates to 8. The graced
// return earns nothing for epoch 71, the full one earns 1; the healthy epoch
// 72 adds 1 to each. Before the fix the graced return kept all 39.
func TestPSv2_GraceDecaysTheIdleGapBeforeIt(t *testing.T) {
	decay := math.LegacyMustNewDecFromStr("0.05")
	gapDecayed := keeper.DecayEPForTest(math.NewInt(39), 30, decay)
	require.Equal(t, int64(8), gapDecayed.Int64())
	for _, tc := range []struct {
		lastK            int
		grace            bool
		after71, after72 int64
	}{
		{9, true, 8, 9},
		{100, false, 9, 10},
	} {
		t.Run(fmt.Sprintf("back for the last %d blocks", tc.lastK), func(t *testing.T) {
			vr := mockVRKeeper{statuses: map[string]vrtypes.Status{}}
			f, vals := newPSFixtureWithVR(t, 4, nil, vr)
			x := vals[3].val
			p, err := f.keeper.Params.Get(f.ctx)
			require.NoError(t, err)
			p.EpDecay = decay
			require.NoError(t, f.keeper.Params.Set(f.ctx, p))
			powers := []int64{100, 100, 100, 100}
			ep := func() int64 {
				t.Helper()
				st, found, err := f.keeper.GetEP(f.ctx, x)
				require.NoError(t, err)
				require.True(t, found)
				return st.AccumulatedEp.Int64()
			}
			e := uint64(1)
			for ; e <= 40; e++ {
				commitEpoch(t, f, vals, powers, 100, nil)
				require.NoError(t, f.keeper.ComputeEpoch(f.ctx, e))
			}
			require.Equal(t, int64(39), ep())
			vr.statuses[x.String()] = vrtypes.Status_STATUS_QUARANTINED
			for ; e <= 70; e++ {
				commitShaped(t, f, vals, powers, 100, func(_, i int) int {
					if i == 3 {
						return outOfSet
					}
					return signs
				})
				require.NoError(t, f.keeper.ComputeEpoch(f.ctx, e))
			}
			require.Equal(t, int64(39), ep(), "not scored: nothing written")
			vr.statuses[x.String()] = vrtypes.Status_STATUS_ACTIVE
			commitShaped(t, f, vals, powers, 100, func(b, i int) int {
				if i == 3 && b < 100-tc.lastK {
					return outOfSet
				}
				return signs
			})
			require.NoError(t, f.keeper.ComputeEpoch(f.ctx, 71))
			requireV16b(t, f, 71)
			require.Equal(t, tc.grace, snapOf(t, f, 71, x).TelemetryGrace)
			require.Equal(t, tc.after71, ep(), "after epoch 71")
			commitEpoch(t, f, vals, powers, 100, nil)
			require.NoError(t, f.keeper.ComputeEpoch(f.ctx, 72))
			require.Equal(t, tc.after72, ep(), "after epoch 72")
		})
	}
}

// S11 review, W2c-F3 (documented cost): a block of the epoch whose commit is
// not recorded (the first block after a restart from an exported genesis, a
// BeginBlock without CometInfo, a swallowed RecordEpochVotes error) leaves
// every validator one observation short of the blocks since its first commit,
// so every validator reads as having re-entered the set: no block-quality
// input for anyone that epoch, uptime and governance carry the PS.
func TestPSv2_ABlockWithoutARecordedCommitDropsBlockQualityForAll(t *testing.T) {
	f, vals := newPSFixture(t, 4, nil)
	powers := []int64{100, 100, 100, 100}
	commitEpoch(t, f, vals, powers, 50, nil)
	c := sdk.UnwrapSDKContext(f.ctx)
	f.ctx = c.WithBlockHeight(c.BlockHeight() + 1) // no commit recorded at this height
	commitEpoch(t, f, vals, powers, 49, nil)
	require.NoError(t, f.keeper.ComputeEpoch(f.ctx, 1))
	requireV16b(t, f, 1)
	for _, v := range vals {
		s := snapOf(t, f, 1, v.val)
		require.Equal(t, uint64(99), s.BlocksSigned)
		require.True(t, s.ReenteredSet)
		require.Nil(t, s.BlockQualitySignal)
		requireDec(t, "100", s.Ps, "ps on uptime alone")
	}
}

// S11 review, W2c-F4 (documented cost): the evidence bar is taken over the
// validators scored at the close. When the validators that were in the set all
// epoch are not scored (here, quarantined at the close), the bar falls to one
// observation, and a validator that entered the set for the last block and
// missed it is scored as one that signed nothing: PS 0.
func TestPSv2_TheEvidenceBarFollowsTheScoredValidators(t *testing.T) {
	vr := mockVRKeeper{statuses: map[string]vrtypes.Status{}}
	f, vals := newPSFixtureWithVR(t, 3, nil, vr)
	x := vals[2].val
	powers := []int64{100, 100, 100}
	for e := uint64(1); e <= 2; e++ {
		commitEpoch(t, f, vals, powers, 100, nil)
		require.NoError(t, f.keeper.ComputeEpoch(f.ctx, e))
	}
	commitShaped(t, f, vals, powers, 100, func(b, i int) int {
		switch {
		case i != 2:
			return signs
		case b < 99:
			return outOfSet
		default:
			return absentVote
		}
	})
	vr.statuses[vals[0].val.String()] = vrtypes.Status_STATUS_QUARANTINED
	vr.statuses[vals[1].val.String()] = vrtypes.Status_STATUS_QUARANTINED
	require.NoError(t, f.keeper.ComputeEpoch(f.ctx, 3))
	requireV16b(t, f, 3)
	s := snapOf(t, f, 3, x)
	require.Equal(t, uint64(1), s.BlocksMissed)
	require.False(t, s.TelemetryMissing, "one observation meets a bar of one")
	requireDec(t, "0", s.Ps, "ps")
}

// V-16b holds on what ComputeEpoch writes and names each kind of breach in a
// snapshot written around it.
func TestPSv2Invariant_CleanAndBroken(t *testing.T) {
	gov := newFakeGov()
	f, vals := newPSFixture(t, 4, gov)
	gov.activate(t, f, 1)
	gov.vote(t, f, 1, vals[0].val)
	runBlocks(t, f, vals[:3], 0, 1, 2, 0, 1, 2, 0, 1, 2, 0, 1, 2) // vals[3] has missing telemetry
	require.NoError(t, f.keeper.ComputeEpoch(f.ctx, 1))
	requireV16b(t, f, 1)

	good := snapOf(t, f, 1, vals[0].val)
	requireDec(t, "100", good.BlockQualitySignal, "block quality")
	requireDec(t, "100", good.GovernanceSignal, "governance")
	requireDec(t, "100", good.Ps, "ps")

	for _, tc := range []struct {
		name   string
		mutate func(s *types.ParticipationScoreSnapshot)
		want   string
	}{
		{"pre-v2 version", func(s *types.ParticipationScoreSnapshot) { s.PsVersion = 0 }, "ps_version 0"},
		{"ps off its signals", func(s *types.ParticipationScoreSnapshot) {
			p := math.LegacyNewDec(99)
			s.Ps = &p
			s.ComputedScore = types.ComputedScore(p)
		}, "is not its weighted signals"},
		{"computed_score off the ps", func(s *types.ParticipationScoreSnapshot) { s.ComputedScore = math.LegacyOneDec().QuoInt64(2) }, "is not ps/100"},
		{"weights that do not sum to 1", func(s *types.ParticipationScoreSnapshot) {
			w := math.LegacyNewDecWithPrec(5, 1)
			s.WeightBlockQuality = &w
		}, "weights sum to"},
		{"a weight without its signal", func(s *types.ParticipationScoreSnapshot) { s.GovernanceSignal = nil }, "weight_governance"},
		{"grace with a ps", func(s *types.ParticipationScoreSnapshot) { s.TelemetryGrace, s.TelemetryMissing = true, true }, "telemetry_grace true"},
		{"block quality off its counts", func(s *types.ParticipationScoreSnapshot) { s.BlocksProposed = 1 }, "block_quality_signal"},
		{"governance off its counts", func(s *types.ParticipationScoreSnapshot) { s.GovProposalsVoted = 2 }, "voted on 2 of 1"},
		{"a ps without a block signed", func(s *types.ParticipationScoreSnapshot) { s.BlocksSigned, s.BlocksMissed = 0, 12 }, "signed no block of 12"},
		{"outage on one snapshot only", func(s *types.ParticipationScoreSnapshot) { s.Outage = true }, "differs from the epoch's other snapshots"},
		{"block quality after re-entering the set", func(s *types.ParticipationScoreSnapshot) { s.ReenteredSet = true }, "re-entered the set, yet block quality"},
		{"missing telemetry with enough observations", func(s *types.ParticipationScoreSnapshot) { s.TelemetryMissing = true }, "telemetry_missing true with 12 signed and 0 missed, 1 needed"},
		{"too few observations, telemetry not missing", func(s *types.ParticipationScoreSnapshot) { s.BlocksSigned = 0 }, "telemetry_missing false with 0 signed and 0 missed, 1 needed"},
		{"a short epoch with signatures scored", func(s *types.ParticipationScoreSnapshot) { s.TelemetryMissing = true }, "scored on missing telemetry, yet signed 12 blocks"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bad := good
			tc.mutate(&bad)
			require.NoError(t, f.keeper.SetSnapshot(f.ctx, 1, vals[0].val, bad))
			msg, broken := f.keeper.PSv2Invariant(f.ctx, 1)
			require.True(t, broken, "not caught")
			require.Contains(t, msg, tc.want)
			require.NoError(t, f.keeper.SetSnapshot(f.ctx, 1, vals[0].val, good))
			requireV16b(t, f, 1)
		})
	}

	// A held WARP that moved anyway: the graced validator's row written in the
	// epoch that held it.
	require.NoError(t, f.keeper.SetWarp(f.ctx, vals[3].val, types.WarpState{
		ValidatorAddress: vals[3].val.String(), Value: math.LegacyNewDec(50), LastEpoch: 1,
	}))
	msg, broken := f.keeper.PSv2Invariant(f.ctx, 1)
	require.True(t, broken)
	require.Contains(t, msg, "which held it")

	// A stepped WARP whose row was never written in the epoch.
	require.NoError(t, f.keeper.SetWarp(f.ctx, vals[0].val, types.WarpState{
		ValidatorAddress: vals[0].val.String(), Value: *good.Warp, LastEpoch: 0,
	}))
	msg, broken = f.keeper.PSv2Invariant(f.ctx, 1)
	require.True(t, broken)
	require.Contains(t, msg, "was not written to the row in epoch 1")
}
