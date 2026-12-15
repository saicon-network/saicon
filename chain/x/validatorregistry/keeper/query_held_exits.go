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

// HeldExits lists the records whose exit has taken effect and whose operator's
// own stake is held until its return time (T0 + 50 days, v0.12.0), in the order
// it comes back: by return time, then by operator address. Each record's exit
// carries the return time, the unbonding entry holding the stake and whether it
// has been returned. The page key is the next record's position in that order
// (8-byte big-endian return time in Unix nanoseconds, then the address bytes);
// offset paging also works.
func (q queryServer) HeldExits(ctx context.Context, req *types.QueryHeldExitsRequest) (*types.QueryHeldExitsResponse, error) {
	if req == nil {
		return nil, status.Error(codes.InvalidArgument, "invalid request")
	}
	all, err := q.k.heldExits(ctx)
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
		for start < len(all) && bytes.Compare(heldExitKey(all[start]), page.Key) < 0 {
			start++
		}
	} else if page.Offset < uint64(len(all)) {
		start = int(page.Offset)
	} else {
		start = len(all)
	}
	end := start + int(min(limit, uint64(len(all)-start)))

	resp := &types.QueryHeldExitsResponse{Pagination: &query.PageResponse{}}
	for _, h := range all[start:end] {
		resp.Validators = append(resp.Validators, h.md)
	}
	if end < len(all) {
		resp.Pagination.NextKey = heldExitKey(all[end])
	}
	if page.CountTotal {
		resp.Pagination.Total = uint64(len(all))
	}
	return resp, nil
}

// heldExitKey orders by return time first. A return time is never before T0, so
// it is after the Unix epoch and its nanoseconds are positive.
func heldExitKey(h heldExit) []byte {
	key := binary.BigEndian.AppendUint64(nil, uint64(h.md.Exit.StakeReturnTime.UnixNano()))
	return append(key, h.addr...)
}
