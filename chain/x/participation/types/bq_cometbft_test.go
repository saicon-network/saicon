package types_test

import (
	"fmt"
	"math"
	"math/rand"
	"sort"
	"strings"
	"testing"

	sdkmath "cosmossdk.io/math"
	"github.com/cometbft/cometbft/crypto/ed25519"
	cmttypes "github.com/cometbft/cometbft/types"
	"github.com/stretchr/testify/require"

	"github.com/saicon-network/saicon/chain/x/participation/types"
)

// Block quality under CometBFT's own proposer selection: the validator sets
// below rotate through cmttypes.ValidatorSet.IncrementProposerPriority, the
// function a CometBFT node runs once per height, and each epoch's counts are
// formed as x/participation forms them (RecordProposer counts the header's
// proposer of every block of the epoch; RecordEpochVotes adds each voter's
// power / total from the commit the block carries, the previous height's set).
//
// Acceptance (S11 W2 review, finding F1), over 100-block epochs, 60 epochs:
//   - every validator that proposes every turn it is given, with block-quality
//     input, scores 100 in every epoch, in a stable set and in the epochs
//     around a newcomer joining;
//   - a validator that proposes nothing scores 0;
//   - a validator that misses four of its turns in an epoch scores below 100.
//
// Missing two turns is not detectable in every epoch from counts alone: the
// rotation itself moves an up validator up to about 1.7 turns either side of
// its share in a 100-block window, so a validator two turns short can still be
// within what selection produces. The sweep records how often two and three
// missed turns are caught (the table it logs with -v).
//
// The bound is exact for a stable set and a single join. Changes to the set
// inside the epoch re-centre every priority, which
// TestBlockQualityUnderRandomSetChanges covers: there an always-up validator
// can fall a fraction of a turn beyond the bound (which near the floor of
// expected turns costs many points), and one that left the set and entered it
// again has no input.
//
// A missed turn is modelled as CometBFT has it: the persisted priorities move
// once per height whatever the round (state.updateState), so the validator
// whose round-0 turn it was is charged the turn, and the block goes to a later
// round's proposer. Its count drops by one; the sequence of turns does not
// change.

const (
	sweepEpochLength = 100
	sweepEpochs      = 60
	sweepTotalPower  = 1_000_000
)

// sweepSet is a CometBFT validator set of the given powers, with deterministic
// keys.
func sweepSet(t *testing.T, tag string, powers []int64) *cmttypes.ValidatorSet {
	t.Helper()
	vals := make([]*cmttypes.Validator, len(powers))
	for i, p := range powers {
		pk := ed25519.GenPrivKeyFromSecret([]byte(fmt.Sprintf("bq-sweep-%s-%d", tag, i))).PubKey()
		vals[i] = cmttypes.NewValidator(pk, p)
	}
	return cmttypes.NewValidatorSet(vals)
}

// sweepPowers is a set of n validators in which the first holds share of
// sweepTotalPower and the others split the rest: equally, or geometrically
// (each 0.9 of the one before). It reports false when a validator would have
// no power.
func sweepPowers(n int, share float64, geometric bool) ([]int64, bool) {
	subject := int64(math.Round(share * sweepTotalPower))
	rest := int64(sweepTotalPower) - subject
	out := []int64{subject}
	m := n - 1
	if geometric {
		w, sum := make([]float64, m), 0.0
		for i := range w {
			w[i] = math.Pow(0.9, float64(i))
			sum += w[i]
		}
		used := int64(0)
		for i := 0; i < m; i++ {
			p := int64(float64(rest) * w[i] / sum)
			if i == m-1 {
				p = rest - used
			}
			used += p
			out = append(out, p)
		}
	} else {
		for i := 0; i < m; i++ {
			p := rest / int64(m)
			if int64(i) < rest%int64(m) {
				p++
			}
			out = append(out, p)
		}
	}
	for _, p := range out {
		if p <= 0 {
			return nil, false
		}
	}
	return out, true
}

// epochCounts is one epoch as x/participation sees it, per validator address.
type epochCounts struct {
	proposed map[string]uint64
	expected map[string]sdkmath.LegacyDec
	power    map[string]int64 // at the epoch's last height
}

