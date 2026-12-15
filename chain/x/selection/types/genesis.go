package types

import (
	"fmt"

	sdk "github.com/cosmos/cosmos-sdk/types"
)

// DefaultGenesis returns the default genesis state.
func DefaultGenesis() *GenesisState {
	return &GenesisState{Params: DefaultParams()}
}

// Validate checks the genesis state.
func (gs GenesisState) Validate() error {
	if err := gs.Params.Validate(); err != nil {
		return err
	}
	if gs.Snapshot != nil {
		if err := gs.Snapshot.Validate(); err != nil {
			return fmt.Errorf("snapshot: %w", err)
		}
	}
	if uint64(len(gs.Rotations)) > MaxRotationHistory {
		return fmt.Errorf("at most %d rotations, got %d", MaxRotationHistory, len(gs.Rotations))
	}
	seenRound := map[uint64]bool{}
	for _, r := range gs.Rotations {
		if r.Round == 0 || seenRound[r.Round] {
			return fmt.Errorf("rotation round %d is zero or repeated", r.Round)
		}
		seenRound[r.Round] = true
		if r.Outcome == RotationOutcome_ROTATION_OUTCOME_UNSPECIFIED {
			return fmt.Errorf("rotation %d has no outcome", r.Round)
		}
	}
	type key struct {
		cons string
		h    int64
	}
	seen := map[key]bool{}
	for _, s := range gs.StockHistory {
		if _, err := sdk.ConsAddressFromBech32(s.ConsensusAddress); err != nil {
			return fmt.Errorf("stock record %q: %w", s.ConsensusAddress, err)
		}
		if s.Power < 0 {
			return fmt.Errorf("stock record %s@%d: negative power", s.ConsensusAddress, s.EffectiveHeight)
		}
		k := key{s.ConsensusAddress, s.EffectiveHeight}
		if seen[k] {
			return fmt.Errorf("stock record %s@%d repeated", s.ConsensusAddress, s.EffectiveHeight)
		}
		seen[k] = true
	}
	return nil
}

// Validate checks a snapshot's shape.
func (s Snapshot) Validate() error {
	if s.Round == 0 {
		return fmt.Errorf("snapshot round must be at least 1")
	}
	for _, c := range s.Candidates {
		if _, err := sdk.ValAddressFromBech32(c.OperatorAddress); err != nil {
			return fmt.Errorf("candidate %q: %w", c.OperatorAddress, err)
		}
	}
	for _, r := range s.Ranking {
		if _, err := sdk.ValAddressFromBech32(r); err != nil {
			return fmt.Errorf("ranking %q: %w", r, err)
		}
	}
	for _, t := range s.Tickets {
		if _, err := sdk.ValAddressFromBech32(t.Holder); err != nil {
			return fmt.Errorf("ticket holder %q: %w", t.Holder, err)
		}
	}
	return nil
}
