package keeper

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	errorsmod "cosmossdk.io/errors"
	"cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"
	stakingtypes "github.com/cosmos/cosmos-sdk/x/staking/types"

	"github.com/saicon-network/saicon/chain/x/validatorregistry/types"
)

// The 50-day return of an exit's own stake (project decision 2026-12-03, ADR-0017,
// v0.12.0) uses x/staking's own hold on an unbonding entry, not an escrow of
// this module:
//
//   - at T0, the first block after the boundary, ProcessExits undelegates the
//     operator's own stake, on a context carrying the exit-in-progress marker;
//     x/staking creates one unbonding entry and fires AfterUnbondingInitiated,
//     where holdExitUnbonding recognises the marker and the operator->validator
//     pair, puts that entry on hold (PutUnbondingOnHold) and records its id on
//     the exit;
//   - x/staking's EndBlocker skips a held entry when it matures at T0 + 21 days,
//     and SlashUnbondingDelegation still slashes it (a held entry is slashable
//     even once mature), so a double-sign proven within the evidence window
//     reaches it exactly as it reaches any unbonding entry;
//   - at the first block at or past T0 + ExitStakeReturnPeriod, ReturnExitStakes
//     releases the hold (UnbondingCanComplete), which pays the entry out at once.
//
// Only an entry created under the marker for its own operator->validator pair is
// ever held: a delegator's unbonding, an operator's ordinary undelegation and
// every redelegation or validator unbonding pass through untouched.

// holdExitUnbonding is the AfterUnbondingInitiated hook. It acts only while the
// boundary carries out an exit (the WithExitInProgress marker) and only on the
// unbonding entry of that validator's own operator; it puts the entry on hold and
// records its id on the pending exit. x/staking only logs an error from this
// hook, so applyExit checks afterwards that the hold was taken and abandons the
// exit (deferred, reason error) when it was not.
//
// After a zero-height restart x/staking's id counter starts again while older
// entries keep their ids, so the new entry can carry an id an older own entry
// of the same operator already carries; PutUnbondingOnHold would then hold the
// older entry (it takes the first entry with the id), and the exit would be
// abandoned at every boundary. The new entry is given an id of its own first
// (ownExitEntryID).
func (k Keeper) holdExitUnbonding(ctx context.Context, id uint64) error {
	val, ok := exitInProgressValidator(ctx)
	if !ok {
		return nil
	}
	typ, err := k.stakingKeeper.GetUnbondingType(ctx, id)
	if err != nil {
		return err
	}
	if typ != stakingtypes.UnbondingType_UnbondingDelegation {
		return nil
	}
	ubd, err := k.stakingKeeper.GetUnbondingDelegationByUnbondingID(ctx, id)
	if err != nil {
		return err
	}
	own, err := k.isOwnUnbonding(ubd, val)
	if err != nil || !own {
		return err
	}
	md, found, err := k.GetValidatorMetadata(ctx, val)
	if err != nil {
		return err
	}
	if !found || !md.Exit.IsPending() || md.Exit.UnbondingId != 0 {
		return fmt.Errorf("validatorregistry: unbonding %d of validator %s has no pending exit to hold it for", id, val.String())
	}
	if id, err = k.ownExitEntryID(ctx, ubd, id); err != nil {
		return err
	}
	if err := k.stakingKeeper.PutUnbondingOnHold(ctx, id); err != nil {
		return err
	}
	md.Exit.UnbondingId = id
	return k.SetValidatorMetadata(ctx, val, md)
}

// ownExitEntryID returns the id under which the exit's new entry — the last
// entry of ubd, where x/staking appends it — can be held: id itself when no
// other entry of ubd carries it, and otherwise a fresh id from x/staking's
// counter, with the entry and the id index rewritten under it. A fresh id is
// one the counter never handed out since the last restart, so its index entry
// belongs to no other unbonding; it is drawn again while an older entry of ubd
// (one restored at the restart) still carries it.
func (k Keeper) ownExitEntryID(ctx context.Context, ubd stakingtypes.UnbondingDelegation, id uint64) (uint64, error) {
	last := len(ubd.Entries) - 1
	if last < 0 || ubd.Entries[last].UnbondingId != id {
		return 0, fmt.Errorf("validatorregistry: unbonding %d is not the newest entry of %s's own unbonding", id, ubd.ValidatorAddress)
	}
	carried := func(id uint64) bool {
		for _, e := range ubd.Entries[:last] {
			if e.UnbondingId == id {
				return true
			}
		}
		return false
	}
	if !carried(id) {
		return id, nil
	}
	fresh := id
	// Each draw is larger than the last, so at most one per older entry collides.
	for n := 0; carried(fresh); n++ {
		if n > last {
			return 0, fmt.Errorf("validatorregistry: no free unbonding id for %s's exit entry", ubd.ValidatorAddress)
		}
		var err error
		if fresh, err = k.stakingKeeper.IncrementUnbondingID(ctx); err != nil {
			return 0, err
		}
	}
	ubd.Entries[last].UnbondingId = fresh
	if err := k.stakingKeeper.SetUnbondingDelegation(ctx, ubd); err != nil {
		return 0, err
	}
	// Writes the index and the unbonding type for the fresh id.
	if err := k.stakingKeeper.SetUnbondingDelegationByUnbondingID(ctx, ubd, fresh); err != nil {
		return 0, err
	}
	return fresh, nil
}