// chainSim drives a CometBFT validator set height by height. Each height
// increments the priorities once, as CometBFT's state update does, and its
// round-0 proposer proposes it. The set's composition is versioned so that the
// commit shares are formed once per composition, not once per block.
type chainSim struct {
	set     *cmttypes.ValidatorSet
	version int
	// shares[v] is power / total per address for composition v, rounded to 18
	// decimals as RecordEpochVotes rounds it.
	shares     map[int]map[string]sdkmath.LegacyDec
	lastCommit int // the composition that signed the previous height; -1 before the first
}

func newChainSim(set *cmttypes.ValidatorSet) *chainSim {
	s := &chainSim{set: set, shares: map[int]map[string]sdkmath.LegacyDec{}, lastCommit: -1}
	s.snapshot()
	return s
}

// snapshot records the current composition's shares.
func (s *chainSim) snapshot() {
	total := sdkmath.LegacyNewDec(s.set.TotalVotingPower())
	m := map[string]sdkmath.LegacyDec{}
	for _, v := range s.set.Validators {
		m[string(v.Address)] = sdkmath.LegacyNewDec(v.VotingPower).Quo(total)
	}
	s.shares[s.version] = m
}

// update applies a validator update, as CometBFT's state update does before it
// increments the priorities.
func (s *chainSim) update(t *testing.T, v *cmttypes.Validator) {
	t.Helper()
	require.NoError(t, s.set.UpdateWithChangeSet([]*cmttypes.Validator{v}))
	s.version++
	s.snapshot()
}

// step runs one height and returns its proposer and the composition of the
// commit it carries (-1 for none).
func (s *chainSim) step() (proposer string, commit int) {
	s.set.IncrementProposerPriority(1)
	proposer = string(s.set.GetProposer().Address)
	commit = s.lastCommit
	s.lastCommit = s.version
	return proposer, commit
}

// epoch runs n heights and counts them as RecordProposer and RecordEpochVotes
// do: the header's proposer of each block, and each voter's share of the
// commit the block carries added once per block. Repeated addition of one
// 18-decimal value is exact, so a share added k times is the share times k.
func (s *chainSim) epoch(n int) epochCounts {
	c := epochCounts{proposed: map[string]uint64{}, expected: map[string]sdkmath.LegacyDec{}, power: map[string]int64{}}
	blocks := map[int]int64{}
	for b := 0; b < n; b++ {
		proposer, commit := s.step()
		c.proposed[proposer]++
		if commit >= 0 {
			blocks[commit]++
		}
	}
	for v, k := range blocks {
		for addr, share := range s.shares[v] {
			cur, ok := c.expected[addr]
			if !ok {
				cur = sdkmath.LegacyZeroDec()
			}
			c.expected[addr] = cur.Add(share.MulInt64(k))
		}
	}
	for _, v := range s.set.Validators {
		c.power[string(v.Address)] = v.VotingPower
	}
	return c
}

func bqOf(proposed uint64, expected sdkmath.LegacyDec) *sdkmath.LegacyDec {
	return types.BlockQualitySignal(proposed, expected, types.DefaultBlockQualityMinExpected())
}

// sweepRow aggregates one (share, set size) cell over both power splits and
// three starting phases.
type sweepRow struct {
	share                 float64
	size                  int
	honestEpochs          int // validator-epochs with block-quality input
	honestBelow           int // of those, below 100
	subjectEpochs         int // the subject's epochs with input
	offlineNonZero        int
	miss2, miss2Caught    int
	miss3, miss3Caught    int
	miss4, miss4Caught    int
	worstShort, worstOver float64 // the subject's and everyone's extremes, in turns
}

