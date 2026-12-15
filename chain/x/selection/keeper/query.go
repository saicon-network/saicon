package keeper

import (
	"bytes"
	"context"
	"errors"
	"sort"

	"cosmossdk.io/collections"
	"cosmossdk.io/math"
	cmtprotocrypto "github.com/cometbft/cometbft/proto/tendermint/crypto"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/saicon-network/saicon/chain/x/selection/types"
)

var _ types.QueryServer = queryServer{}

// NewQueryServerImpl returns an implementation of the module's Query service.
func NewQueryServerImpl(k Keeper) types.QueryServer {
	return queryServer{k}
}

type queryServer struct {
	k Keeper
}

// Params answers Query/Params.
func (q queryServer) Params(ctx context.Context, req *types.QueryParamsRequest) (*types.QueryParamsResponse, error) {
	if req == nil {
		return nil, status.Error(codes.InvalidArgument, "invalid request")
	}
	params, err := q.k.Params.Get(ctx)
	if err != nil {
		return nil, status.Error(codes.Internal, err.Error())
	}
	return &types.QueryParamsResponse{Params: params}, nil
}

// ActiveSet answers Query/ActiveSet from the mirror: every validator CometBFT
// holds, with its seat kind, VP, power and whether it has signed since it
// entered; in stock mode, x/staking's bonded validators the change cap still
// keeps out.
func (q queryServer) ActiveSet(ctx context.Context, req *types.QueryActiveSetRequest) (*types.QueryActiveSetResponse, error) {
	if req == nil {
		return nil, status.Error(codes.InvalidArgument, "invalid request")
	}
	state, err := q.k.State.Get(ctx)
	if err != nil {
		return nil, status.Error(codes.Internal, err.Error())
	}
	res := &types.QueryActiveSetResponse{
		Mode:               state.Mode,
		ModeReason:         state.ModeReason,
		LastRotationHeight: state.LastRotationHeight,
		LastRotationRound:  state.LastRotationRound,
	}
	type row struct {
		op []byte
		e  types.ActiveSetEntry
	}
	var rows []row
	err = q.k.ledger.Mirror.Walk(ctx, nil, func(key []byte, cv types.ConsensusValidator) (bool, error) {
		var pk cmtprotocrypto.PublicKey
		if err := pk.Unmarshal(cv.PubKey); err != nil {
			return true, err
		}
		cons, err := consAddress(pk)
		if err != nil {
			return true, err
		}
		unwatched, err := q.k.ledger.Unwatched.Has(ctx, cons)
		if err != nil {
			return true, err
		}
		e := types.ActiveSetEntry{
			OperatorAddress:  cv.OperatorAddress,
			ConsensusAddress: cons.String(),
			Kind:             types.SeatKind_SEAT_KIND_STOCK,
			Vp:               math.ZeroInt(),
			Power:            cv.Power,
			Signed:           !unwatched,
		}
		if state.Mode == types.Mode_MODE_SELECTED {
			seat, err := q.k.Seats.Get(ctx, key)
			if err != nil && !errors.Is(err, collections.ErrNotFound) {
				return true, err
			}
			if err == nil {
				e.Kind, e.Vp = seat.Kind, seat.Vp
			}
		}
		res.TotalPower += cv.Power
		rows = append(rows, row{append([]byte(nil), key...), e})
		return false, nil
	})
	if err != nil {
		return nil, status.Error(codes.Internal, err.Error())
	}
	sort.SliceStable(rows, func(i, j int) bool {
		if rows[i].e.Power != rows[j].e.Power {
			return rows[i].e.Power > rows[j].e.Power
		}
		return bytes.Compare(rows[i].op, rows[j].op) < 0
	})
	for _, r := range rows {
		res.Validators = append(res.Validators, r.e)
	}
	if state.Mode == types.Mode_MODE_STOCK {
		held := map[string]bool{}
		for _, r := range rows {
			held[string(r.op)] = true
		}
		stock, err := q.k.ledger.stockSet(ctx)
		if err != nil {
			return nil, status.Error(codes.Internal, err.Error())
		}
		for _, m := range stock {
			if !held[string(m.operator)] {
				res.Pending = append(res.Pending, m.operator.String())
			}
		}
	}
	return res, nil
}

// Rotation answers Query/Rotation.
func (q queryServer) Rotation(ctx context.Context, req *types.QueryRotationRequest) (*types.QueryRotationResponse, error) {
	if req == nil {
		return nil, status.Error(codes.InvalidArgument, "invalid request")
	}
	r, err := q.k.Rotations.Get(ctx, req.Round)
	if errors.Is(err, collections.ErrNotFound) {
		return nil, status.Errorf(codes.NotFound, "no rotation record for round %d", req.Round)
	}
	if err != nil {
		return nil, status.Error(codes.Internal, err.Error())
	}
	return &types.QueryRotationResponse{Rotation: r}, nil
}

// LatestRotation answers Query/LatestRotation.
func (q queryServer) LatestRotation(ctx context.Context, req *types.QueryLatestRotationRequest) (*types.QueryLatestRotationResponse, error) {
	if req == nil {
		return nil, status.Error(codes.InvalidArgument, "invalid request")
	}
	it, err := q.k.Rotations.Iterate(ctx, new(collections.Range[uint64]).Descending())
	if err != nil {
		return nil, status.Error(codes.Internal, err.Error())
	}
	defer func() { _ = it.Close() }()
	if !it.Valid() {
		return &types.QueryLatestRotationResponse{}, nil
	}
	r, err := it.Value()
	if err != nil {
		return nil, status.Error(codes.Internal, err.Error())
	}
	return &types.QueryLatestRotationResponse{Rotation: &r}, nil
}
