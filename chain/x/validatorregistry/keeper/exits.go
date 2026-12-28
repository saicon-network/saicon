package keeper

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"time"

	"cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"
	stakingtypes "github.com/cosmos/cosmos-sdk/x/staking/types"

	"github.com/saicon-network/saicon/chain/x/validatorregistry/types"
)

// pendingExit is one validator whose exit is requested and not yet effective.
type pendingExit struct {
	addr sdk.ValAddress
	md   types.ValidatorMetadata
}

// pendingExits returns every pending exit in processing order: by request height,
// then by operator address bytes.
func (k Keeper) pendingExits(ctx context.Context) ([]pendingExit, error) {
	var out []pendingExit
	err := k.IterateValidatorMetadata(ctx, func(addr sdk.ValAddress, md types.ValidatorMetadata) bool {
		if md.Exit.IsPending() {
			out = append(out, pendingExit{addr: addr, md: md})
		}
		return false
	})
	if err != nil {
		return nil, err
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].md.Exit.RequestedHeight != out[j].md.Exit.RequestedHeight {
			return out[i].md.Exit.RequestedHeight < out[j].md.Exit.RequestedHeight
		}
		return bytes.Compare(out[i].addr, out[j].addr) < 0
	})
	return out, nil
}

// PendingExits returns the records with a pending exit, in the order the epoch
// boundary processes them.
func (k Keeper) PendingExits(ctx context.Context) ([]types.ValidatorMetadata, error) {
	pending, err := k.pendingExits(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]types.ValidatorMetadata, len(pending))
	for i, p := range pending {
		out[i] = p.md
	}
	return out, nil
}

// HasExit reports whether val has an exit on its record, pending or already
// effective. An effective exit is cleared when the validator really returns to
// the set, so this is true exactly while the validator is leaving or has left.
func (k Keeper) HasExit(ctx context.Context, val sdk.ValAddress) (bool, error) {
	md, found, err := k.GetValidatorMetadata(ctx, val)
	if err != nil || !found {
		return false, err
	}
	return md.Exit != nil, nil
}

// ProcessExits carries out the exits due at the participation epoch boundary
// `boundary` (ADR-0017, spec §4.4). x/stakeengine calls it from its BeginBlock
// in the first block after the boundary — after x/participation and x/rewards
// closed and paid the boundary's epoch in its EndBlock, so that epoch is the
// exiting validator's last — and, with epochs off, in every block's BeginBlock
// with that block as the boundary.
//
// A due exit is one requested before the boundary block. Exits run in request
// order. Keep the final bonded validator and the final powered validator.
// The first exit removing power may cross one third. Each further powered
// exit must keep the cumulative share strictly below one third. A
// deferred exit keeps its place for the next boundary. A validator already out
// of the set has nothing to remove and always goes. The bonded set is read here,
// so a validator x/evidence or x/slashing jailed earlier in this BeginBlock no
// longer counts toward it.
//
// Applying an exit undelegates all of the operator's own stake — x/staking jails
// the validator below its MinSelfDelegation, and its EndBlock of this same block
// takes the validator's power out, which CometBFT applies two blocks later —
// puts that unbonding entry on hold until T0 + 50 days (v0.12.0,
// ReturnExitStakes releases it), and records T0 (this block's height and time,
// the entry's creation height) and the return time. The entry is created in the
// block whose x/staking EndBlock removes the power, so a double-sign in either
// block the validator still signs with the own stake (T0, T0+1) slashes the
// entry, as x/staking slashes any self-undelegation. It runs in a cache context
// written back only on success; a failure leaves the exit pending and is
// logged, never returned: an exit that cannot be applied must not halt the
// chain.
func (k Keeper) ProcessExits(ctx context.Context, boundary int64) error {
	sdkCtx := sdk.UnwrapSDKContext(ctx)

	pending, err := k.pendingExits(ctx)
	if err != nil || len(pending) == 0 {
		return err
	}
	bondedVals, err := k.stakingKeeper.GetBondedValidatorsByPower(ctx)
	if err != nil {
		return err
	}
	var powers map[string]int64
	if k.consensus != nil {
		powers, err = k.consensus.ConsensusPowers(ctx)
		if err != nil {
			return err
		}
	}
	bonded := make(map[string]math.Int, len(bondedVals))
	total := math.ZeroInt()
	for _, v := range bondedVals {
		if v.IsJailed() {
			continue
		}
		op, err := sdk.ValAddressFromBech32(v.GetOperator())
		if err != nil {
			return err
		}
		power := v.Tokens
		if len(powers) > 0 {
			power = math.NewInt(powers[string(op)])
		}
		bonded[string(op)] = power
		total = total.Add(power)
	}

	removed := math.ZeroInt()
	appliedBonded := 0
	for _, p := range pending {
		if p.md.Exit.RequestedHeight >= boundary {
			continue
		}
		power, inSet := bonded[string(p.addr)]
		if inSet {
			if len(bonded)-appliedBonded <= 1 || (power.IsPositive() && removed.Add(power).Equal(total)) {
				k.deferExit(sdkCtx, p.addr, types.ExitDeferredLastValidator, nil)
				continue
			}
			if power.IsPositive() && removed.IsPositive() && removed.Add(power).MulRaw(3).GTE(total) {
				k.deferExit(sdkCtx, p.addr, types.ExitDeferredPowerLimit, nil)
				continue
			}
		}
		if err := k.applyExit(sdkCtx, p.addr); err != nil {
			k.deferExit(sdkCtx, p.addr, types.ExitDeferredError, err)
			continue
		}
		if inSet {
			removed = removed.Add(power)
			appliedBonded++
		}
	}
	return nil
}