func TestBlockQualityUnderCometBFTSelection(t *testing.T) {
	sizes := []int{2, 3, 4, 5, 7, 10, 15, 20, 25, 33, 50, 75}
	shares := []float64{0.005, 0.01, 0.02, 0.03, 0.035, 0.05, 0.075, 0.10, 0.15, 0.20, 0.25, 1.0 / 3, 0.40, 0.50}
	hundred := sdkmath.LegacyNewDec(100)

	var rows []*sweepRow
	for _, share := range shares {
		for _, n := range sizes {
			row := &sweepRow{share: share, size: n}
			rows = append(rows, row)
			for _, geometric := range []bool{false, true} {
				if geometric && n < 3 {
					continue
				}
				powers, ok := sweepPowers(n, share, geometric)
				if !ok {
					continue
				}
				for _, warm := range []int{0, 37, 1013} {
					tag := fmt.Sprintf("%v-%d-%t-%d", share, n, geometric, warm)
					sim := newChainSim(sweepSet(t, tag, powers))
					subject := string(sim.set.Validators[0].Address)
					for _, v := range sim.set.Validators {
						if v.VotingPower == powers[0] {
							subject = string(v.Address)
							break
						}
					}
					for b := 0; b < warm; b++ {
						sim.step()
					}
					sim.step() // the first height's commit is the empty one before it
					for e := 0; e < sweepEpochs; e++ {
						c := sim.epoch(sweepEpochLength)
						for addr, exp := range c.expected {
							bq := bqOf(c.proposed[addr], exp)
							d, _ := sdkmath.LegacyNewDec(int64(c.proposed[addr])).Sub(exp).Float64()
							if -d > row.worstShort {
								row.worstShort = -d
							}
							if d > row.worstOver {
								row.worstOver = d
							}
							if bq == nil {
								continue
							}
							row.honestEpochs++
							if bq.LT(hundred) {
								row.honestBelow++
								t.Errorf("%s epoch %d: an always-up validator proposed %d of %s expected turns: block quality %s",
									tag, e, c.proposed[addr], exp, bq)
							}
							if addr != subject {
								continue
							}
							row.subjectEpochs++
							if off := bqOf(0, exp); off == nil || !off.IsZero() {
								row.offlineNonZero++
								t.Errorf("%s epoch %d: an offline validator scored %v", tag, e, off)
							}
							honest := c.proposed[addr]
							for _, m := range []struct {
								k             uint64
								total, caught *int
							}{{2, &row.miss2, &row.miss2Caught}, {3, &row.miss3, &row.miss3Caught}, {4, &row.miss4, &row.miss4Caught}} {
								if honest < m.k {
									continue
								}
								*m.total++
								if got := bqOf(honest-m.k, exp); got != nil && got.LT(hundred) {
									*m.caught++
								} else if m.k == 4 {
									t.Errorf("%s epoch %d: four missed turns of %d scored %v against %s expected", tag, e, honest, got, exp)
								}
							}
						}
					}
				}
			}
		}
	}

	// The table for the record (go test -v): per cell, the always-up
	// validator-epochs with input and how many fell below 100; the subject's
	// epochs with input; how often two, three and four missed turns were caught;
	// and the widest deviation of a proposed count from the expected turns.
	sort.SliceStable(rows, func(i, j int) bool {
		if rows[i].share != rows[j].share {
			return rows[i].share < rows[j].share
		}
		return rows[i].size < rows[j].size
	})
	var b strings.Builder
	fmt.Fprintf(&b, "\n%-7s %-4s %-14s %-8s %-10s %-10s %-10s %-s\n", "share", "set", "BQ<100/input", "subject", "miss2", "miss3", "miss4", "short/over (turns)")
	for _, r := range rows {
		if r.honestEpochs == 0 && r.worstShort == 0 && r.worstOver == 0 {
			continue
		}
		fmt.Fprintf(&b, "%-7s %-4d %-14s %-8d %-10s %-10s %-10s %.2f/%.2f\n",
			fmt.Sprintf("%.1f%%", 100*r.share), r.size, fmt.Sprintf("%d/%d", r.honestBelow, r.honestEpochs), r.subjectEpochs,
			fmt.Sprintf("%d/%d", r.miss2Caught, r.miss2), fmt.Sprintf("%d/%d", r.miss3Caught, r.miss3),
			fmt.Sprintf("%d/%d", r.miss4Caught, r.miss4), r.worstShort, r.worstOver)
	}
	t.Log(b.String())
}

