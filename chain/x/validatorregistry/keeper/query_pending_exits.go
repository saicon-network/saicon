package keeper

import (
	"bytes"
	"context"
	"encoding/binary"

	"github.com/cosmos/cosmos-sdk/types/query"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/saicon-network/saicon/chain/x/validatorregistry/types"
)

// PendingExits lists the records whose exit is requested and not yet effective,
// in the order the next epoch boundary processes them: by request height, then
// by operator address. The page key is the next record's position in that order
// (8-byte big-endian request height, then the address bytes); offset paging also
// works.
func (q queryServer) PendingExits(ctx context.Context, req *types.QueryPendingExitsRequest) (*types.QueryPendingExitsResponse, error) {
	if req == nil {
		return nil, status.Error(codes.InvalidArgument, "invalid request")
	}
	all, err := q.k.pendingExits(ctx)
	if err != nil {
		return nil, status.Error(codes.Internal, "internal error")
	}
	page := req.Pagination
	if page == nil {
		page = &query.PageRequest{}
	}
	if len(page.Key) > 0 && page.Offset > 0 {
		return nil, status.Error(codes.InvalidArgument, "pagination: use either key or offset, not both")
	}
	limit := page.Limit
	if limit == 0 {
		limit = query.DefaultLimit
	}

	start := 0
	if len(page.Key) > 0 {
		for start < len(all) && bytes.Compare(pendingExitKey(all[start]), page.Key) < 0 {
			start++
		}
	} else if page.Offset < uint64(len(all)) {
		start = int(page.Offset)
	} else {
		start = len(all)
	}
	end := start + int(min(limit, uint64(len(all)-start)))

	resp := &types.QueryPendingExitsResponse{Pagination: &query.PageResponse{}}
	for _, p := range all[start:end] {
		resp.Validators = append(resp.Validators, p.md)
	}
	if end < len(all) {
		resp.Pagination.NextKey = pendingExitKey(all[end])
	}
	if page.CountTotal {
		resp.Pagination.Total = uint64(len(all))
	}
	return resp, nil
}

func pendingExitKey(p pendingExit) []byte {
	key := binary.BigEndian.AppendUint64(nil, uint64(p.md.Exit.RequestedHeight))
	return append(key, p.addr...)
}
