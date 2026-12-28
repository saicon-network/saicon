package types

import (
	"fmt"

	"github.com/cosmos/cosmos-sdk/types/bech32"
)

// DefaultGenesis returns the default genesis state
func DefaultGenesis() *GenesisState {
	return &GenesisState{
		Params: DefaultParams(),
	}
}

// Validate performs basic genesis state validation returning an error upon any
// failure.
//
// The address checks are cheap and they matter: every record below is keyed by
// the address it carries, so an empty one would silently collapse rows together
// on import rather than fail.
func (gs GenesisState) Validate() error {
	if _, err := gs.InitialEpochState(); err != nil {
		return err
	}
	if err := gs.Params.Validate(); err != nil {
		return err
	}

	for i, s := range gs.Scores {
		if s.ValidatorAddress == "" {
			return fmt.Errorf("participation genesis: scores[%d]: empty validator_address", i)
		}
	}
	for i, e := range gs.EmpiricalPoints {
		if e.ValidatorAddress == "" {
			return fmt.Errorf("participation genesis: empirical_points[%d]: empty validator_address", i)
		}
		if e.AccumulatedEp.IsNil() {
			return fmt.Errorf("participation genesis: empirical_points[%d] (%s): accumulated_ep is not set",
				i, e.ValidatorAddress)
		}
		if e.AccumulatedEp.IsNegative() {
			return fmt.Errorf("participation genesis: empirical_points[%d] (%s): accumulated_ep is negative: %s",
				i, e.ValidatorAddress, e.AccumulatedEp)
		}
	}
	for _, l := range []struct {
		name string
		list []EpochCount
	}{
		{"epoch_blocks_signed", gs.EpochBlocksSigned},
		{"epoch_blocks_missed", gs.EpochBlocksMissed},
	} {
		for i, c := range l.list {
			if c.ValidatorAddress == "" {
				return fmt.Errorf("participation genesis: %s[%d]: empty validator_address", l.name, i)
			}
		}
	}
	if err := validateWarps(gs.Warps, gs.Scores); err != nil {
		return err
	}
	return gs.validatePSv2()
}

// validatePSv2 checks the PS v2 state of the epoch in progress (S11). Every
// record is keyed by the address bytes it carries, so a duplicate would
// silently collapse two rows on import: duplicates are refused, compared by
// bytes whatever prefix spells them.
func (gs GenesisState) validatePSv2() error {
	key := func(name string, i int, addr string) (string, error) {
		if addr == "" {
			return "", fmt.Errorf("participation genesis: %s[%d]: empty validator_address", name, i)
		}
		_, raw, err := bech32.DecodeAndConvert(addr)
		if err != nil {
			return "", fmt.Errorf("participation genesis: %s[%d] (%s): invalid validator_address: %w", name, i, addr, err)
		}
		return string(raw), nil
	}

	seen := map[string]int{}
	for i, c := range gs.EpochBlocksProposed {
		k, err := key("epoch_blocks_proposed", i, c.ValidatorAddress)
		if err != nil {
			return err
		}
		if j, dup := seen[k]; dup {
			return fmt.Errorf("participation genesis: epoch_blocks_proposed[%d] (%s): duplicate validator, already in epoch_blocks_proposed[%d]", i, c.ValidatorAddress, j)
		}
		seen[k] = i
	}

	seen = map[string]int{}
	for i, t := range gs.EpochProposerTurns {
		k, err := key("epoch_proposer_turns", i, t.ValidatorAddress)
		if err != nil {
			return err
		}
		if j, dup := seen[k]; dup {
			return fmt.Errorf("participation genesis: epoch_proposer_turns[%d] (%s): duplicate validator, already in epoch_proposer_turns[%d]", i, t.ValidatorAddress, j)
		}
		seen[k] = i
		if t.Turns.IsNil() || t.Turns.IsNegative() {
			return fmt.Errorf("participation genesis: epoch_proposer_turns[%d] (%s): turns must be set and not negative", i, t.ValidatorAddress)
		}
	}

	seen = map[string]int{}
	for i, c := range gs.EpochFirstCommit {
		k, err := key("epoch_first_commit", i, c.ValidatorAddress)
		if err != nil {
			return err
		}
		if j, dup := seen[k]; dup {
			return fmt.Errorf("participation genesis: epoch_first_commit[%d] (%s): duplicate validator, already in epoch_first_commit[%d]", i, c.ValidatorAddress, j)
		}
		seen[k] = i
		if c.Count == 0 {
			return fmt.Errorf("participation genesis: epoch_first_commit[%d] (%s): height must be positive", i, c.ValidatorAddress)
		}
	}

	ids := map[uint64]bool{}
	for _, id := range gs.EpochGovProposals {
		if ids[id] {
			return fmt.Errorf("participation genesis: epoch_gov_proposals: duplicate proposal %d", id)
		}
		ids[id] = true
	}

	votes := map[string]int{}
	for i, v := range gs.GovVotes {
		k, err := key("gov_votes", i, v.ValidatorAddress)
		if err != nil {
			return err
		}
		vk := fmt.Sprintf("%d/%x", v.ProposalId, k)
		if j, dup := votes[vk]; dup {
			return fmt.Errorf("participation genesis: gov_votes[%d] (%d, %s): duplicate vote, already in gov_votes[%d]", i, v.ProposalId, v.ValidatorAddress, j)
		}
		votes[vk] = i
	}
	return nil
}

