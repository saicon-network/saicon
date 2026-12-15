package keeper

import (
	"context"
	"errors"
	"strconv"
	"time"

	errorsmod "cosmossdk.io/errors"
	sdk "github.com/cosmos/cosmos-sdk/types"
	stakingtypes "github.com/cosmos/cosmos-sdk/x/staking/types"

	"github.com/saicon-network/saicon/chain/x/validatorregistry/types"
)

// RequestExit records the signer's request to leave the validator set
// (ADR-0017, spec §4.3). The exit takes effect in the first block after the next
// safe epoch boundary (ProcessExits, T0), where the chain undelegates the
// operator's whole own stake; nothing changes before then, and the request
// cannot be withdrawn.
//
// Any live status may ask — a validator already out of the set for downtime
// still gets a T0 — but there must be a staking validator with own stake to take
// out, no lock-up running, no exit already pending or effective, and room for one
// more unbonding entry, so the boundary cannot fail on the undelegation.
func (k msgServer) RequestExit(ctx context.Context, req *types.MsgRequestExit) (*types.MsgRequestExitResponse, error) {
	accBytes, err := k.addressCodec.StringToBytes(req.Operator)
	if err != nil {
		return nil, errorsmod.Wrap(err, "invalid operator address")
	}
	val := sdk.ValAddress(accBytes)

	md, found, err := k.GetValidatorMetadata(ctx, val)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, errorsmod.Wrapf(types.ErrValidatorNotFound, "validator %s", val.String())
	}
	if md.Status == types.Status_STATUS_INACTIVE {
		return nil, errorsmod.Wrapf(types.ErrExitNotPossible, "validator %s has already exited", val.String())
	}
	if md.Exit.IsPending() {
		return nil, errorsmod.Wrapf(types.ErrExitPending, "validator %s asked to exit at height %d", val.String(), md.Exit.RequestedHeight)
	}
	if md.Exit.IsEffective() {
		return nil, errorsmod.Wrapf(types.ErrExitEffective, "validator %s exited at height %d", val.String(), md.Exit.EffectiveHeight)
	}

	if _, err := k.stakingKeeper.GetValidator(ctx, val); err != nil {
		if errors.Is(err, stakingtypes.ErrNoValidatorFound) {
			return nil, errorsmod.Wrapf(types.ErrExitNotPossible, "nothing to exit: no staking validator %s", val.String())
		}
		return nil, err
	}
	own, err := k.OwnStakeTokens(ctx, val)
	if err != nil {
		return nil, err
	}
	if !own.IsPositive() {
		return nil, errorsmod.Wrapf(types.ErrExitNotPossible, "nothing to exit: validator %s holds none of its operator's own stake", val.String())
	}

	locked, unlockAt, err := k.SelfStakeLockup(ctx, val)
	if err != nil {
		return nil, err
	}
	if locked {
		return nil, errorsmod.Wrapf(types.ErrLockupActive,
			"validator %s self-stake locked until %s", val.String(), unlockAt.UTC().Format(time.RFC3339))
	}

	full, err := k.stakingKeeper.HasMaxUnbondingDelegationEntries(ctx, sdk.AccAddress(accBytes), val)
	if err != nil {
		return nil, err
	}
	if full {
		return nil, errorsmod.Wrapf(types.ErrExitNotPossible,
			"validator %s's own unbonding entries are full; ask again once one completes", val.String())
	}

	sdkCtx := sdk.UnwrapSDKContext(ctx)
	height := types.LockStartHeight(sdkCtx.BlockHeight())
	md.Exit = &types.ValidatorExit{RequestedHeight: height, RequestedTime: sdkCtx.BlockTime()}
	if err := k.SetValidatorMetadata(ctx, val, md); err != nil {
		return nil, err
	}

	sdkCtx.EventManager().EmitEvent(sdk.NewEvent(
		types.EventTypeExitRequested,
		sdk.NewAttribute(types.AttributeKeyValidator, val.String()),
		sdk.NewAttribute(types.AttributeKeyHeight, strconv.FormatInt(height, 10)),
		sdk.NewAttribute(types.AttributeKeyTime, sdkCtx.BlockTime().UTC().Format(time.RFC3339Nano)),
	))

	return &types.MsgRequestExitResponse{ValidatorAddress: val.String(), RequestedHeight: height}, nil
}
