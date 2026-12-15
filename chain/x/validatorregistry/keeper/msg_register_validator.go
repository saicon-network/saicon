package keeper

import (
	"context"
	"strconv"

	errorsmod "cosmossdk.io/errors"
	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/saicon-network/saicon/chain/x/validatorregistry/types"
)

// RegisterValidator onboards the signer as a validator: it creates
// ValidatorMetadata in STATUS_BONDING, with the voluntary lock-up (if any)
// started.
//
// The validator operator identity is derived from the creator account bytes
// (acc and valoper share the same 20-byte key). v0.1 self-registration; real
// x/staking validator linkage is a later WI.
func (k msgServer) RegisterValidator(ctx context.Context, req *types.MsgRegisterValidator) (*types.MsgRegisterValidatorResponse, error) {
	accBytes, err := k.addressCodec.StringToBytes(req.Creator)
	if err != nil {
		return nil, errorsmod.Wrap(err, "invalid creator address")
	}
	valAddr := sdk.ValAddress(accBytes)

	exists, err := k.HasValidatorMetadata(ctx, valAddr)
	if err != nil {
		return nil, err
	}
	if exists {
		return nil, errorsmod.Wrapf(types.ErrValidatorAlreadyRegistered, "validator %s", valAddr.String())
	}

	// The lock-up is voluntary since v0.12.0 (ADR-0017): zero means none, and any
	// positive duration up to ten years is a commitment V-3 enforces from here on.
	// There is no floor to protect any more — leaving goes through MsgRequestExit
	// and the epoch boundary whatever the lock-up — so a short one is harmless.
	lockup := req.LockupDurationSeconds
	switch {
	case lockup < 0:
		return nil, errorsmod.Wrapf(types.ErrLockupTooShort, "requested %d seconds", lockup)
	case lockup > types.MaxLockupDurationSeconds:
		return nil, errorsmod.Wrapf(types.ErrLockupTooLong,
			"requested %d seconds, maximum is %d", lockup, types.MaxLockupDurationSeconds)
	}

	sdkCtx := sdk.UnwrapSDKContext(ctx)

	md := types.ValidatorMetadata{
		Status:                 types.Status_STATUS_BONDING,
		BondingStart:           sdkCtx.BlockTime(),
		BondingStartHeight:     types.LockStartHeight(sdkCtx.BlockHeight()),
		LockupDurationSeconds:  lockup,
		ComplianceFlag:         true,
		LastStatusChangeHeight: types.LockStartHeight(sdkCtx.BlockHeight()),
	}

	if err := k.SetValidatorMetadata(ctx, valAddr, md); err != nil {
		return nil, err
	}

	valAddrStr := valAddr.String()
	sdkCtx.EventManager().EmitEvent(sdk.NewEvent(
		types.EventTypeStatusChanged,
		sdk.NewAttribute(types.AttributeKeyValidator, valAddrStr),
		sdk.NewAttribute(types.AttributeKeyFromStatus, "none"),
		sdk.NewAttribute(types.AttributeKeyToStatus, types.Status_STATUS_BONDING.HumanString()),
		sdk.NewAttribute(types.AttributeKeyHeight, strconv.FormatInt(sdkCtx.BlockHeight(), 10)),
	))

	return &types.MsgRegisterValidatorResponse{ValidatorAddress: valAddrStr}, nil
}
