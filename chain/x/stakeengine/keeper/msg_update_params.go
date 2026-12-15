package keeper

import (
	"bytes"
	"context"

	errorsmod "cosmossdk.io/errors"

	"github.com/saicon-network/saicon/chain/x/stakeengine/types"
)

func (k msgServer) UpdateParams(ctx context.Context, req *types.MsgUpdateParams) (*types.MsgUpdateParamsResponse, error) {
	authority, err := k.addressCodec.StringToBytes(req.Authority)
	if err != nil {
		return nil, errorsmod.Wrap(err, "invalid authority address")
	}
	if !bytes.Equal(k.GetAuthority(), authority) {
		expected, _ := k.addressCodec.BytesToString(k.GetAuthority())
		return nil, errorsmod.Wrapf(types.ErrInvalidSigner, "invalid authority; expected %s, got %s", expected, req.Authority)
	}
	if err := req.Params.Validate(); err != nil {
		return nil, err
	}
	// The ceiling is never below the floor, x/staking's min_commission_rate: a
	// stateful check, so it is here and not in Validate (S11).
	floor, err := k.stakingKeeper.MinCommissionRate(ctx)
	if err != nil {
		return nil, err
	}
	if req.Params.MaxCommissionRate.LT(floor) {
		return nil, errorsmod.Wrapf(types.ErrCommissionFloorAboveCeiling,
			"max_commission_rate %s is below the commission floor %s (x/staking min_commission_rate)",
			req.Params.MaxCommissionRate, floor)
	}
	if err := k.Params.Set(ctx, req.Params); err != nil {
		return nil, err
	}
	// A lowered ceiling takes every validator above it down to it, the max rate
	// included, so x/staking's own max-rate check keeps holding the ceiling.
	if _, err := k.ClampCommissions(ctx, types.ClampReasonGovernance); err != nil {
		return nil, err
	}
	return &types.MsgUpdateParamsResponse{}, nil
}
