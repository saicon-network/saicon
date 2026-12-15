package types

import (
	"fmt"

	"cosmossdk.io/math"
)

// Defaults and bounds (S11 design R6, ADR-0013 tier 2).
const (
	DefaultRankingSeats uint32 = 53
	DefaultLotterySeats uint32 = 22
	DefaultMinSeats     uint32 = 4
	// UpgradeMinSeats is min_seats as the v0.12.0 upgrade writes it: the
	// DevNet's bonded set is one validator.
	UpgradeMinSeats uint32 = 1
)

var (
	// MinMaxPowerChange and MaxMaxPowerChange bound max_power_change. The
	// upper bound stays below 1/3, so a rotation keeps more than two thirds of
	// the power with validators that were already signing.
	MinMaxPowerChange = math.LegacyNewDecWithPrec(5, 2)
	MaxMaxPowerChange = math.LegacyNewDecWithPrec(33, 2)
)

// DefaultMaxPowerChange is the default max_power_change, 0.25.
func DefaultMaxPowerChange() math.LegacyDec { return math.LegacyNewDecWithPrec(25, 2) }

// DefaultParams returns the design defaults: 53 ranked and 22 drawn seats,
// a floor of 4 seats and a 25% change cap, switched on.
func DefaultParams() Params {
	return Params{
		Enabled:        true,
		RankingSeats:   DefaultRankingSeats,
		LotterySeats:   DefaultLotterySeats,
		MinSeats:       DefaultMinSeats,
		MaxPowerChange: DefaultMaxPowerChange(),
	}
}

// Seats is ranking_seats + lottery_seats.
func (p Params) Seats() uint32 { return p.RankingSeats + p.LotterySeats }

// Validate enforces the tier-2 bounds.
func (p Params) Validate() error {
	if p.RankingSeats < 1 || p.RankingSeats > MaxSeats {
		return fmt.Errorf("%w: ranking_seats must be within [1, %d], got %d", ErrInvalidParams, MaxSeats, p.RankingSeats)
	}
	if p.LotterySeats > MaxSeats-1 {
		return fmt.Errorf("%w: lottery_seats must be within [0, %d], got %d", ErrInvalidParams, MaxSeats-1, p.LotterySeats)
	}
	if p.RankingSeats+p.LotterySeats > MaxSeats {
		return fmt.Errorf("%w: ranking_seats + lottery_seats must be at most %d, got %d",
			ErrInvalidParams, MaxSeats, p.RankingSeats+p.LotterySeats)
	}
	if p.MinSeats < 1 || p.MinSeats > p.Seats() {
		return fmt.Errorf("%w: min_seats must be within [1, %d], got %d", ErrInvalidParams, p.Seats(), p.MinSeats)
	}
	if p.MaxPowerChange.IsNil() {
		return fmt.Errorf("%w: max_power_change must not be nil", ErrInvalidParams)
	}
	if p.MaxPowerChange.LT(MinMaxPowerChange) || p.MaxPowerChange.GT(MaxMaxPowerChange) {
		return fmt.Errorf("%w: max_power_change must be within [%s, %s], got %s",
			ErrInvalidParams, MinMaxPowerChange, MaxMaxPowerChange, p.MaxPowerChange)
	}
	return nil
}
