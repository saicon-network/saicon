package types

import (
	"fmt"

	"cosmossdk.io/math"
)

// NewParams creates a new Params instance with the default WARP and PS v2
// parameters.
func NewParams(epochLengthBlocks uint64, epDecay math.LegacyDec) Params {
	return Params{
		EpochLengthBlocks:       epochLengthBlocks,
		EpDecay:                 epDecay,
		WarpFall:                DefaultWarpFall(),
		WarpRise:                DefaultWarpRise(),
		WarpInitial:             DefaultWarpInitial(),
		WarpThreshold:           DefaultWarpThreshold(),
		OutageUptimeFloor:       DefaultOutageUptimeFloor(),
		OutageShareThreshold:    DefaultOutageShareThreshold(),
		BlockQualityMinExpected: DefaultBlockQualityMinExpected(),
	}
}

// DefaultParams returns a default set of parameters.
func DefaultParams() Params {
	return NewParams(100, math.LegacyZeroDec())
}

// Validate validates the set of params.
//
// EpochLengthBlocks=0 is tolerated at the param layer and treated as "epoch
// tick disabled" by EndBlock (see module.go); it is not rejected here so the
// storage scaffold + update-params tests can use a zero value.
func (p Params) Validate() error {
	if p.EpDecay.IsNil() {
		return fmt.Errorf("ep_decay must not be nil")
	}
	if p.EpDecay.IsNegative() || p.EpDecay.GTE(math.LegacyOneDec()) {
		return fmt.Errorf("ep_decay must be in [0,1), got %s", p.EpDecay)
	}
	if err := p.ValidateWarp(); err != nil {
		return err
	}
	return p.ValidatePSv2()
}

// The PS v2 parameters (S11). Each is governed through MsgUpdateParams and held
// inside hard bounds, so that governance can tune the rule but cannot switch it
// off (ADR-0009 §4, ADR-0013): a floor of 0 or a threshold of 1 would never
// freeze, a floor of 1 with a low threshold would freeze nearly every epoch, and
// a block-quality floor far above an epoch's turns would drop the signal for
// everyone.

// DefaultOutageUptimeFloor is the default outage_uptime_floor: 0.50.
func DefaultOutageUptimeFloor() math.LegacyDec { return math.LegacyNewDecWithPrec(50, 2) }

// DefaultOutageShareThreshold is the default outage_share_threshold: one third,
// as the 18-decimal quotient 1/3. The share of the power down is an 18-decimal
// quotient of sums of per-block shares that are themselves rounded, so for power
// that is exactly a third, rounding at the 18th decimal decides: an equal split
// ties and is no outage, some other splits round above it (IsOutage).
func DefaultOutageShareThreshold() math.LegacyDec {
	return math.LegacyOneDec().Quo(math.LegacyNewDec(3))
}

// DefaultBlockQualityMinExpected is the default block_quality_min_expected: 3
// proposer turns, also its lower bound: block quality tolerates a shortfall of
// BlockQualityTolerance (2⅛ turns), so a validator needs more expected turns
// than that before proposing nothing can be told from selection.
func DefaultBlockQualityMinExpected() math.LegacyDec { return math.LegacyNewDec(3) }

// The hard bounds of the PS v2 parameters.
var (
	MinOutageUptimeFloor       = math.LegacyNewDecWithPrec(10, 2)
	MaxOutageUptimeFloor       = math.LegacyNewDecWithPrec(90, 2)
	MinOutageShareThreshold    = math.LegacyNewDecWithPrec(20, 2)
	MaxOutageShareThreshold    = math.LegacyNewDecWithPrec(50, 2)
	MinBlockQualityMinExpected = math.LegacyNewDec(3)
	MaxBlockQualityMinExpected = math.LegacyNewDec(10)
)

// ValidatePSv2 checks the three PS v2 parameters: set, and inside their hard
// bounds. A store written before v0.12.0 reads them back as nil, which fails
// here; Migrate2to3 writes the defaults.
func (p Params) ValidatePSv2() error {
	for _, f := range []struct {
		name   string
		v      math.LegacyDec
		lo, hi math.LegacyDec
	}{
		{"outage_uptime_floor", p.OutageUptimeFloor, MinOutageUptimeFloor, MaxOutageUptimeFloor},
		{"outage_share_threshold", p.OutageShareThreshold, MinOutageShareThreshold, MaxOutageShareThreshold},
		{"block_quality_min_expected", p.BlockQualityMinExpected, MinBlockQualityMinExpected, MaxBlockQualityMinExpected},
	} {
		if f.v.IsNil() {
			return fmt.Errorf("%s must not be nil", f.name)
		}
		if f.v.LT(f.lo) || f.v.GT(f.hi) {
			return fmt.Errorf("%s must be within [%s, %s], got %s", f.name, f.lo, f.hi, f.v)
		}
	}
	return nil
}