// A validator that joins the set starts at CometBFT's newcomer priority
// (-1.125 × the total power), so its first turns come late. Whether it joins at
// the first block of an epoch or later, it and every incumbent with input score
// block quality 100 in the epoch it joins and after.
func TestBlockQualityForANewcomerUnderCometBFTSelection(t *testing.T) {
	hundred := sdkmath.LegacyNewDec(100)
	checked := 0
	for _, n := range []int{2, 3, 5, 10, 20, 33, 50, 75} {
		for _, share := range []float64{0.03, 0.05, 0.10, 0.20, 1.0 / 3, 0.50} {
			for _, geometric := range []bool{false, true} {
				powers, ok := sweepPowers(n, share, geometric)
				if !ok || (geometric && n < 3) {
					continue
				}
				for _, at := range []int{0, 1, 30, 70, 99} {
					tag := fmt.Sprintf("join-%d-%v-%t-%d", n, share, geometric, at)
					sim := newChainSim(sweepSet(t, tag, powers[1:]))
					for b := 0; b < 517; b++ {
						sim.step()
					}
					// The epoch in which it joins: `at` heights without it.
					first := sim.epoch(at)
					newKey := ed25519.GenPrivKeyFromSecret([]byte("bq-sweep-newcomer-" + tag)).PubKey()
					sim.update(t, cmttypes.NewValidator(newKey, powers[0]))
					rest := sim.epoch(sweepEpochLength - at)
					joined := merge(first, rest)
					for e := 0; e < 4; e++ {
						c := joined
						if e > 0 {
							c = sim.epoch(sweepEpochLength)
						}
						for addr, exp := range c.expected {
							bq := bqOf(c.proposed[addr], exp)
							if bq == nil {
								continue
							}
							checked++
							who := "an incumbent"
							if addr == string(newKey.Address()) {
								who = "the newcomer"
							}
							require.True(t, bq.Equal(hundred), "%s epoch %d: %s proposed %d of %s expected turns: block quality %s",
								tag, e, who, c.proposed[addr], exp, bq)
						}
					}
				}
			}
		}
	}
	require.Greater(t, checked, 10000)
}

// Block quality under random changes to the CometBFT set inside the epoch (S11
// re-reviews, W2b-F1 and W2c-F1). Each run takes seeded sets of 4 to 19
// validators, equal or random powers, through 12 epochs; in each epoch up to
// maxCuts heights apply a change set that joins, removes or repowers up to
// three of the first three validators (CometBFT applies one change set per
// height, each validator in it at most once). Every validator proposes every
// turn it is given. The runs cover several key tags (the seeds name the keys)
// and up to 15 change sets per epoch; one pinned seed is the worst block
// quality the second re-review found.
//
// The epoch is read as x/participation reads it: a validator missing from a
// commit of the epoch after its first one re-entered the set and has no
// block-quality input (keeper.ComputeEpoch). The test asserts that
//   - a validator that left the set and joined it again, or joined it more than
//     once, in the epoch has no input, and one that only joined, or stayed in,
//     keeps it;
//   - no always-up validator with input falls short of its expected turns by a
//     whole turn or more beyond the tolerance (2⅛ turns). The tolerance is
//     exact for a stable set and a single join; each change re-centres every
//     priority (UpdateWithChangeSet), and a validator can fall a fraction of a
//     turn beyond it. Measured in turns, not points: near the floor of 3
//     expected turns a fraction of a turn costs many points of block quality.
//
// The per-run table (worst shortfall, lowest block quality, where) is logged
// with -v.
func TestBlockQualityUnderRandomSetChanges(t *testing.T) {
	for _, run := range []struct {
		tag      string
		from, to int64
		maxCuts  int
	}{
		{"multi", 1, 1500, 3}, // the round-2 sweep, seed for seed
		{"w2c-3", 1, 1500, 3},
		{"w2c-3", 2254, 2254, 3}, // block quality 82.2 at 3.34 expected turns
		{"w2c-5", 1, 1500, 5},
		{"w2c-10", 1, 1500, 10},
		{"w2c-15", 1, 1500, 15},
	} {
		t.Run(fmt.Sprintf("%s/seeds-%d-%d/cuts-%d", run.tag, run.from, run.to, run.maxCuts), func(t *testing.T) {
			t.Parallel()
			sweepRandomSetChanges(t, run.tag, run.from, run.to, run.maxCuts)
		})
	}
}

