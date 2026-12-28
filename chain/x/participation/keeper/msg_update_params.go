package keeper

import (
	"bytes"
	"context"

	errorsmod "cosmossdk.io/errors"

	"github.com/saicon-network/saicon/chain/x/participation/types"
)

func (k msgServer) UpdateParams(ctx context.Context, req *types.MsgUpdateParams) (*types.MsgUpdateParamsResponse, error) {
	authority, err := k.addressCodec.StringToBytes(req.Authority)
	if err != nil {
		return nil, errorsmod.Wrap(err, "invalid authority address")
	}

	if !bytes.Equal(k.GetAuthority(), authority) {
		expectedAuthorityStr, _ := k.addressCodec.BytesToString(k.GetAuthority())
		return nil, errorsmod.Wrapf(types.ErrInvalidSigner, "invalid authority; expected %s, got %s", expectedAuthorityStr, req.Authority)
	}

	if err := req.Params.Validate(); err != nil {
		return nil, err
	}

	old, err := k.Params.Get(ctx)
	if err != nil {
		return nil, err
	}
	if l := req.Params.EpochLengthBlocks; l != old.EpochLengthBlocks {
		if l < 10 || l > 120960 {
			return nil, errorsmod.Wrapf(types.ErrEpochLength, "expected 10 through 120960, got %d", l)
		}
		// The next window must open strictly after the previous rotation.
		// The scheduler otherwise skips a grid point to fit the window.
		if k.cadence.read == nil {
			return nil, errorsmod.Wrap(types.ErrEpochLength, "randomness parameters unavailable")
		}
		epochs, window, err := k.cadence.read(ctx)
		if err != nil {
			return nil, err
		}
		if l*uint64(epochs) <= window {
			return nil, errorsmod.Wrapf(types.ErrEpochLength, "%d blocks over %d epochs must exceed the %d-block randomness window", l, epochs, window)
		}
	}
	if err := k.Params.Set(ctx, req.Params); err != nil {
		return nil, err
	}

	return &types.MsgUpdateParamsResponse{}, nil
}
