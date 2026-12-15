package keeper

import (
	"context"
	"errors"

	"cosmossdk.io/collections"
	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/saicon-network/saicon/chain/x/selection/types"
)

// InitGenesis writes the params, the pending snapshot, the rotation records
// and the stock-power history, and starts in stock mode with the mirror equal
// to x/staking's set: the set InitChain gives CometBFT. It runs after
// x/staking and x/genutil.
//
// The history is kept only when no record takes effect after the genesis
// height plus 2, the most a chain continuing from its export can hold; a
// history from another height space (a zero-height export) would give a
// later infraction an unrelated power, so it is dropped. An empty history is
// seeded from x/staking's set.
func (k Keeper) InitGenesis(ctx context.Context, gs types.GenesisState) error {
	if err := gs.Validate(); err != nil {
		return err
	}
	if err := k.Params.Set(ctx, gs.Params); err != nil {
		return err
	}
	if gs.Snapshot != nil {
		if err := k.Snapshot.Set(ctx, *gs.Snapshot); err != nil {
			return err
		}
	}
	for _, r := range gs.Rotations {
		if err := k.Rotations.Set(ctx, r.Round, r); err != nil {
			return err
		}
	}

	h := sdk.UnwrapSDKContext(ctx).BlockHeight()
	keep := len(gs.StockHistory) > 0
	for _, s := range gs.StockHistory {
		if s.EffectiveHeight > h+2 {
			keep = false
			sdk.UnwrapSDKContext(ctx).Logger().Info("selection: genesis stock history is from another height space; seeded anew",
				"record_height", s.EffectiveHeight, "genesis_height", h)
			break
		}
	}
	if keep {
		for _, s := range gs.StockHistory {
			cons, err := sdk.ConsAddressFromBech32(s.ConsensusAddress)
			if err != nil {
				return err
			}
			if err := k.ledger.Stock.Set(ctx, collections.Join([]byte(cons), s.EffectiveHeight), s); err != nil {
				return err
			}
		}
		if gs.Pending != nil && len(gs.Pending.ConsensusAddresses) > 0 {
			if err := k.ledger.Pending.Set(ctx, *gs.Pending); err != nil {
				return err
			}
		}
	}

	state := types.State{ModeReason: reasonGenesis}
	if gs.State != nil {
		state = *gs.State
		if state.Mode != types.Mode_MODE_STOCK {
			state.ModeReason = reasonGenesis
		}
	}
	state.Mode = types.Mode_MODE_STOCK
	return k.startInStockMode(ctx, state, !keep)
}

// startInStockMode clears the seats, writes the state (in stock mode) and
// sets the mirror to x/staking's set; with seed, it seeds the history.
func (k Keeper) startInStockMode(ctx context.Context, state types.State, seed bool) error {
	if err := k.Seats.Clear(ctx, nil); err != nil {
		return err
	}
	if err := k.State.Set(ctx, state); err != nil {
		return err
	}
	return k.ledger.ResetToStock(ctx, seed)
}

// InitAtUpgrade brings the module up on a running chain (v0.12.0): the
// given params, stock mode with the mirror equal to the set CometBFT holds,
// the history seeded with it, and every round x/randomness already closed
// marked processed, so the first rotation is the first round that closes
// after the upgrade with a snapshot taken after it.
func (k Keeper) InitAtUpgrade(ctx context.Context, params types.Params) error {
	if err := params.Validate(); err != nil {
		return err
	}
	if err := k.Params.Set(ctx, params); err != nil {
		return err
	}
	if err := k.Snapshot.Remove(ctx); err != nil {
		return err
	}
	latest, _, err := k.randomness.LatestClosedRound(ctx)
	if err != nil {
		return err
	}
	return k.startInStockMode(ctx, types.State{
		Mode:       types.Mode_MODE_STOCK,
		ModeReason: reasonUpgrade,
		LastRound:  latest,
	}, true)
}

// ExportGenesis exports the module.
func (k Keeper) ExportGenesis(ctx context.Context) (*types.GenesisState, error) {
	params, err := k.Params.Get(ctx)
	if err != nil {
		return nil, err
	}
	gs := &types.GenesisState{Params: params}
	state, err := k.State.Get(ctx)
	switch {
	case err == nil:
		gs.State = &state
	case !errors.Is(err, collections.ErrNotFound):
		return nil, err
	}
	pending, err := k.ledger.Pending.Get(ctx)
	switch {
	case err == nil:
		gs.Pending = &pending
	case !errors.Is(err, collections.ErrNotFound):
		return nil, err
	}
	snap, err := k.Snapshot.Get(ctx)
	switch {
	case err == nil:
		gs.Snapshot = &snap
	case !errors.Is(err, collections.ErrNotFound):
		return nil, err
	}
	if err := k.Rotations.Walk(ctx, nil, func(_ uint64, r types.Rotation) (bool, error) {
		gs.Rotations = append(gs.Rotations, r)
		return false, nil
	}); err != nil {
		return nil, err
	}
	if err := k.ledger.Stock.Walk(ctx, nil, func(_ collections.Pair[[]byte, int64], s types.StockRecord) (bool, error) {
		gs.StockHistory = append(gs.StockHistory, s)
		return false, nil
	}); err != nil {
		return nil, err
	}
	return gs, nil
}
