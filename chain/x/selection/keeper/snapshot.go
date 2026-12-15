package keeper

import (
	"context"
	"strconv"

	sdk "github.com/cosmos/cosmos-sdk/types"
	stakingtypes "github.com/cosmos/cosmos-sdk/x/staking/types"

	"github.com/saicon-network/saicon/chain/x/selection/types"
)

// takeSnapshot fixes a round's inputs (S11 design R3): the pool, its ranks,
// the ranking seats and the tickets with their weights. It runs in the block
// x/randomness opens the round's window, before any output of the round is on
// chain, so nothing done once an output is public changes the inputs.
//
// The pool is the bonded validators that are ACTIVE, compliant, without an
// exit, and at or above the WARP threshold, after the entity caps (R1).
func (k Keeper) takeSnapshot(ctx context.Context, params types.Params, round uint64) error {
	e, err := k.loadEnv(ctx)
	if err != nil {
		return err
	}
	var (
		entries []types.Entry
		iterErr error
	)
	err = k.staking.IterateBondedValidatorsByPower(ctx, func(_ int64, vi stakingtypes.ValidatorI) bool {
		v, ok := vi.(stakingtypes.Validator)
		if !ok {
			iterErr = errNotAValidator
			return true
		}
		op, err := sdk.ValAddressFromBech32(v.GetOperator())
		if err != nil {
			iterErr = err
			return true
		}
		p, _, reason, err := k.profileOf(ctx, e, op, v)
		if err != nil {
			iterErr = err
			return true
		}
		if reason == "" && p.Warp.LT(e.warpThreshold) {
			reason = types.ReasonWarpBelowThreshold
		}
		entries = append(entries, types.Entry{Profile: p, Excluded: reason})
		return false
	})
	if err != nil {
		return err
	}
	if iterErr != nil {
		return iterErr
	}

	candidates := types.BuildPool(entries, e.maxActiveSeats, e.entityCap)
	pool := types.Pool(candidates)
	ranking, tickets := types.BuildTickets(pool, params.RankingSeats)
	snap := types.Snapshot{
		Round:        round,
		Height:       sdk.UnwrapSDKContext(ctx).BlockHeight(),
		Candidates:   candidates,
		Ranking:      ranking,
		Tickets:      tickets,
		LotterySeats: params.LotterySeats,
	}
	if err := k.Snapshot.Set(ctx, snap); err != nil {
		return err
	}
	sdk.UnwrapSDKContext(ctx).EventManager().EmitEvent(sdk.NewEvent(
		types.EventTypeSnapshot,
		sdk.NewAttribute(types.AttributeKeyRound, strconv.FormatUint(round, 10)),
		sdk.NewAttribute(types.AttributeKeyPool, strconv.Itoa(len(pool))),
		sdk.NewAttribute(types.AttributeKeyTickets, strconv.Itoa(len(tickets))),
	))
	return nil
}
