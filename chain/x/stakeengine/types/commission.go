package types

import (
	"errors"
	"fmt"

	errorsmod "cosmossdk.io/errors"
	"cosmossdk.io/math"
	stakingtypes "github.com/cosmos/cosmos-sdk/x/staking/types"
)

// Commission bounds (S11, v0.12.0). A delegator chooses a validator's commission
// inside a known range: the floor is x/staking's own min_commission_rate and the
// ceiling is this module's max_commission_rate, both set by governance (tier 2
// under ADR-0013). The limits below are where governance may put them; they are
// tier 3, code constants that only a binary upgrade moves.

// CommissionCeilingMin is the lowest ceiling governance may set: 5%.
func CommissionCeilingMin() math.LegacyDec { return math.LegacyNewDecWithPrec(5, 2) }

// CommissionCeilingMax is the highest ceiling governance may set: 25%. A higher
// ceiling stops being a promise to delegators.
func CommissionCeilingMax() math.LegacyDec { return math.LegacyNewDecWithPrec(25, 2) }

// CommissionFloorLimit is the highest floor governance may set: 15%, the top of
// the Register's commission range. The floor is never above the ceiling either.
func CommissionFloorLimit() math.LegacyDec { return math.LegacyNewDecWithPrec(15, 2) }

// DefaultMaxCommissionRate is the ceiling a chain starts with: 20%, the max rate
// every validator of this network has declared so far.
func DefaultMaxCommissionRate() math.LegacyDec { return math.LegacyNewDecWithPrec(20, 2) }

// PolicyMinCommissionRate is the floor the v0.12.0 upgrade sets on x/staking and
// the genesis scripts write: 5%, the bottom of the Register's range.
func PolicyMinCommissionRate() math.LegacyDec { return math.LegacyNewDecWithPrec(5, 2) }

// Reasons a commission is clamped, carried by the commission_clamped event.
const (
	ClampReasonUpgrade    = "upgrade"
	ClampReasonGenesis    = "genesis"
	ClampReasonGovernance = "governance"
)

// ValidateCommissionCeiling is the tier-2 bound of max_commission_rate: it
// refuses a ceiling outside [CommissionCeilingMin, CommissionCeilingMax], or unset.
func ValidateCommissionCeiling(c math.LegacyDec) error {
	if c.IsNil() {
		return errors.New("max_commission_rate is not set")
	}
	if c.LT(CommissionCeilingMin()) || c.GT(CommissionCeilingMax()) {
		return fmt.Errorf("max_commission_rate must be within [%s, %s], got %s",
			CommissionCeilingMin(), CommissionCeilingMax(), c)
	}
	return nil
}

// CheckCommissionFloor refuses a floor governance may not set: negative, above
// CommissionFloorLimit, or above the ceiling in force.
func CheckCommissionFloor(floor, ceiling math.LegacyDec) error {
	if floor.IsNil() || floor.IsNegative() || floor.GT(CommissionFloorLimit()) {
		return errorsmod.Wrapf(ErrCommissionFloorOutOfBounds,
			"min_commission_rate must be within [0, %s], got %s", CommissionFloorLimit(), floor)
	}
	if floor.GT(ceiling) {
		return errorsmod.Wrapf(ErrCommissionFloorAboveCeiling,
			"min_commission_rate %s is above the commission ceiling %s (x/stakeengine max_commission_rate)", floor, ceiling)
	}
	return nil
}

// CheckCommissionRate refuses a commission rate above the ceiling. A nil rate is
// x/staking's to reject, with its own error.
func CheckCommissionRate(rate, ceiling math.LegacyDec) error {
	if rate.IsNil() || !rate.GT(ceiling) {
		return nil
	}
	return errorsmod.Wrapf(ErrCommissionAboveCeiling,
		"commission rate %s is above the commission ceiling %s; see saicond q stakeengine commission-bounds", rate, ceiling)
}

// CheckCommissionMaxRate refuses a declared max rate above the ceiling: a max
// rate is a promise to delegators, and one the chain would never let the
// validator reach is not a promise. A nil max rate is x/staking's to reject.
func CheckCommissionMaxRate(maxRate, ceiling math.LegacyDec) error {
	if maxRate.IsNil() || !maxRate.GT(ceiling) {
		return nil
	}
	return errorsmod.Wrapf(ErrMaxCommissionAboveCeiling,
		"commission max rate %s is above the commission ceiling %s; declare a max rate at or below it", maxRate, ceiling)
}

// ClampCommission brings a validator's commission inside [floor, ceiling]: the
// rate into the range; the max rate down to the ceiling, and up to the rate if
// it ended below it (a max rate under a raised floor); the max change rate down
// to the max rate, as x/staking requires. The update time is kept: a clamp is
// not the operator's change and does not start its 24-hour wait. It reports
// whether anything changed. floor <= ceiling is the caller's to hold.
func ClampCommission(c stakingtypes.Commission, floor, ceiling math.LegacyDec) (stakingtypes.Commission, bool) {
	out := c
	if out.Rate.LT(floor) {
		out.Rate = floor
	}
	if out.Rate.GT(ceiling) {
		out.Rate = ceiling
	}
	if out.MaxRate.GT(ceiling) {
		out.MaxRate = ceiling
	}
	if out.MaxRate.LT(out.Rate) {
		out.MaxRate = out.Rate
	}
	if out.MaxChangeRate.GT(out.MaxRate) {
		out.MaxChangeRate = out.MaxRate
	}
	changed := !out.Rate.Equal(c.Rate) || !out.MaxRate.Equal(c.MaxRate) || !out.MaxChangeRate.Equal(c.MaxChangeRate)
	return out, changed
}