// isOwnUnbonding reports whether ubd is the operator's own unbonding from val:
// delegator and validator are the same 20 bytes.
func (k Keeper) isOwnUnbonding(ubd stakingtypes.UnbondingDelegation, val sdk.ValAddress) (bool, error) {
	del, err := k.addressCodec.StringToBytes(ubd.DelegatorAddress)
	if err != nil {
		return false, err
	}
	v, err := sdk.ValAddressFromBech32(ubd.ValidatorAddress)
	if err != nil {
		return false, err
	}
	return string(del) == string(val.Bytes()) && string(v.Bytes()) == string(val.Bytes()), nil
}

// heldExitEntry finds, in the operator's own unbonding from val, the entry that
// carries id and is on hold. It searches the entries themselves, not x/staking's
// id index, so it works after a zero-height restart too (the entries keep their
// id and hold count; the index does not survive). It returns the unbonding, the
// entry's index (-1 when there is none) and how many entries carry id.
func (k Keeper) heldExitEntry(ctx context.Context, val sdk.ValAddress, id uint64) (stakingtypes.UnbondingDelegation, int, int, error) {
	ubd, err := k.stakingKeeper.GetUnbondingDelegation(ctx, sdk.AccAddress(val.Bytes()), val)
	if errors.Is(err, stakingtypes.ErrNoUnbondingDelegation) {
		return ubd, -1, 0, nil
	}
	if err != nil {
		return ubd, -1, 0, err
	}
	idx, carriers := -1, 0
	for i, e := range ubd.Entries {
		if e.UnbondingId != id {
			continue
		}
		carriers++
		if idx < 0 && e.OnHold() {
			idx = i
		}
	}
	return ubd, idx, carriers, nil
}

// ReturnExitStakes pays back every exit's held own stake whose return time has
// come: at the first block whose time is at or past T0 + ExitStakeReturnPeriod
// it releases x/staking's hold, which completes the matured entry and sends the
// stake to the operator, and it records the return and emits
// validator_exit_stake_returned. It runs in the registry's EndBlock, each return
// in a cache context written back only on success. A failure is logged and
// retried at the next block, never returned: a stuck return must not halt the
// chain.
func (k Keeper) ReturnExitStakes(ctx context.Context) error {
	sdkCtx := sdk.UnwrapSDKContext(ctx)
	now := sdkCtx.BlockTime()
	var due []sdk.ValAddress
	if err := k.IterateValidatorMetadata(ctx, func(addr sdk.ValAddress, md types.ValidatorMetadata) bool {
		if md.Exit.StakeHeld() && !now.Before(md.Exit.StakeReturnTime) {
			due = append(due, addr)
		}
		return false
	}); err != nil {
		sdkCtx.Logger().Error("validatorregistry: held exit stakes not read; returns retried next block", "err", err)
		return nil
	}
	for _, val := range due {
		cache, write := sdkCtx.CacheContext()
		done, err := k.returnExitStake(cache, val)
		if err != nil {
			sdkCtx.Logger().Error("validatorregistry: an exit's own stake could not be returned; retried next block",
				"validator", val.String(), "err", err)
			continue
		}
		if done {
			write()
		}
	}
	return nil
}

