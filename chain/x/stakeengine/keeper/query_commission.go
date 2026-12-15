package keeper

import (
	"context"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/saicon-network/saicon/chain/x/stakeengine/types"
)

func (q queryServer) CommissionBounds(ctx context.Context, req *types.QueryCommissionBoundsRequest) (*types.QueryCommissionBoundsResponse, error) {
	if req == nil {
		return nil, status.Error(codes.InvalidArgument, "invalid request")
	}
	floor, ceiling, err := q.k.CommissionBounds(ctx)
	if err != nil {
		return nil, status.Error(codes.Internal, err.Error())
	}
	return &types.QueryCommissionBoundsResponse{
		MinCommissionRate: floor,
		MaxCommissionRate: ceiling,
		FloorLimit:        types.CommissionFloorLimit(),
		CeilingMin:        types.CommissionCeilingMin(),
		CeilingMax:        types.CommissionCeilingMax(),
	}, nil
}