// snapshotKey is a snapshot's store key in a form a map can hold: its epoch
// and the validator's address bytes.
type snapshotKey struct {
	epoch uint64
	addr  string
}

// validateWarps checks the WARP rows, and refuses every row invariant V-16
// would report once imported, so a genesis that validates also starts clean:
//
//   - a row with last_epoch 0 (punished before it was ever scored) is exactly 0;
//   - a row with last_epoch > 0 has a snapshot at that epoch in scores.
//
// The store keys rows and snapshots by address bytes, so both the duplicate
// check and the snapshot lookup compare bytes, whatever prefix each record was
// spelled with: two rows for one validator would leave whichever was imported
// last. A snapshot's warp, when it has one, must lie within [0, 100].
func validateWarps(rows []WarpState, scores []ParticipationScoreSnapshot) error {
	snapshots := make(map[snapshotKey]bool, len(scores))
	for i, s := range scores {
		if s.Warp != nil {
			if err := ValidateWarpValue(*s.Warp); err != nil {
				return fmt.Errorf("participation genesis: scores[%d] (%s): warp: %w", i, s.ValidatorAddress, err)
			}
		}
		// An undecodable address cannot back a row; InitGenesis refuses it.
		if _, raw, err := bech32.DecodeAndConvert(s.ValidatorAddress); err == nil {
			snapshots[snapshotKey{s.EpochId, string(raw)}] = true
		}
	}

	seen := make(map[string]int, len(rows))
	for i, w := range rows {
		if w.ValidatorAddress == "" {
			return fmt.Errorf("participation genesis: warps[%d]: empty validator_address", i)
		}
		_, raw, err := bech32.DecodeAndConvert(w.ValidatorAddress)
		if err != nil {
			return fmt.Errorf("participation genesis: warps[%d] (%s): invalid validator_address: %w", i, w.ValidatorAddress, err)
		}
		if j, dup := seen[string(raw)]; dup {
			return fmt.Errorf("participation genesis: warps[%d] (%s): duplicate validator, already in warps[%d]", i, w.ValidatorAddress, j)
		}
		seen[string(raw)] = i
		if err := ValidateWarpValue(w.Value); err != nil {
			return fmt.Errorf("participation genesis: warps[%d] (%s): %w", i, w.ValidatorAddress, err)
		}
		if w.LastEpoch == 0 {
			if !w.Value.IsZero() {
				return fmt.Errorf("participation genesis: warps[%d] (%s): never scored (last_epoch 0) but holds %s; only 0 is allowed",
					i, w.ValidatorAddress, w.Value)
			}
			continue
		}
		if !snapshots[snapshotKey{w.LastEpoch, string(raw)}] {
			return fmt.Errorf("participation genesis: warps[%d] (%s): no snapshot in scores at its last_epoch %d",
				i, w.ValidatorAddress, w.LastEpoch)
		}
	}
	return nil
}

// InitialEpochState reconstructs the watermark of an export written before
// v0.13.0. Its old boundary height cannot be inferred after a grid change.
func (gs GenesisState) InitialEpochState() (EpochState, error) {
	var last uint64
	for _, v := range gs.Scores {
		last = max(last, v.EpochId)
	}
	for _, v := range gs.EmpiricalPoints {
		last = max(last, v.LastEpochUpdate)
	}
	for _, v := range gs.Warps {
		last = max(last, v.LastEpoch)
	}
	if last == ^uint64(0) || (gs.EpochState != nil && gs.EpochState.LastClosedEpoch == ^uint64(0)) {
		return EpochState{}, fmt.Errorf("participation genesis: epoch counter exhausted")
	}
	if gs.EpochState == nil {
		return EpochState{LastClosedEpoch: last}, nil
	}
	s := *gs.EpochState
	if s.LastClosedEpoch < last || s.LastCloseHeight < 0 || s.LastCloseHeight == 1 || (s.LastClosedEpoch == 0 && s.LastCloseHeight != 0) {
		return EpochState{}, fmt.Errorf("invalid epoch state %v for history through epoch %d", s, last)
	}
	return s, nil
}
