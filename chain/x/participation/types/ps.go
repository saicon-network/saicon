package types

import (
	"cosmossdk.io/math"
)

// Participation Score v2 (ADR-0009 §1, "Implementation (S11)"):
//
//	PS = 0.50·Uptime + 0.35·BlockQuality + 0.15·Governance     each signal 0-100
//
// over the signals that have input in the epoch. A signal with no input is
// dropped and the remaining weights are renormalised to sum to 1: uptime and
// block quality alone weigh 0.50/0.85 and 0.35/0.85. A dropped signal is never
// replaced by a constant (open question 2: a weight with no input is worse than
// no weight).

// PSVersion is the ps_version a PS v2 snapshot carries. A snapshot written
// before v0.12.0 carries 0.
const PSVersion uint32 = 2

// WeightUptime is the Register v1.0 weight of the uptime signal: 0.50.
func WeightUptime() math.LegacyDec { return math.LegacyNewDecWithPrec(50, 2) }

// WeightBlockQuality is the Register v1.0 weight of the block-quality signal: 0.35.
func WeightBlockQuality() math.LegacyDec { return math.LegacyNewDecWithPrec(35, 2) }

// WeightGovernance is the Register v1.0 weight of the governance signal: 0.15.
func WeightGovernance() math.LegacyDec { return math.LegacyNewDecWithPrec(15, 2) }

// Signals are one validator's three PS inputs for an epoch, each on 0-100. A nil
// signal had no input.
type Signals struct {
	Uptime       *math.LegacyDec
	BlockQuality *math.LegacyDec
	Governance   *math.LegacyDec
}

// Weighted is a Participation Score with the weights that produced it, each
// renormalised over the signals with input (0 for a dropped signal).
type Weighted struct {
	PS                 math.LegacyDec
	WeightUptime       math.LegacyDec
	WeightBlockQuality math.LegacyDec
	WeightGovernance   math.LegacyDec
}

// ZeroWeights is the weights of a snapshot that has no PS: all 0.
func ZeroWeights() Weighted {
	return Weighted{
		PS:                 math.LegacyZeroDec(),
		WeightUptime:       math.LegacyZeroDec(),
		WeightBlockQuality: math.LegacyZeroDec(),
		WeightGovernance:   math.LegacyZeroDec(),
	}
}

// WeighSignals is the PS of s on 0-100 and the renormalised weights it used.
// It reports false when no signal has input: there is then no PS at all.
//
// The PS is Σ wᵢ·sᵢ / Σ wᵢ over the signals with input, one division, clamped
// to [0, 100]. The reported weights are wᵢ / Σ wᵢ, each rounded to 18 decimals,
// so Σ (reported weight × signal) can differ from the PS in the last digits.
func WeighSignals(s Signals) (Weighted, bool) {
	out := ZeroWeights()
	sum, wsum := math.LegacyZeroDec(), math.LegacyZeroDec()
	for _, x := range []struct {
		v *math.LegacyDec
		w math.LegacyDec
	}{
		{s.Uptime, WeightUptime()},
		{s.BlockQuality, WeightBlockQuality()},
		{s.Governance, WeightGovernance()},
	} {
		if x.v == nil {
			continue
		}
		sum = sum.Add(x.w.Mul(ClampWarp(*x.v)))
		wsum = wsum.Add(x.w)
	}
	if !wsum.IsPositive() {
		return out, false
	}
	out.PS = ClampWarp(sum.Quo(wsum))
	if s.Uptime != nil {
		out.WeightUptime = WeightUptime().Quo(wsum)
	}
	if s.BlockQuality != nil {
		out.WeightBlockQuality = WeightBlockQuality().Quo(wsum)
	}
	if s.Governance != nil {
		out.WeightGovernance = WeightGovernance().Quo(wsum)
	}
	return out, true
}

// UptimeSignal is the uptime signal on 0-100 from the epoch's uptime fraction on
// 0-1: fraction × 100, so a reader can check one against the other exactly.
func UptimeSignal(fraction math.LegacyDec) math.LegacyDec {
	return ClampWarp(fraction.Mul(WarpScale()))
}

// BlockQualityTolerance is the shortfall of proposed blocks against expected
// turns that CometBFT's proposer selection produces on its own, for a validator
// that never misses a turn: 2⅛ turns (ruling 1, as revised in the S11 review).
//
// Over any run of blocks in which the set does not change, a validator proposes
// its expected share plus the drop of its proposer priority across the run, in
// units of the total voting power. CometBFT keeps every priority inside a
// window of twice the total power (PriorityWindowSizeFactor 2, roughly
// (-P, P)) and starts a validator that joins the set at -1.125 P, so for a
// stable set, or a validator's single join, the drop is less than 2.125 turns.
// Measured over 100-block epochs with CometBFT's own IncrementProposerPriority
// (TestBlockQualityUnderCometBFTSelection), an always-up validator fell short
// by up to 1.67 turns in a stable set and 2.0 in the epoch it joined.
//
// The bound is not exact once the set changes inside the epoch: every change
// to the set or to a validator's power rescales and re-centres all priorities
// (UpdateWithChangeSet). With other validators' set or power changes in the
// epoch, an always-up validator was seen to fall up to 0.83 turns beyond the
// bound (2.954 turns short, a validator that joined once, in an epoch with five
// change sets). That is observed in random change-set sweeps, not proven, and
// TestBlockQualityUnderRandomSetChanges holds it under a whole turn. In turns
// the excess is small, but the signal divides by expected - 2.125, so near the
// floor of expected turns it costs many points: the lowest block quality seen
// is 82.2, proposing 1 of 3.34 expected turns (0.22 turns beyond the bound). A
// validator that leaves the set and enters it again, or enters it twice,
// restarts at -1.125 P each time and can fall a whole turn or more beyond; it
// has no block-quality input for that epoch (keeper.ComputeEpoch).
func BlockQualityTolerance() math.LegacyDec { return math.LegacyNewDecWithPrec(2125, 3) }

