package types

import (
	"fmt"
	"time"
)

// ExitStakeReturnPeriod is how long after T0 an exiting validator's own stake
// comes back (project decision 2026-12-03, ADR-0017, v0.12.0): in one piece, 50
// days after T0, the block after the epoch boundary at which the exit takes
// effect, rather than at
// the end of x/staking's 21-day unbonding. It is a tier-3 constant, like the
// boundary's safety rules, not a governance parameter. Delegators' unbonding is
// untouched.
const ExitStakeReturnPeriod = 50 * 24 * time.Hour

// IsPending reports whether the exit was requested and has not taken effect.
func (e *ValidatorExit) IsPending() bool { return e != nil && e.EffectiveHeight == 0 }

// IsEffective reports whether the exit has taken effect (T0 is recorded).
func (e *ValidatorExit) IsEffective() bool { return e != nil && e.EffectiveHeight > 0 }

// StakeHeld reports whether the exit has taken effect and the operator's own
// stake undelegated at T0 has not been returned yet. The guards that keep an
// exited validator out (no MsgUnjail, no cancelling the unbonding, no
// re-creation at the address) hold for exactly this long.
func (e *ValidatorExit) StakeHeld() bool { return e.IsEffective() && !e.StakeReturned }

// validate checks an exit record's structure for genesis: a request always
// precedes its effect, a pending exit carries no effect fields, and an effective
// one carries a return time no earlier than T0 and, while its stake is held, the
// unbonding entry that holds it. A nil exit is valid (the validator never asked
// to exit).
func (e *ValidatorExit) validate() error {
	if e == nil {
		return nil
	}
	if e.RequestedHeight <= 0 {
		return fmt.Errorf("requested_height %d must be positive", e.RequestedHeight)
	}
	if !e.UnbondedAmount.IsNil() && e.UnbondedAmount.IsNegative() {
		return fmt.Errorf("unbonded_amount %s must not be negative", e.UnbondedAmount)
	}
	if e.EffectiveHeight == 0 {
		if !e.EffectiveTime.IsZero() || !e.UnbondingCompleteTime.IsZero() ||
			(!e.UnbondedAmount.IsNil() && !e.UnbondedAmount.IsZero()) ||
			e.UnbondingId != 0 || !e.StakeReturnTime.IsZero() || e.StakeReturned || !e.StakeReturnedTime.IsZero() {
			return fmt.Errorf("a pending exit (effective_height 0) must not carry effective fields")
		}
		return nil
	}
	if e.EffectiveHeight <= e.RequestedHeight {
		return fmt.Errorf("effective_height %d must be after requested_height %d", e.EffectiveHeight, e.RequestedHeight)
	}
	if e.StakeReturnTime.Before(e.EffectiveTime) {
		return fmt.Errorf("stake_return_time %s must not be before T0 %s",
			e.StakeReturnTime.UTC().Format(time.RFC3339), e.EffectiveTime.UTC().Format(time.RFC3339))
	}
	if !e.StakeReturned {
		if e.UnbondingId == 0 {
			return fmt.Errorf("an exit whose stake is held must name the unbonding entry holding it (unbonding_id 0)")
		}
		if !e.StakeReturnedTime.IsZero() {
			return fmt.Errorf("stake_returned_time is set while the stake is still held")
		}
		return nil
	}
	// Returned. Nothing was held when unbonding_id is 0 (no own stake left at
	// T0), and then it is recorded as returned at T0; a held stake is never
	// returned before its return time.
	if e.UnbondingId != 0 && e.StakeReturnedTime.Before(e.StakeReturnTime) {
		return fmt.Errorf("stake_returned_time %s is before stake_return_time %s",
			e.StakeReturnedTime.UTC().Format(time.RFC3339), e.StakeReturnTime.UTC().Format(time.RFC3339))
	}
	return nil
}
