package types_test

import (
	"testing"

	"cosmossdk.io/math"
	"github.com/stretchr/testify/require"

	"github.com/saicon-network/saicon/chain/x/participation/types"
)

// Expected decimals were computed with Python's decimal module at 18 places,
// half to even, which is LegacyDec's rounding.

func decp(s string) *math.LegacyDec {
	d := math.LegacyMustNewDecFromStr(s)
	return &d
}

// Renormalisation: a signal with no input is dropped and the remaining weights
// are scaled to sum to 1; no signal at all is no PS.
func TestWeighSignals_Renormalises(t *testing.T) {
	for _, tc := range []struct {
		name       string
		s          types.Signals
		ps         string
		wu, wb, wg string
	}{
		{"all three", types.Signals{Uptime: decp("90"), BlockQuality: decp("50"), Governance: decp("50")},
			"70", "0.5", "0.35", "0.15"},
		{"no governance input", types.Signals{Uptime: decp("90"), BlockQuality: decp("50")},
			"73.529411764705882353", "0.588235294117647059", "0.411764705882352941", "0"},
		{"no block-quality input", types.Signals{Uptime: decp("90"), Governance: decp("50")},
			"80.769230769230769231", "0.769230769230769231", "0", "0.230769230769230769"},
		{"uptime alone", types.Signals{Uptime: decp("37.5")},
			"37.5", "1", "0", "0"},
		{"block quality and governance alone", types.Signals{BlockQuality: decp("100"), Governance: decp("0")},
			"70", "0", "0.7", "0.3"},
		{"a signal above 100 is clamped", types.Signals{Uptime: decp("250")},
			"100", "1", "0", "0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w, ok := types.WeighSignals(tc.s)
			require.True(t, ok)
			require.Equal(t, math.LegacyMustNewDecFromStr(tc.ps).String(), w.PS.String(), "ps")
			require.Equal(t, math.LegacyMustNewDecFromStr(tc.wu).String(), w.WeightUptime.String(), "weight_uptime")
			require.Equal(t, math.LegacyMustNewDecFromStr(tc.wb).String(), w.WeightBlockQuality.String(), "weight_block_quality")
			require.Equal(t, math.LegacyMustNewDecFromStr(tc.wg).String(), w.WeightGovernance.String(), "weight_governance")
		})
	}

	w, ok := types.WeighSignals(types.Signals{})
	require.False(t, ok, "no input, no PS")
	require.True(t, w.PS.IsZero())
	require.True(t, w.WeightUptime.IsZero())
}

// The Register v1.0 weights sum to 1, so with every signal present the PS is
// the plain weighted sum.
func TestPSWeights_SumToOne(t *testing.T) {
	sum := types.WeightUptime().Add(types.WeightBlockQuality()).Add(types.WeightGovernance())
	require.True(t, sum.Equal(math.LegacyOneDec()), sum.String())
}

// Block quality is proposed / (expected − 2⅛), capped at 100: a shortfall that
// proposer selection alone can produce costs nothing, proposing nothing is 0,
// and a shortfall beyond the tolerance is graded against the turns that were
// due.
func TestBlockQualitySignal(t *testing.T) {
	three := math.LegacyNewDec(3)
	require.Equal(t, "2.125000000000000000", types.BlockQualityTolerance().String())
	for _, tc := range []struct {
		name     string
		proposed uint64
		expected string
		want     string // "" is no input
	}{
		{"full share", 6, "6", "100"},
		{"two turns short is within the tolerance", 4, "6", "100"},
		{"2.125 turns short is exactly the tolerance", 4, "6.125", "100"},
		{"three turns short", 3, "6", "77.419354838709677419"},
		{"three turns short of ten", 7, "10", "88.888888888888888889"},
		{"nothing", 0, "6", "0"},
		{"more than the share is capped", 9, "6", "100"},
		{"at the floor, one proposal", 1, "3", "100"},
		{"at the floor, nothing", 0, "3", "0"},
		{"just below the floor", 3, "2.999999999999999999", ""},
		{"no turns", 0, "0", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := types.BlockQualitySignal(tc.proposed, math.LegacyMustNewDecFromStr(tc.expected), three)
			if tc.want == "" {
				require.Nil(t, got)
				return
			}
			require.NotNil(t, got)
			require.Equal(t, math.LegacyMustNewDecFromStr(tc.want).String(), got.String())
		})
	}
	require.Nil(t, types.BlockQualitySignal(5, math.LegacyNewDec(5), math.LegacyDec{}), "an unset floor is no input")
	require.Nil(t, types.BlockQualitySignal(5, math.LegacyDec{}, three), "unset turns are no input")
	require.Nil(t, types.BlockQualitySignal(0, math.LegacyNewDec(2), math.LegacyNewDec(2)),
		"a floor at or under the tolerance leaves no turns due: no input rather than a division by a non-positive number")
	require.True(t, types.MinBlockQualityMinExpected.GT(types.BlockQualityTolerance()),
		"the floor's lower bound keeps turns due whenever there is input")
}