// BlockQualitySignal is proposer-turn success on 0-100 (ruling 1):
//
//	min(100, 100 × proposed / (expected − tolerance))
//
// where expected is the validator's summed share of the voting power over the
// epoch's blocks and tolerance is BlockQualityTolerance. A validator that falls
// short of its share by no more than selection can explain scores 100; one
// that proposes nothing scores 0. Below minExpected turns there is no input
// (nil): too few turns to tell a missed one from selection. minExpected is
// bounded above the tolerance (MinBlockQualityMinExpected), so the divisor is
// positive whenever there is input; were it not, there is no input.
func BlockQualitySignal(proposed uint64, expected, minExpected math.LegacyDec) *math.LegacyDec {
	if expected.IsNil() || minExpected.IsNil() || !minExpected.IsPositive() || expected.LT(minExpected) {
		return nil
	}
	due := expected.Sub(BlockQualityTolerance())
	if !due.IsPositive() {
		return nil
	}
	v := math.LegacyNewDecFromInt(math.NewIntFromUint64(proposed)).Mul(WarpScale()).Quo(due)
	v = ClampWarp(v)
	return &v
}

// GovernanceSignal is the share, on 0-100, of the proposals whose voting period
// overlapped the epoch that the validator's operator account had voted on
// (ruling 2). No such proposal is no input (nil).
func GovernanceSignal(voted, proposals uint64) *math.LegacyDec {
	if proposals == 0 {
		return nil
	}
	if voted > proposals {
		voted = proposals
	}
	v := math.LegacyNewDecFromInt(math.NewIntFromUint64(voted)).Mul(WarpScale()).
		Quo(math.LegacyNewDecFromInt(math.NewIntFromUint64(proposals)))
	return &v
}

// IsOutage is the outage rule (ruling 4, as revised in the S11 review): the
// consensus power of the counted validators below the uptime floor is more
// than threshold of the power of all counted validators. Power is each
// validator's summed share of the commit voting power over the epoch's blocks
// (its expected proposer turns), so it is the power the chain actually ran
// with, block by block. With no power counted there is no outage.
//
// Each block's share is rounded to 18 decimals before it is summed, and the
// share below is an 18-decimal quotient of those sums, so when the power below
// is exactly a third, rounding at the 18th decimal decides whether it exceeds
// the default threshold 1/3: an equal split ties and is no outage, while some
// splits round just above a third and are one (TestOutageAtExactlyAThird). An
// exact comparison would need integer power sums kept per validator for every
// block; the difference is in the 18th decimal and deterministic.
func IsOutage(belowPower, countedPower, threshold math.LegacyDec) bool {
	if threshold.IsNil() || countedPower.IsNil() || !countedPower.IsPositive() {
		return false
	}
	return OutageShare(belowPower, countedPower).GT(threshold)
}

// OutageShare is belowPower / countedPower as an 18-decimal quotient; 0 when
// no power is counted.
func OutageShare(belowPower, countedPower math.LegacyDec) math.LegacyDec {
	if belowPower.IsNil() || countedPower.IsNil() || !countedPower.IsPositive() {
		return math.LegacyZeroDec()
	}
	return belowPower.Quo(countedPower)
}

// MinUptimeObservations is the fewest uptime observations (commits of the epoch
// a validator was in, signed or missed) that count as evidence of its uptime:
// a tenth of the most any scored validator had in the epoch, and at least one
// (S11 review). A validator with fewer has missing telemetry, not an uptime of
// its own: usually it was in no commit, and one that entered the set in the
// epoch's last blocks has a vote or two, too few to tell being down from
// arriving late. Taken relative to the best-observed validator, the bar needs
// no epoch length and follows the blocks the chain actually committed.
func MinUptimeObservations(most uint64) uint64 {
	if m := most / 10; m > 1 {
		return m
	}
	return 1
}

// ComputedScore is the snapshot's computed_score, on 0-1, for a PS on 0-100.
// The PS is what WARP reads; computed_score keeps the 0-1 scale x/stakeengine's
// queue and x/delegationrouter's candidates read.
func ComputedScore(ps math.LegacyDec) math.LegacyDec {
	return ps.Quo(WarpScale())
}