// applyExit carries out one exit in a cache context.
func (k Keeper) applyExit(ctx sdk.Context, val sdk.ValAddress) error {
	cache, write := ctx.CacheContext()

	amount := math.ZeroInt()
	var completion time.Time
	undelegated := false
	op := sdk.AccAddress(val.Bytes())
	del, err := k.stakingKeeper.GetDelegation(cache, op, val)
	switch {
	case errors.Is(err, stakingtypes.ErrNoDelegation):
	case err != nil:
		return err
	case del.Shares.IsPositive():
		// x/staking creates one unbonding entry for this and fires
		// AfterUnbondingInitiated, where holdExitUnbonding puts it on hold under
		// the marker and records its id on the exit (v0.12.0).
		if completion, amount, err = k.stakingKeeper.Undelegate(WithExitInProgress(cache, val), op, val, del.Shares); err != nil {
			return err
		}
		undelegated = true
	}

	// Read the record again: the undelegation can rewrite it. A validator out of
	// the set with no other delegators is removed inside Unbond, and
	// AfterValidatorRemoved makes the record INACTIVE.
	md, found, err := k.GetValidatorMetadata(cache, val)
	if err != nil {
		return err
	}
	if !found || md.Exit == nil {
		return errors.New("exit record vanished during the undelegation")
	}
	t0 := ctx.BlockTime()
	md.Exit.EffectiveHeight = ctx.BlockHeight()
	md.Exit.EffectiveTime = t0
	md.Exit.UnbondedAmount = amount
	md.Exit.UnbondingCompleteTime = completion
	md.Exit.StakeReturnTime = t0.Add(types.ExitStakeReturnPeriod)
	if undelegated {
		// x/staking only logs an error from AfterUnbondingInitiated, so the hold
		// is checked here: an exit whose stake would be released after 21 days
		// instead of 50 is not applied (the cache is dropped and the exit stays
		// pending, deferred with reason error).
		if md.Exit.UnbondingId == 0 {
			return errors.New("the exit's unbonding entry was not put on hold")
		}
		if _, idx, carriers, err := k.heldExitEntry(cache, val, md.Exit.UnbondingId); err != nil {
			return err
		} else if idx < 0 || carriers != 1 {
			return fmt.Errorf("the exit's unbonding entry %d is not held", md.Exit.UnbondingId)
		}
	} else {
		// No own stake was left to undelegate, so nothing is held.
		md.Exit.StakeReturned = true
		md.Exit.StakeReturnedTime = t0
	}
	if err := k.SetValidatorMetadata(cache, val, md); err != nil {
		return err
	}

	cache.EventManager().EmitEvent(sdk.NewEvent(
		types.EventTypeExitEffective,
		sdk.NewAttribute(types.AttributeKeyValidator, val.String()),
		sdk.NewAttribute(types.AttributeKeyHeight, strconv.FormatInt(ctx.BlockHeight(), 10)),
		sdk.NewAttribute(types.AttributeKeyTime, t0.UTC().Format(time.RFC3339Nano)),
		sdk.NewAttribute(types.AttributeKeyRequestedHeight, strconv.FormatInt(md.Exit.RequestedHeight, 10)),
		sdk.NewAttribute(types.AttributeKeyUnbondedAmount, amount.String()),
		sdk.NewAttribute(types.AttributeKeyUnbondingCompleteTime, completion.UTC().Format(time.RFC3339Nano)),
		sdk.NewAttribute(types.AttributeKeyUnbondingID, strconv.FormatUint(md.Exit.UnbondingId, 10)),
		sdk.NewAttribute(types.AttributeKeyStakeReturnTime, md.Exit.StakeReturnTime.UTC().Format(time.RFC3339Nano)),
	))
	write()
	return nil
}

