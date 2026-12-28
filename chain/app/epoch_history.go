package app

import (
	"fmt"

	"cosmossdk.io/collections"
	sdk "github.com/cosmos/cosmos-sdk/types"
)

// reconcileEpochHistory runs after genesis or a legacy migration. Even an
// epoch with no scores can have reward decisions and a caps snapshot.
// Reserve their ids too without rewriting any of the historical records.
func (app *App) reconcileEpochHistory(ctx sdk.Context, firstHeight int64) error {
	k := app.ParticipationKeeper
	s, err := k.EpochState.Get(ctx)
	if err != nil {
		return err
	}
	if s.LastCloseHeight >= max(firstHeight, 1) {
		return fmt.Errorf("epoch close %d must precede initial height %d", s.LastCloseHeight, firstHeight)
	}
	caps, err := app.StakeengineKeeper.CapState.Get(ctx)
	if err != nil {
		return err
	}
	last := max(s.LastClosedEpoch, caps.Epoch)
	it, err := app.RewardsKeeper.RewardSnapshot.Iterate(ctx, new(collections.Range[collections.Pair[uint64, []byte]]).Descending())
	if err != nil {
		return err
	}
	defer func() { _ = it.Close() }()
	if it.Valid() {
		key, err := it.Key()
		if err != nil {
			return err
		}
		last = max(last, key.K1())
	}
	if last == ^uint64(0) {
		return fmt.Errorf("epoch counter exhausted in retained history")
	}
	if last == s.LastClosedEpoch {
		return nil
	}
	s.LastClosedEpoch = last
	return k.EpochState.Set(ctx, s)
}
