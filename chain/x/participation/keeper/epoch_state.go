package keeper

import (
	"context"
	"fmt"
)

// AdvanceEpoch reserves the id before scoring. A failed computation must
// never leave a partially written snapshot available for reuse.
func (k Keeper) AdvanceEpoch(ctx context.Context, height int64) (uint64, error) {
	s, err := k.EpochState.Get(ctx)
	if err != nil {
		return 0, err
	}
	if s.LastClosedEpoch == ^uint64(0) || height <= s.LastCloseHeight {
		return 0, fmt.Errorf("invalid epoch advance at height %d from %v", height, s)
	}
	s.LastClosedEpoch++
	s.LastCloseHeight = height
	return s.LastClosedEpoch, k.EpochState.Set(ctx, s)
}

func (k Keeper) LastClosedEpoch(ctx context.Context) (uint64, error) {
	s, err := k.EpochState.Get(ctx)
	return s.LastClosedEpoch, err
}

func (k Keeper) EpochClosedAt(ctx context.Context, height int64) (uint64, bool, error) {
	s, err := k.EpochState.Get(ctx)
	return s.LastClosedEpoch, err == nil && height > 1 && s.LastCloseHeight == height, err
}