func (k Keeper) deferExit(ctx sdk.Context, val sdk.ValAddress, reason string, cause error) {
	if cause != nil {
		ctx.Logger().Error("validatorregistry: exit not applied at this boundary; it stays pending",
			"validator", val.String(), "err", cause)
	}
	ctx.EventManager().EmitEvent(sdk.NewEvent(
		types.EventTypeExitDeferred,
		sdk.NewAttribute(types.AttributeKeyValidator, val.String()),
		sdk.NewAttribute(types.AttributeKeyHeight, strconv.FormatInt(ctx.BlockHeight(), 10)),
		sdk.NewAttribute(types.AttributeKeyReason, reason),
	))
}

// EnforceEffectiveExits closes the window in which an applied exit could be
// undone (spec §4.5), and since v0.12.0 every block until the exit's own stake
// is returned. The exit is applied in T0's BeginBlock, so during T0's
// transactions the validator is still bonded, jailed, until x/staking's
// EndBlocker of T0. A MsgUnjail there would keep it in the set; the ante refuses
// one, and this backstop catches one executed without the ante (gov, group,
// ICA): a record with an effective exit whose validator is bonded and not
// jailed can only have been unjailed there, so it is jailed again — no slash —
// and x/staking removes it in the next block. A validator that really returned
// later went through x/staking's unbonding → bonded transition, whose
// AfterValidatorBonded hook already cleared its exit.
//
// Runs in the registry's EndBlock, after x/staking's. Failures are logged, never
// returned: this must not halt the chain.
func (k Keeper) EnforceEffectiveExits(ctx context.Context) error {
	sdkCtx := sdk.UnwrapSDKContext(ctx)
	var due []sdk.ValAddress
	if err := k.IterateValidatorMetadata(ctx, func(addr sdk.ValAddress, md types.ValidatorMetadata) bool {
		if md.Exit.IsEffective() {
			due = append(due, addr)
		}
		return false
	}); err != nil {
		sdkCtx.Logger().Error("validatorregistry: effective exits not checked", "err", err)
		return nil
	}
	for _, val := range due {
		v, err := k.stakingKeeper.GetValidator(ctx, val)
		if err != nil || !v.IsBonded() || v.IsJailed() {
			continue
		}
		cons, err := v.GetConsAddr()
		if err == nil {
			err = k.stakingKeeper.Jail(ctx, cons)
		}
		if err != nil {
			sdkCtx.Logger().Error("validatorregistry: an exited validator is back in the set and could not be jailed",
				"validator", val.String(), "err", err)
			continue
		}
		sdkCtx.EventManager().EmitEvent(sdk.NewEvent(
			types.EventTypeExitEnforced,
			sdk.NewAttribute(types.AttributeKeyValidator, val.String()),
			sdk.NewAttribute(types.AttributeKeyHeight, strconv.FormatInt(sdkCtx.BlockHeight(), 10)),
		))
	}
	return nil
}

// clearEffectiveExit drops an effective exit from val's record. Called when
// x/staking bonds the validator again — a real return to the set. A pending exit
// stays: the validator still asked to leave. So does an exit whose own stake is
// still held: the record is what releases it (AfterValidatorBonded does not get
// here for one; EnforceEffectiveExits jails such a validator again).
func (k Keeper) clearEffectiveExit(ctx context.Context, val sdk.ValAddress) error {
	md, found, err := k.GetValidatorMetadata(ctx, val)
	if err != nil || !found || !md.Exit.IsEffective() || md.Exit.StakeHeld() {
		return err
	}
	md.Exit = nil
	return k.SetValidatorMetadata(ctx, val, md)
}