// changeClass aggregates one class of validator-epochs in a change-set sweep.
type changeClass struct {
	epochs, noInput, input, below100 int
	worstShort                       float64
	worstAt                          string
	minBQ                            sdkmath.LegacyDec
	minBQAt                          string
}

func sweepRandomSetChanges(t *testing.T, tag string, from, to int64, maxCuts int) {
	t.Helper()
	const movers = 3
	tolerance := types.BlockQualityTolerance().MustFloat64()
	hundred := sdkmath.LegacyNewDec(100)
	classes := map[string]*changeClass{}
	for seed := from; seed <= to; seed++ {
		r := rand.New(rand.NewSource(seed))
		n := 4 + r.Intn(16)
		keyTag := fmt.Sprintf("%s-%d", tag, seed)
		keys := make([]*cmttypes.Validator, n)
		powers := make([]int64, n)
		equal := r.Intn(2) == 0
		for i := range keys {
			powers[i] = 100_000
			if !equal {
				powers[i] = int64(10_000 + r.Intn(500_000))
			}
			if i < movers && r.Intn(2) == 0 {
				powers[i] = int64(500_000 + r.Intn(20_000_000))
			}
			keys[i] = cmttypes.NewValidator(ed25519.GenPrivKeyFromSecret([]byte(fmt.Sprintf("bq-sweep-%s-%d", keyTag, i))).PubKey(), powers[i])
		}
		sim := newChainSim(sweepSet(t, keyTag, powers))
		sim.epoch(50 + r.Intn(300))
		for e := 0; e < 12; e++ {
			cuts := map[int]bool{}
			for k := r.Intn(maxCuts + 1); k > 0; k-- {
				cuts[1+r.Intn(sweepEpochLength-2)] = true
			}
			joins, leaves, repower := map[int]int{}, map[int]int{}, map[int]int{}
			first, present := map[string]int{}, map[string]int{}
			var c epochCounts
			for b := 0; b < sweepEpochLength; b++ {
				if cuts[b] {
					var ups []*cmttypes.Validator
					var kinds []func()
					in := map[int]bool{}
					for j := 1 + r.Intn(3); j > 0; j-- {
						i := r.Intn(movers)
						if in[i] {
							continue
						}
						in[i] = true
						v := keys[i].Copy()
						_, cur := sim.set.GetByAddress(v.Address)
						switch {
						case cur == nil:
							v.VotingPower = powers[i]
							kinds = append(kinds, func() { joins[i]++ })
						case r.Intn(2) == 0:
							v.VotingPower = 0
							kinds = append(kinds, func() { leaves[i]++ })
						default:
							powers[i] = int64(10_000 + r.Intn(20_000_000))
							v.VotingPower = powers[i]
							kinds = append(kinds, func() { repower[i]++ })
						}
						ups = append(ups, v)
					}
					if sim.set.Copy().UpdateWithChangeSet(ups) == nil {
						require.NoError(t, sim.set.UpdateWithChangeSet(ups))
						for _, k := range kinds {
							k()
						}
						sim.version++
						sim.snapshot()
					}
				}
				one := sim.epoch(1)
				for addr := range one.expected {
					if _, ok := first[addr]; !ok {
						first[addr] = b
					}
					present[addr]++
				}
				if b == 0 {
					c = one
				} else {
					c = merge(c, one)
				}
			}
			for i := 0; i < n; i++ {
				addr := string(keys[i].Address)
				exp, ok := c.expected[addr]
				if !ok {
					continue
				}
				name := "in the set all epoch, own power unchanged"
				switch {
				case joins[i] > 1:
					name = "joined twice or more"
				case joins[i] == 1 && leaves[i] > 0:
					name = "left and joined again"
				case joins[i] == 1:
					name = "joined once"
				case leaves[i] > 0:
					name = "left, not back by the close"
				case repower[i] > 0:
					name = "own power changed, never left"
				}
				cl := classes[name]
				if cl == nil {
					cl = &changeClass{minBQ: hundred}
					classes[name] = cl
				}
				cl.epochs++
				reentered := present[addr] < sweepEpochLength-first[addr]
				where := fmt.Sprintf("seed %d epoch %d n=%d val %d, %d change sets", seed, e, n, i, len(cuts))
				if joins[i] > 1 || leaves[i] > 0 {
					require.True(t, reentered, "%s (%s): in every commit after its first", where, name)
				} else {
					require.False(t, reentered, "%s (%s): missing from a commit after its first", where, name)
				}
				if reentered {
					cl.noInput++
					continue
				}
				bq := bqOf(c.proposed[addr], exp)
				if bq == nil {
					continue
				}
				cl.input++
				at := fmt.Sprintf("%s: proposed %d of %s, block quality %s", where, c.proposed[addr], exp, bq)
				short := exp.MustFloat64() - float64(c.proposed[addr])
				if short > cl.worstShort {
					cl.worstShort, cl.worstAt = short, at
				}
				if bq.LT(hundred) {
					cl.below100++
				}
				if bq.LT(cl.minBQ) {
					cl.minBQ, cl.minBQAt = *bq, at
				}
				require.Less(t, short-tolerance, 1.0, "%s (%s): a whole turn or more beyond the tolerance", at, name)
			}
		}
	}
	names := make([]string, 0, len(classes))
	for name := range classes {
		names = append(names, name)
	}
	sort.Strings(names)
	var b strings.Builder
	fmt.Fprintf(&b, "\n%-42s %7s %8s %6s %7s %7s %s\n", "class", "epochs", "no input", "input", "BQ<100", "short", "min BQ")
	for _, name := range names {
		cl := classes[name]
		fmt.Fprintf(&b, "%-42s %7d %8d %6d %7d %7.3f %s\n", name, cl.epochs, cl.noInput, cl.input, cl.below100, cl.worstShort, cl.minBQ.String()[:6])
		if cl.worstAt != "" {
			fmt.Fprintf(&b, "    worst shortfall at %s\n", cl.worstAt)
		}
		if cl.minBQAt != "" && cl.minBQAt != cl.worstAt {
			fmt.Fprintf(&b, "    lowest block quality at %s\n", cl.minBQAt)
		}
	}
	t.Log(b.String())
}

