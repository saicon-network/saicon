package keeper_test

import (
	"testing"
	"time"

	"cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/cosmos/cosmos-sdk/types/query"
	"github.com/stretchr/testify/require"

	"github.com/saicon-network/saicon/chain/x/validatorregistry/keeper"
	"github.com/saicon-network/saicon/chain/x/validatorregistry/types"
)

// The pending-exits query lists the exits the next boundary will process, in
// that order, and pages through them.
func TestQueryPendingExits(t *testing.T) {
	f := initFixture(t)
	qs := keeper.NewQueryServerImpl(f.keeper)
	now := time.Date(2026, 11, 20, 0, 0, 0, 0, time.UTC)

	late := seedValidator(t, f, "pe-late", types.Status_STATUS_ACTIVE)
	early := seedValidator(t, f, "pe-early", types.Status_STATUS_ACTIVE)
	done := seedValidator(t, f, "pe-done", types.Status_STATUS_UNBONDING)
	seedValidator(t, f, "pe-none", types.Status_STATUS_ACTIVE)
	setExit(t, f, late, &types.ValidatorExit{RequestedHeight: 20, RequestedTime: now})
	setExit(t, f, early, &types.ValidatorExit{RequestedHeight: 10, RequestedTime: now})
	setExit(t, f, done, &types.ValidatorExit{RequestedHeight: 5, RequestedTime: now,
		EffectiveHeight: 6, EffectiveTime: now, UnbondedAmount: math.NewInt(1), UnbondingCompleteTime: now})

	resp, err := qs.PendingExits(f.ctx, &types.QueryPendingExitsRequest{})
	require.NoError(t, err)
	require.Len(t, resp.Validators, 2)
	require.Equal(t, int64(10), resp.Validators[0].Exit.RequestedHeight)
	require.Equal(t, int64(20), resp.Validators[1].Exit.RequestedHeight)
	require.Equal(t, sdk.AccAddress(early).String(), resp.Validators[0].ValidatorAddress)

	page, err := qs.PendingExits(f.ctx, &types.QueryPendingExitsRequest{Pagination: &query.PageRequest{Limit: 1, CountTotal: true}})
	require.NoError(t, err)
	require.Len(t, page.Validators, 1)
	require.Equal(t, int64(10), page.Validators[0].Exit.RequestedHeight)
	require.NotEmpty(t, page.Pagination.NextKey)
	require.Equal(t, uint64(2), page.Pagination.Total)

	next, err := qs.PendingExits(f.ctx, &types.QueryPendingExitsRequest{Pagination: &query.PageRequest{Key: page.Pagination.NextKey, Limit: 1}})
	require.NoError(t, err)
	require.Len(t, next.Validators, 1)
	require.Equal(t, int64(20), next.Validators[0].Exit.RequestedHeight)
	require.Empty(t, next.Pagination.NextKey)

	off, err := qs.PendingExits(f.ctx, &types.QueryPendingExitsRequest{Pagination: &query.PageRequest{Offset: 1, Limit: 5}})
	require.NoError(t, err)
	require.Len(t, off.Validators, 1)
	require.Equal(t, int64(20), off.Validators[0].Exit.RequestedHeight)

	_, err = qs.PendingExits(f.ctx, nil)
	require.Error(t, err)
}

// The Validator query carries the exit record.
func TestQueryValidatorCarriesTheExit(t *testing.T) {
	f := initFixture(t)
	qs := keeper.NewQueryServerImpl(f.keeper)
	v := seedValidator(t, f, "q-exit", types.Status_STATUS_ACTIVE)
	setExit(t, f, v, &types.ValidatorExit{RequestedHeight: 7, RequestedTime: time.Unix(0, 0).UTC()})
	resp, err := qs.Validator(f.ctx, &types.QueryValidatorRequest{ValidatorAddress: v.String()})
	require.NoError(t, err)
	require.Equal(t, int64(7), resp.Validator.Exit.GetRequestedHeight())
}
