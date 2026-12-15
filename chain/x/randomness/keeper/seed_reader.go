package keeper

import (
	"context"
	"errors"
	"fmt"

	"cosmossdk.io/collections"

	"github.com/saicon-network/saicon/chain/x/randomness/types"
)

// The three readers below are what x/selection reads of this module from
// v0.12.0 (S11): the seed of a closed round, whether it was drawn, and whether
// the current window is open with no output in it yet. They return plain
// values, never a draw record or its winners: the shadow draw stays a record
// of this module, and the selection makes its own draw from the seed.

// LatestClosedRound is the newest closed round: the current round's number
// minus one. found is false before the first round closes.
func (k Keeper) LatestClosedRound(ctx context.Context) (uint64, bool, error) {
	r, err := k.CurrentRound.Get(ctx)
	if err != nil {
		return 0, false, err
	}
	if r.Number < 2 {
		return 0, false, nil
	}
	return r.Number - 1, true, nil
}

// ClosedRoundSeed is the seed of a closed round, and whether the round was
// drawn (its quorum met). found is false when the round's record is not kept.
func (k Keeper) ClosedRoundSeed(ctx context.Context, round uint64) (seed []byte, drawn, found bool, err error) {
	d, err := k.draws.Get(ctx, round)
	if err != nil {
		if errors.Is(err, collections.ErrNotFound) {
			return nil, false, false, nil
		}
		return nil, false, false, err
	}
	seed, err = types.DecodeHex(d.Seed, 32)
	if err != nil {
		return nil, false, false, fmt.Errorf("round %d seed: %w", round, err)
	}
	return seed, d.Outcome == types.DrawOutcome_DRAW_OUTCOME_DRAWN, true, nil
}

// FreshWindow is the current round when its window is open and it has no
// submission yet: no output of the round is on chain.
func (k Keeper) FreshWindow(ctx context.Context) (uint64, bool, error) {
	r, err := k.CurrentRound.Get(ctx)
	if err != nil {
		return 0, false, err
	}
	if r.Status != types.RoundStatus_ROUND_STATUS_OPEN {
		return 0, false, nil
	}
	it, err := k.Submissions.Iterate(ctx, nil)
	if err != nil {
		return 0, false, err
	}
	defer func() { _ = it.Close() }()
	if it.Valid() {
		return r.Number, false, nil
	}
	return r.Number, true, nil
}