func TestGovernanceSignal(t *testing.T) {
	require.Nil(t, types.GovernanceSignal(0, 0), "no proposal, no input")
	for _, tc := range []struct {
		voted, proposals uint64
		want             string
	}{
		{0, 1, "0"},
		{1, 1, "100"},
		{1, 2, "50"},
		{1, 3, "33.333333333333333333"},
		{2, 3, "66.666666666666666667"},
		{5, 2, "100"}, // never above 100
	} {
		got := types.GovernanceSignal(tc.voted, tc.proposals)
		require.NotNil(t, got)
		require.Equal(t, math.LegacyMustNewDecFromStr(tc.want).String(), got.String(), "%d of %d", tc.voted, tc.proposals)
	}
}

// Ruling 4: more than the threshold, by consensus power. A third of the power
// split equally ties with the default threshold, which is the same 18-decimal
// quotient, and is no outage, for powers summed from 18-decimal commit shares
// too; other splits of exactly a third are TestOutageAtExactlyAThird.
func TestIsOutage_Boundaries(t *testing.T) {
	third := types.DefaultOutageShareThreshold()
	require.Equal(t, "0.333333333333333333", third.String())
	d := math.LegacyMustNewDecFromStr
	share := math.LegacyOneDec().Quo(math.LegacyNewDec(3)) // one of three equal voters, per block
	oneOfThree := share.MulInt64(100)                      // over 100 commits
	for _, tc := range []struct {
		below, counted math.LegacyDec
		threshold      math.LegacyDec
		want           bool
	}{
		{d("1"), d("3"), third, false},
		{d("2"), d("6"), third, false},
		{oneOfThree, oneOfThree.MulInt64(3), third, false},
		{oneOfThree.MulInt64(2), oneOfThree.MulInt64(3), third, true},
		{d("33"), d("99"), third, false},
		{d("34"), d("100"), third, true},
		{d("33.4"), d("100"), third, true},
		{d("33.3"), d("100"), third, false},
		{d("1"), d("2"), third, true},
		{d("0"), d("0"), third, false},
		{d("1"), d("2"), math.LegacyNewDecWithPrec(5, 1), false},
		{d("3"), d("5"), math.LegacyNewDecWithPrec(5, 1), true},
	} {
		require.Equal(t, tc.want, types.IsOutage(tc.below, tc.counted, tc.threshold),
			"%s of %s against %s", tc.below, tc.counted, tc.threshold)
	}
	require.False(t, types.IsOutage(d("3"), d("3"), math.LegacyDec{}), "an unset threshold never freezes")
	require.False(t, types.IsOutage(d("3"), math.LegacyDec{}, third), "no counted power, no outage")
	require.True(t, types.OutageShare(d("1"), math.LegacyDec{}).IsZero())
}

// S11 review, W2b-F2: when the power below the floor is exactly a third,
// rounding at the 18th decimal decides. Each block's share is power / total
// rounded to 18 decimals, as RecordEpochVotes adds it, summed over 100 blocks.
// An equal split ties with the default threshold and is no outage; a third
// made of small shares beside one large one rounds just above it and is one.
// Deterministic either way.
func TestOutageAtExactlyAThird(t *testing.T) {
	third := types.DefaultOutageShareThreshold()
	for _, tc := range []struct {
		name          string
		below, others []int64
		share         string
		outage        bool
	}{
		{"3 of 9 equal", []int64{1, 1, 1}, []int64{1, 1, 1, 1, 1, 1}, "0.333333333333333333", false},
		{"6 of 18 equal", []int64{1, 1, 1, 1, 1, 1}, []int64{1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1}, "0.333333333333333333", false},
		{"6 x 1/18 below, one 12/18 up", []int64{1, 1, 1, 1, 1, 1}, []int64{12}, "0.333333333333333335", true},
		{"2 x 1/6 below, one 4/6 up", []int64{1, 1}, []int64{4}, "0.333333333333333334", true},
	} {
		var total int64
		for _, p := range append(append([]int64{}, tc.below...), tc.others...) {
			total += p
		}
		share := func(p int64) math.LegacyDec { return math.LegacyNewDec(p).Quo(math.LegacyNewDec(total)) }
		below, counted := math.LegacyZeroDec(), math.LegacyZeroDec()
		for b := 0; b < 100; b++ {
			for _, p := range tc.below {
				below = below.Add(share(p))
				counted = counted.Add(share(p))
			}
			for _, p := range tc.others {
				counted = counted.Add(share(p))
			}
		}
		require.Equal(t, tc.share, types.OutageShare(below, counted).String(), tc.name)
		require.Equal(t, tc.outage, types.IsOutage(below, counted, third), tc.name)
	}
}

