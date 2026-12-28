package keeper

import (
	"context"
	"errors"

	"cosmossdk.io/collections"
	sdk "github.com/cosmos/cosmos-sdk/types"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/saicon-network/saicon/chain/x/participation/types"
)

func (q queryServer) Params(ctx context.Context, req *types.QueryParamsRequest) (*types.QueryParamsResponse, error) {
	if req == nil {
		return nil, status.Error(codes.InvalidArgument, "invalid request")
	}

	params, err := q.k.Params.Get(ctx)
	if err != nil && !errors.Is(err, collections.ErrNotFound) {
		return nil, status.Error(codes.Internal, "internal error")
	}

	state, err := q.k.EpochState.Get(ctx)
	if errors.Is(err, collections.ErrNotFound) {
		// A historical query before the migration sees only the original grid.
		if h := sdk.UnwrapSDKContext(ctx).BlockHeight(); h > 1 && params.EpochLengthBlocks > 0 {
			state.LastClosedEpoch = uint64(h) / params.EpochLengthBlocks
			state.LastCloseHeight = int64(state.LastClosedEpoch * params.EpochLengthBlocks)
		}
	} else if err != nil {
		return nil, status.Error(codes.Internal, "cannot read epoch state")
	}
	return &types.QueryParamsResponse{Params: params, LastClosedEpoch: state.LastClosedEpoch, LastCloseHeight: state.LastCloseHeight}, nil
}
