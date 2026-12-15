package keeper

import (
	"context"

	sdk "github.com/cosmos/cosmos-sdk/types"
)

// BeginBlock closes the window PreBlock opened (S7 spec §6.4) — the backstop is
// awake again from here on — and then carries out the validator exits due at
// the epoch boundary the previous block closed (ADR-0017 §2). A failed exit
// pass leaves the exits pending and is logged; it never halts.
//
// Why in this BeginBlock and not in the boundary's EndBlock: x/evidence slashes
// a double-sign at height X with the distribution height X-1, and x/staking
// slashes an unbonding entry only if it was created at or after that height.
// Undelegated here, the exit's entry is created in the same block whose x/staking
// EndBlock takes the validator's power out; CometBFT applies that two blocks
// later, so the validator signs T0 and T0+1 with its pre-exit power, and both
// infractions (distribution heights T0-1 and T0) reach the entry, as for any
// self-undelegation in a transaction. Undelegated after x/staking's EndBlock of
// the boundary, the entry was one block too early for the last block the
// validator signed, and the own stake's share of a slash fell on the delegators.
// Nothing here depends on the order of the EndBlockers.
func (k Keeper) BeginBlock(ctx context.Context) error {
	if err := k.CloseBeginBlockWindow(ctx); err != nil {
		return err
	}
	sdkCtx := sdk.UnwrapSDKContext(ctx)
	if err := k.MaybeProcessExits(ctx, sdkCtx.BlockHeight()); err != nil {
		sdkCtx.Logger().Error("stakeengine: validator exits not processed; they stay pending", "err", err)
	}
	return nil
}

// EndBlock recomputes the caps on an epoch boundary, fills the queue, then
// asserts V-10. A failed recompute leaves last epoch's caps in force and a
// failed fill leaves the queue for the next block — both are logged, neither
// halts. A broken V-10 halts, like V-1…V-9: coins the queue cannot account for
// are a bug, and continuing would compound it.
//
// The exits due at a boundary are carried out in the next block's BeginBlock,
// so the caps recomputed at the boundary still count the leaving operators' own
// stake in the bonded total; the next boundary's sample no longer does. The
// queue fills against the room an exit frees from the block after the boundary
// on, and never fills a validator with an exit on its record.
func (k Keeper) EndBlock(ctx context.Context) error {
	sdkCtx := sdk.UnwrapSDKContext(ctx)
	if err := k.MaybeRecomputeCaps(ctx, sdkCtx.BlockHeight()); err != nil {
		sdkCtx.Logger().Error("stakeengine: caps not recomputed; the previous epoch's stay in force", "err", err)
	}
	if err := k.FillQueue(ctx); err != nil {
		sdkCtx.Logger().Error("stakeengine: queue not filled this block", "err", err)
	}
	if msg, broken := k.EscrowInvariant(ctx); broken {
		panic(msg)
	}
	return nil
}

// MaybeProcessExits asks x/validatorregistry to carry out, in the BeginBlock of
// height, the exits due at the epoch boundary the previous block closed: a
// boundary b is x/participation's (b % epochLen == 0 and b > 1), so its exits
// are carried out at b+1. With epochs off (epochLen == 0) every block is a
// boundary for the requests made before it, carried out in its own BeginBlock.
func (k Keeper) MaybeProcessExits(ctx context.Context, height int64) error {
	epochLen, err := k.participationKeeper.EpochLengthBlocks(ctx)
	if err != nil {
		return err
	}
	boundary := height
	if epochLen != 0 {
		boundary = height - 1
		if boundary <= 1 || boundary%int64(epochLen) != 0 {
			return nil
		}
	}
	return k.registryKeeper.ProcessExits(ctx, boundary)
}