// returnExitStake releases one exit's hold. It reports false, writing nothing,
// when x/staking's entry has not matured yet — possible only if governance raised
// the unbonding period above ExitStakeReturnPeriod; the stake then comes back at
// the first block at or past both times.
func (k Keeper) returnExitStake(ctx sdk.Context, val sdk.ValAddress) (bool, error) {
	md, found, err := k.GetValidatorMetadata(ctx, val)
	if err != nil {
		return false, err
	}
	if !found || !md.Exit.StakeHeld() {
		return false, nil
	}
	now := ctx.BlockTime()
	if now.Before(md.Exit.StakeReturnTime) {
		// By construction unreachable (ReturnExitStakes filters on it); kept so
		// that no path through here can release a stake early.
		return false, fmt.Errorf("return time %s not reached", md.Exit.StakeReturnTime.UTC().Format(time.RFC3339))
	}

	id := md.Exit.UnbondingId
	amount := math.ZeroInt()
	ubd, idx, carriers, err := k.heldExitEntry(ctx, val, id)
	if err != nil {
		return false, err
	}
	switch {
	case idx < 0:
		// The held entry is gone: something outside the ante took it (the exit
		// hold check has logged it). Nothing is left to release; record the
		// return so the chain stops looking for it.
		ctx.Logger().Error("validatorregistry: an exit's held unbonding entry is gone; recording the return with nothing paid",
			"validator", val.String(), "unbonding_id", id)
	case !ubd.Entries[idx].IsMature(now):
		return false, nil
	default:
		amount = ubd.Entries[idx].Balance
		// x/staking's id index (id -> unbonding) does not survive a zero-height
		// export and import: InitGenesis restores the entries, with their id and
		// hold count, but neither the index nor the id counter, so the id may also
		// have been reused since. The entry is then indexed again under a fresh id
		// before the release; it is completed in the same call, so no other
		// operation can ever see the fresh id.
		if carriers != 1 || !k.indexedAt(ctx, id, ubd) {
			fresh, err := k.stakingKeeper.IncrementUnbondingID(ctx)
			if err != nil {
				return false, err
			}
			ubd.Entries[idx].UnbondingId = fresh
			if err := k.stakingKeeper.SetUnbondingDelegation(ctx, ubd); err != nil {
				return false, err
			}
			if err := k.stakingKeeper.SetUnbondingDelegationByUnbondingID(ctx, ubd, fresh); err != nil {
				return false, err
			}
			id = fresh
			md.Exit.UnbondingId = fresh
		}
		if err := k.stakingKeeper.UnbondingCanComplete(ctx, id); err != nil {
			return false, err
		}
		// UnbondingCanComplete pays a matured entry only when no other hold is on
		// it. This module is the only one that holds an entry; check anyway, so a
		// half-released stake is never recorded as returned.
		if _, _, left, err := k.heldExitEntry(ctx, val, id); err != nil {
			return false, err
		} else if left > 0 {
			return false, fmt.Errorf("unbonding %d was released but not paid out", id)
		}
	}

	md.Exit.StakeReturned = true
	md.Exit.StakeReturnedTime = now
	if err := k.SetValidatorMetadata(ctx, val, md); err != nil {
		return false, err
	}
	ctx.EventManager().EmitEvent(sdk.NewEvent(
		types.EventTypeExitStakeReturned,
		sdk.NewAttribute(types.AttributeKeyValidator, val.String()),
		sdk.NewAttribute(types.AttributeKeyHeight, strconv.FormatInt(ctx.BlockHeight(), 10)),
		sdk.NewAttribute(types.AttributeKeyTime, now.UTC().Format(time.RFC3339Nano)),
		sdk.NewAttribute(types.AttributeKeyAmount, amount.String()),
		sdk.NewAttribute(types.AttributeKeyUnbondingID, strconv.FormatUint(id, 10)),
		sdk.NewAttribute(types.AttributeKeyStakeReturnTime, md.Exit.StakeReturnTime.UTC().Format(time.RFC3339Nano)),
	))
	return true, nil
}

// refuseOwnDelegationWhileHeld is the BeforeDelegationCreated rule: del is
// val's operator and val's exit holds its own stake.
func (k Keeper) refuseOwnDelegationWhileHeld(ctx context.Context, del sdk.AccAddress, val sdk.ValAddress) error {
	if !bytes.Equal(del, val) {
		return nil
	}
	md, found, err := k.GetValidatorMetadata(ctx, val)
	if err != nil || !found || !md.Exit.StakeHeld() {
		return err
	}
	return errorsmod.Wrapf(types.ErrExitEffective,
		"validator %s exited at height %d; its operator's own stake is held until %s and the operator cannot delegate to it before then",
		val.String(), md.Exit.EffectiveHeight, md.Exit.StakeReturnTime.UTC().Format(time.RFC3339))
}

// indexedAt reports whether x/staking's id index resolves id to ubd's
// delegator->validator pair.
func (k Keeper) indexedAt(ctx context.Context, id uint64, ubd stakingtypes.UnbondingDelegation) bool {
	typ, err := k.stakingKeeper.GetUnbondingType(ctx, id)
	if err != nil || typ != stakingtypes.UnbondingType_UnbondingDelegation {
		return false
	}
	got, err := k.stakingKeeper.GetUnbondingDelegationByUnbondingID(ctx, id)
	if err != nil {
		return false
	}
	return got.DelegatorAddress == ubd.DelegatorAddress && got.ValidatorAddress == ubd.ValidatorAddress
}