// S11 review, W2b-F4: a tenth of the most observations, at least one.
func TestMinUptimeObservations(t *testing.T) {
	for most, want := range map[uint64]uint64{0: 1, 1: 1, 9: 1, 19: 1, 20: 2, 99: 9, 100: 10, 101: 10, 14400: 1440} {
		require.Equal(t, want, types.MinUptimeObservations(most), "most %d", most)
	}
}

func TestUptimeSignalAndComputedScore(t *testing.T) {
	require.Equal(t, "90.000000000000000000", types.UptimeSignal(math.LegacyMustNewDecFromStr("0.9")).String())
	require.Equal(t, "0.794117647058823529", types.ComputedScore(math.LegacyMustNewDecFromStr("79.411764705882352941")).String())
}

// The PS v2 parameters are required and held inside their hard bounds.
func TestParams_ValidatePSv2(t *testing.T) {
	require.NoError(t, types.DefaultParams().Validate())
	require.NoError(t, types.DefaultParams().ValidatePSv2())

	for _, tc := range []struct {
		name string
		set  func(p *types.Params)
		ok   bool
	}{
		{"floor unset", func(p *types.Params) { p.OutageUptimeFloor = math.LegacyDec{} }, false},
		{"floor at its minimum", func(p *types.Params) { p.OutageUptimeFloor = math.LegacyNewDecWithPrec(10, 2) }, true},
		{"floor below its minimum", func(p *types.Params) { p.OutageUptimeFloor = math.LegacyNewDecWithPrec(9, 2) }, false},
		{"floor at its maximum", func(p *types.Params) { p.OutageUptimeFloor = math.LegacyNewDecWithPrec(90, 2) }, true},
		{"floor above its maximum", func(p *types.Params) { p.OutageUptimeFloor = math.LegacyNewDecWithPrec(91, 2) }, false},
		{"threshold unset", func(p *types.Params) { p.OutageShareThreshold = math.LegacyDec{} }, false},
		{"threshold at its minimum", func(p *types.Params) { p.OutageShareThreshold = math.LegacyNewDecWithPrec(20, 2) }, true},
		{"threshold below its minimum", func(p *types.Params) { p.OutageShareThreshold = math.LegacyNewDecWithPrec(19, 2) }, false},
		{"threshold at its maximum", func(p *types.Params) { p.OutageShareThreshold = math.LegacyNewDecWithPrec(50, 2) }, true},
		{"threshold above its maximum", func(p *types.Params) { p.OutageShareThreshold = math.LegacyNewDecWithPrec(51, 2) }, false},
		{"threshold of 1 (never freezes)", func(p *types.Params) { p.OutageShareThreshold = math.LegacyOneDec() }, false},
		{"block-quality floor unset", func(p *types.Params) { p.BlockQualityMinExpected = math.LegacyDec{} }, false},
		{"block-quality floor of 3", func(p *types.Params) { p.BlockQualityMinExpected = math.LegacyNewDec(3) }, true},
		{"block-quality floor of 2.999999999999999999", func(p *types.Params) {
			p.BlockQualityMinExpected = math.LegacyMustNewDecFromStr("2.999999999999999999")
		}, false},
		{"block-quality floor of 2 (inside the tolerance)", func(p *types.Params) { p.BlockQualityMinExpected = math.LegacyNewDec(2) }, false},
		{"block-quality floor of 1", func(p *types.Params) { p.BlockQualityMinExpected = math.LegacyOneDec() }, false},
		{"block-quality floor of 0", func(p *types.Params) { p.BlockQualityMinExpected = math.LegacyZeroDec() }, false},
		{"block-quality floor of 10", func(p *types.Params) { p.BlockQualityMinExpected = math.LegacyNewDec(10) }, true},
		{"block-quality floor of 11", func(p *types.Params) { p.BlockQualityMinExpected = math.LegacyNewDec(11) }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := types.DefaultParams()
			tc.set(&p)
			if tc.ok {
				require.NoError(t, p.ValidatePSv2())
				require.NoError(t, p.Validate())
			} else {
				require.Error(t, p.ValidatePSv2())
				require.Error(t, p.Validate())
				require.NoError(t, p.ValidateWarp(), "the WARP part is unaffected")
			}
		})
	}
}