// merge adds two runs of blocks of one epoch.
func merge(a, b epochCounts) epochCounts {
	out := epochCounts{proposed: map[string]uint64{}, expected: map[string]sdkmath.LegacyDec{}, power: b.power}
	for _, c := range []epochCounts{a, b} {
		for k, v := range c.proposed {
			out.proposed[k] += v
		}
		for k, v := range c.expected {
			cur, ok := out.expected[k]
			if !ok {
				cur = sdkmath.LegacyZeroDec()
			}
			out.expected[k] = cur.Add(v)
		}
	}
	return out
}

// The reviewer's probe set (S11 W2 review): sixteen validators with powers
// from 1.5% to 10%. The 3.5% validator, 3.5 expected turns an epoch, scored
// block quality 85.7 in half its epochs under the first formula. Now every
// validator with input scores 100 in each of 60 epochs, and the 1.5% one has
// no input.
func TestBlockQualityOnTheReviewProbeSet(t *testing.T) {
	powers := []int64{100, 100, 100, 100, 100, 50, 50, 50, 50, 50, 50, 50, 50, 50, 35, 15}
	sim := newChainSim(sweepSet(t, "probe", powers))
	sim.step()
	hundred := sdkmath.LegacyNewDec(100)
	byPower := map[int64]int{}
	for e := 0; e < sweepEpochs; e++ {
		c := sim.epoch(sweepEpochLength)
		for addr, exp := range c.expected {
			bq := bqOf(c.proposed[addr], exp)
			if c.power[addr] == 15 {
				require.Nil(t, bq, "1.5 expected turns: no input")
				continue
			}
			require.NotNil(t, bq)
			require.True(t, bq.Equal(hundred), "epoch %d power %d: %d of %s: %s", e, c.power[addr], c.proposed[addr], exp, bq)
			byPower[c.power[addr]]++
		}
	}
	require.Equal(t, map[int64]int{100: 5 * sweepEpochs, 50: 9 * sweepEpochs, 35: sweepEpochs}, byPower)
}