// ExitStakeHoldInvariant asserts V-18: an exit's own stake is never released
// before its return time: for every exit whose return time has not come, the
// unbonding entry it recorded is still there and still on hold; and no exit is
// recorded as returned before its return time while it held a stake.
//
// It is checked in the registry's EndBlock and, unlike V-1, V-3 and V-5, a break
// is logged and emitted as validator_exit_hold_broken rather than halting the
// chain (ADR-0017). No known path breaks it: the ante and BeforeDelegationCreated
// refuse a cancellation of the held entry on every path, and a slash reduces the
// entry without lifting the hold. A break would therefore be a defect whose harm
// is bounded to one operator receiving its own stake early; a halt would stop the
// whole network over it.
func (k Keeper) ExitStakeHoldInvariant(ctx context.Context) (string, bool) {
	now := sdk.UnwrapSDKContext(ctx).BlockTime()
	var broken []string
	err := k.IterateValidatorMetadata(ctx, func(addr sdk.ValAddress, md types.ValidatorMetadata) bool {
		e := md.Exit
		if !e.IsEffective() {
			return false
		}
		if e.StakeReturned {
			if e.UnbondingId != 0 && e.StakeReturnedTime.Before(e.StakeReturnTime) {
				broken = append(broken, fmt.Sprintf("%s: returned at %s, before its return time %s", addr.String(),
					e.StakeReturnedTime.UTC().Format(time.RFC3339), e.StakeReturnTime.UTC().Format(time.RFC3339)))
			}
			return false
		}
		if !now.Before(e.StakeReturnTime) {
			return false // due: ReturnExitStakes releases it
		}
		_, idx, _, err := k.heldExitEntry(ctx, addr, e.UnbondingId)
		if err != nil {
			broken = append(broken, fmt.Sprintf("%s: held unbonding %d not readable: %v", addr.String(), e.UnbondingId, err))
		} else if idx < 0 {
			broken = append(broken, fmt.Sprintf("%s: unbonding %d no longer held, before its return time %s", addr.String(),
				e.UnbondingId, e.StakeReturnTime.UTC().Format(time.RFC3339)))
		}
		return false
	})
	if err != nil {
		return fmt.Sprintf("validatorregistry V-18: exit hold check: %v", err), true
	}
	if len(broken) == 0 {
		return "", false
	}
	return "validatorregistry V-18 broken: an exit's own stake left its hold before the return time: " + strings.Join(broken, "; "), true
}

// CheckExitStakeHolds runs ExitStakeHoldInvariant and reports a break without
// halting.
func (k Keeper) CheckExitStakeHolds(ctx context.Context) {
	msg, broken := k.ExitStakeHoldInvariant(ctx)
	if !broken {
		return
	}
	sdkCtx := sdk.UnwrapSDKContext(ctx)
	sdkCtx.Logger().Error(msg)
	sdkCtx.EventManager().EmitEvent(sdk.NewEvent(
		types.EventTypeExitHoldBroken,
		sdk.NewAttribute(types.AttributeKeyHeight, strconv.FormatInt(sdkCtx.BlockHeight(), 10)),
		sdk.NewAttribute(types.AttributeKeyMessage, msg),
	))
}

// HeldExits returns the records whose exit's own stake is held, in the order it
// comes back: by return time, then by operator address.
func (k Keeper) HeldExits(ctx context.Context) ([]types.ValidatorMetadata, error) {
	held, err := k.heldExits(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]types.ValidatorMetadata, len(held))
	for i, h := range held {
		out[i] = h.md
	}
	return out, nil
}

// heldExit is one validator whose exit's own stake is held.
type heldExit struct {
	addr sdk.ValAddress
	md   types.ValidatorMetadata
}

// heldExits returns every held exit in return order: by return time, then by
// operator address bytes.
func (k Keeper) heldExits(ctx context.Context) ([]heldExit, error) {
	var out []heldExit
	err := k.IterateValidatorMetadata(ctx, func(addr sdk.ValAddress, md types.ValidatorMetadata) bool {
		if md.Exit.StakeHeld() {
			out = append(out, heldExit{addr: addr, md: md})
		}
		return false
	})
	if err != nil {
		return nil, err
	}
	sort.Slice(out, func(i, j int) bool {
		ti, tj := out[i].md.Exit.StakeReturnTime, out[j].md.Exit.StakeReturnTime
		if !ti.Equal(tj) {
			return ti.Before(tj)
		}
		return bytes.Compare(out[i].addr, out[j].addr) < 0
	})
	return out, nil
}