// The PS v2 genesis collections: valid addresses, no duplicates (by bytes, so
// one validator spelled under two prefixes is a duplicate), turns set and not
// negative.
func TestGenesisState_ValidatePSv2(t *testing.T) {
	const (
		valA     = "saicon1q85d869qu46e5ukwemwannkkh3xzhrrwm58ayr"
		valAOper = "saiconvaloper1q85d869qu46e5ukwemwannkkh3xzhrrwrn5ta7"
		valB     = "saicon1pyysjzgfpyysjzgfpyysjzgfpyysjzgfcen8fs"
	)
	ok := func() types.GenesisState {
		return types.GenesisState{
			Params:              types.DefaultParams(),
			EpochBlocksProposed: []types.EpochCount{{ValidatorAddress: valA, Count: 3}, {ValidatorAddress: valB, Count: 1}},
			EpochProposerTurns: []types.ProposerTurns{
				{ValidatorAddress: valA, Turns: math.LegacyMustNewDecFromStr("2.5")},
				{ValidatorAddress: valB, Turns: math.LegacyZeroDec()},
			},
			EpochFirstCommit:  []types.EpochCount{{ValidatorAddress: valA, Count: 7}, {ValidatorAddress: valB, Count: 12}},
			EpochGovProposals: []uint64{1, 4},
			GovVotes:          []types.GovVoteRecord{{ProposalId: 1, ValidatorAddress: valA}, {ProposalId: 4, ValidatorAddress: valA}, {ProposalId: 1, ValidatorAddress: valB}},
		}
	}
	g := ok()
	require.NoError(t, g.Validate())

	for _, tc := range []struct {
		name string
		edit func(g *types.GenesisState)
		want string
	}{
		{"proposed: bad address", func(g *types.GenesisState) { g.EpochBlocksProposed[0].ValidatorAddress = "nope" }, "invalid validator_address"},
		{"proposed: empty address", func(g *types.GenesisState) { g.EpochBlocksProposed[0].ValidatorAddress = "" }, "empty validator_address"},
		{"proposed: duplicate under another prefix", func(g *types.GenesisState) { g.EpochBlocksProposed[1].ValidatorAddress = valAOper }, "duplicate validator"},
		{"turns: duplicate", func(g *types.GenesisState) { g.EpochProposerTurns[1].ValidatorAddress = valA }, "duplicate validator"},
		{"turns: negative", func(g *types.GenesisState) { g.EpochProposerTurns[0].Turns = math.LegacyNewDec(-1) }, "not negative"},
		{"turns: unset", func(g *types.GenesisState) { g.EpochProposerTurns[0].Turns = math.LegacyDec{} }, "not negative"},
		{"first commit: duplicate", func(g *types.GenesisState) { g.EpochFirstCommit[1].ValidatorAddress = valAOper }, "duplicate validator"},
		{"first commit: height 0", func(g *types.GenesisState) { g.EpochFirstCommit[0].Count = 0 }, "height must be positive"},
		{"first commit: bad address", func(g *types.GenesisState) { g.EpochFirstCommit[0].ValidatorAddress = "nope" }, "invalid validator_address"},
		{"proposals: duplicate", func(g *types.GenesisState) { g.EpochGovProposals = []uint64{4, 4} }, "duplicate proposal 4"},
		{"votes: duplicate", func(g *types.GenesisState) { g.GovVotes[2].ValidatorAddress = valAOper }, "duplicate vote"},
		{"votes: bad address", func(g *types.GenesisState) { g.GovVotes[0].ValidatorAddress = "nope" }, "invalid validator_address"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := ok()
			tc.edit(&g)
			err := g.Validate()
			require.Error(t, err)
			require.Contains(t, err.Error(), tc.want)
		})
	}
}
