package keeper_test

import (
	"context"
	"errors"
	"strconv"
	"testing"
	"time"

	"cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/cosmos/cosmos-sdk/types/query"
	"github.com/stretchr/testify/require"

	"github.com/saicon-network/saicon/chain/x/validatorregistry/keeper"
	"github.com/saicon-network/saicon/chain/x/validatorregistry/types"
)

// The 50-day return of an exit's own stake (ADR-0017, v0.12.0) against the
// fakeStaking double: the hold at T0, the release at T0 + 50 days, the re-key
// after a zero-height restart, the hold invariant and the HeldExits query. The
// app tests (app/exit_stake_test.go) run the same path on x/staking itself.

// heldFixture builds four bonded validators (1,000, 1,000, 9,000 and 9,000 SCN
// of own stake) and applies the exits of the first two at the same boundary
// (2,000 of 20,000 is under the one-third limit), with the hold taken.
func heldFixture(t *testing.T) (*fixture, *fakeStaking, []sdk.ValAddress) {
	t.Helper()
	f, sk, vals := exitsFixture(t, 1_000, 1_000, 9_000, 9_000)
	pend(t, f, vals[0], boundary-2)
	pend(t, f, vals[1], boundary-1)
	require.NoError(t, f.keeper.ProcessExits(f.ctx, boundary))
	require.NoError(t, sk.hookErr)
	require.Empty(t, deferrals(f))
	for _, v := range vals[:2] {
		require.True(t, exitOf(t, f, v).StakeHeld())
	}
	return f, sk, vals
}

func at(f *fixture, tm time.Time) {
	f.ctx = sdk.UnwrapSDKContext(f.ctx).WithBlockTime(tm).WithBlockHeight(sdk.UnwrapSDKContext(f.ctx).BlockHeight() + 1).
		WithEventManager(sdk.NewEventManager())
}

func eventsOf(f *fixture, typ string) []map[string]string {
	var out []map[string]string
	for _, e := range sdk.UnwrapSDKContext(f.ctx).EventManager().Events() {
		if e.Type != typ {
			continue
		}
		m := map[string]string{}
		for _, a := range e.Attributes {
			m[a.Key] = a.Value
		}
		out = append(out, m)
	}
	return out
}

func TestTheExitHoldsItsOwnUnbondingAtT0(t *testing.T) {
	f, sk, vals := heldFixture(t)
	e := exitOf(t, f, vals[0])
	require.True(t, e.IsEffective())
	require.True(t, e.StakeHeld())
	require.NotZero(t, e.UnbondingId)
	require.True(t, e.StakeReturnTime.Equal(t0Time.Add(types.ExitStakeReturnPeriod)), "T0 + 50 days")
	require.Equal(t, 50*24*time.Hour, types.ExitStakeReturnPeriod)

	ubd := sk.ubds[string(vals[0])]
	require.Len(t, ubd.Entries, 1)
	require.Equal(t, e.UnbondingId, ubd.Entries[0].UnbondingId)
	require.True(t, ubd.Entries[0].OnHold(), "x/staking will not pay it out when it matures")
	require.Equal(t, int64(1), ubd.Entries[0].UnbondingOnHoldRefCount, "held once")

	eff := eventsOf(f, types.EventTypeExitEffective)
	require.Len(t, eff, 2)
	require.Equal(t, vals[0].String(), eff[0][types.AttributeKeyValidator])
	require.Equal(t, e.StakeReturnTime.UTC().Format(time.RFC3339Nano), eff[0][types.AttributeKeyStakeReturnTime])
	require.Equal(t, strconv.FormatUint(e.UnbondingId, 10), eff[0][types.AttributeKeyUnbondingID])

	// Each exit holds its own entry; the two ids differ.
	require.NotEqual(t, e.UnbondingId, exitOf(t, f, vals[1]).UnbondingId)

	held, err := f.keeper.ExitStakeHeld(f.ctx, vals[0])
	require.NoError(t, err)
	require.True(t, held)
}

// x/staking only logs an error from AfterUnbondingInitiated; an exit whose
// stake was not put on hold is not applied.
func TestAnExitWhoseHoldFailedIsNotApplied(t *testing.T) {
	f, sk, vals := exitsFixture(t, 3_000, 3_000)
	sk.afterUnbonding = func(context.Context, uint64) error { return errors.New("hook failed") }
	pend(t, f, vals[0], boundary-1)
	require.NoError(t, f.keeper.ProcessExits(f.ctx, boundary))
	require.True(t, exitOf(t, f, vals[0]).IsPending(), "stays pending")
	require.Equal(t, types.ExitDeferredError, deferrals(f)[vals[0].String()])
}

// Only the exit's own entry is held: an undelegation of the operator outside an
// exit, and one of another delegator under the marker, pass through.
func TestOnlyTheExitsOwnEntryIsHeld(t *testing.T) {
	f, sk, vals := exitsFixture(t, 3_000, 3_000)
	op := sdk.AccAddress(vals[0].Bytes())

	// The operator's ordinary undelegation: no marker.
	_, _, err := sk.Undelegate(f.ctx, op, vals[0], math.LegacyNewDec(scn))
	require.NoError(t, err)
	require.NoError(t, sk.hookErr)
	require.False(t, sk.ubds[string(vals[0])].Entries[0].OnHold())

	// Another delegator's undelegation under vals[1]'s marker.
	other := sdk.AccAddress(vals[0].Bytes())
	marked := keeper.WithExitInProgress(sdk.UnwrapSDKContext(f.ctx), vals[1])
	sk.own[string(vals[1])] = math.LegacyNewDec(3_000 * scn)
	_, _, err = sk.Undelegate(marked, other, vals[1], math.LegacyNewDec(scn))
	require.NoError(t, err)
	require.NoError(t, sk.hookErr)
	require.False(t, sk.ubds[string(vals[1])].Entries[0].OnHold())
	require.Nil(t, exitOf(t, f, vals[1]), "no exit is recorded")
}

func TestTheStakeComesBackAtTheReturnTimeAndNotBefore(t *testing.T) {
	f, sk, vals := heldFixture(t)
	e := exitOf(t, f, vals[0])
	amount := e.UnbondedAmount
	require.Equal(t, math.NewInt(1_000*scn), amount)

	for _, day := range []int{20, 21, 22, 49} {
		at(f, t0Time.Add(time.Duration(day)*24*time.Hour))
		require.NoError(t, f.keeper.ReturnExitStakes(f.ctx))
		require.True(t, exitOf(t, f, vals[0]).StakeHeld(), "day %d: still held", day)
		_, paid := sk.paid[string(vals[0])]
		require.False(t, paid, "day %d: nothing paid", day)
		_, broken := f.keeper.ExitStakeHoldInvariant(f.ctx)
		require.False(t, broken, "day %d", day)
	}
	// One nanosecond before the return time: still held.
	at(f, e.StakeReturnTime.Add(-time.Nanosecond))
	require.NoError(t, f.keeper.ReturnExitStakes(f.ctx))
	require.True(t, exitOf(t, f, vals[0]).StakeHeld())

	at(f, e.StakeReturnTime)
	require.NoError(t, f.keeper.ReturnExitStakes(f.ctx))
	got := exitOf(t, f, vals[0])
	require.True(t, got.StakeReturned)
	require.True(t, got.StakeReturnedTime.Equal(e.StakeReturnTime))
	require.Equal(t, amount, sk.paid[string(vals[0])], "exactly the unbonded stake")
	require.Empty(t, sk.ubds[string(vals[0])].Entries)
	ev := eventsOf(f, types.EventTypeExitStakeReturned)
	require.Len(t, ev, 2, "both exits of the same boundary come back in the same block")
	byVal := map[string]map[string]string{}
	for _, m := range ev {
		byVal[m[types.AttributeKeyValidator]] = m
	}
	require.Equal(t, amount.String(), byVal[vals[0].String()][types.AttributeKeyAmount])
	require.Equal(t, amount.String(), byVal[vals[1].String()][types.AttributeKeyAmount])

	// The record stays (returned) until the validator really returns.
	require.NotNil(t, got)
	held, err := f.keeper.ExitStakeHeld(f.ctx, vals[0])
	require.NoError(t, err)
	require.False(t, held)

	// Idempotent: the next block pays nothing more.
	at(f, e.StakeReturnTime.Add(time.Second))
	require.NoError(t, f.keeper.ReturnExitStakes(f.ctx))
	require.Equal(t, amount, sk.paid[string(vals[0])])
	require.Empty(t, eventsOf(f, types.EventTypeExitStakeReturned))
}

// After a zero-height export and import x/staking has the entries with their
// id and hold count but not the id index: the release indexes the entry again
// under a fresh id.
func TestTheReturnSurvivesALostIndex(t *testing.T) {
	f, sk, vals := heldFixture(t)
	e := exitOf(t, f, vals[0])
	delete(sk.index, e.UnbondingId)

	at(f, t0Time.Add(30*24*time.Hour))
	_, broken := f.keeper.ExitStakeHoldInvariant(f.ctx)
	require.False(t, broken, "the hold is on the entry, not on the index")

	at(f, e.StakeReturnTime)
	require.NoError(t, f.keeper.ReturnExitStakes(f.ctx))
	got := exitOf(t, f, vals[0])
	require.True(t, got.StakeReturned)
	require.NotEqual(t, e.UnbondingId, got.UnbondingId, "re-keyed")
	require.Equal(t, e.UnbondedAmount, sk.paid[string(vals[0])])
}

// The id counter does not survive either, so after a restart the id may name
// someone else's entry; the release must not touch that one.
func TestTheReturnSurvivesAReusedID(t *testing.T) {
	f, sk, vals := heldFixture(t)
	e0, e1 := exitOf(t, f, vals[0]), exitOf(t, f, vals[1])
	sk.index[e0.UnbondingId] = string(vals[1]) // the index now points elsewhere

	at(f, e0.StakeReturnTime)
	require.NoError(t, f.keeper.ReturnExitStakes(f.ctx))
	require.True(t, exitOf(t, f, vals[0]).StakeReturned)
	require.Equal(t, e0.UnbondedAmount, sk.paid[string(vals[0])])
	require.Equal(t, e1.UnbondedAmount, sk.paid[string(vals[1])], "the other exit is paid once, on its own entry")
}

// If governance raised the unbonding period past 50 days, the stake comes back
// when the entry matures.
func TestTheReturnWaitsForAnImmatureEntry(t *testing.T) {
	f, sk, vals := exitsFixture(t, 3_000, 3_000)
	sk.completion = t0Time.Add(60 * 24 * time.Hour)
	pend(t, f, vals[0], boundary-1)
	require.NoError(t, f.keeper.ProcessExits(f.ctx, boundary))
	e := exitOf(t, f, vals[0])

	at(f, e.StakeReturnTime)
	require.NoError(t, f.keeper.ReturnExitStakes(f.ctx))
	require.True(t, exitOf(t, f, vals[0]).StakeHeld(), "not mature: still held")
	_, broken := f.keeper.ExitStakeHoldInvariant(f.ctx)
	require.False(t, broken)

	at(f, sk.completion)
	require.NoError(t, f.keeper.ReturnExitStakes(f.ctx))
	require.True(t, exitOf(t, f, vals[0]).StakeReturned)
	require.Equal(t, e.UnbondedAmount, sk.paid[string(vals[0])])
}

func TestTheHoldInvariant(t *testing.T) {
	f, sk, vals := heldFixture(t)
	e := exitOf(t, f, vals[0])
	at(f, t0Time.Add(10*24*time.Hour))
	_, broken := f.keeper.ExitStakeHoldInvariant(f.ctx)
	require.False(t, broken)

	// The hold lifted before the return time (a path the ante does not see).
	sk.ubds[string(vals[0])].Entries[0].UnbondingOnHoldRefCount = 0
	msg, broken := f.keeper.ExitStakeHoldInvariant(f.ctx)
	require.True(t, broken)
	require.Contains(t, msg, vals[0].String())

	// Reported, not halted.
	require.NotPanics(t, func() { f.keeper.CheckExitStakeHolds(f.ctx) })
	require.Len(t, eventsOf(f, types.EventTypeExitHoldBroken), 1)

	// The entry gone altogether: at the return time the chain records the
	// return with nothing paid and stops looking.
	sk.ubds[string(vals[0])].Entries = nil
	delete(sk.index, e.UnbondingId)
	at(f, e.StakeReturnTime)
	require.NoError(t, f.keeper.ReturnExitStakes(f.ctx))
	require.True(t, exitOf(t, f, vals[0]).StakeReturned)
	_, paid := sk.paid[string(vals[0])]
	require.False(t, paid)
	_, broken = f.keeper.ExitStakeHoldInvariant(f.ctx)
	require.False(t, broken, "due exits are not checked")

	// A return recorded before its return time is a break.
	md, _, err := f.keeper.GetValidatorMetadata(f.ctx, vals[1])
	require.NoError(t, err)
	md.Exit.StakeReturned, md.Exit.StakeReturnedTime = true, md.Exit.StakeReturnTime.Add(-time.Hour)
	setExitRaw(t, f, vals[1], md)
	_, broken = f.keeper.ExitStakeHoldInvariant(f.ctx)
	require.True(t, broken)
}

func setExitRaw(t *testing.T, f *fixture, val sdk.ValAddress, md types.ValidatorMetadata) {
	t.Helper()
	require.NoError(t, f.keeper.SetValidatorMetadata(f.ctx, val, md))
}

func TestHeldExitsQuery(t *testing.T) {
	f, _, vals := exitsFixture(t, 3_000, 3_000, 3_000, 3_000)
	qs := keeper.NewQueryServerImpl(f.keeper)
	later := t0Time.Add(time.Hour)
	mk := func(t0 time.Time, returned bool) *types.ValidatorExit {
		e := &types.ValidatorExit{RequestedHeight: 5, RequestedTime: t0Time.Add(-time.Hour),
			EffectiveHeight: 6, EffectiveTime: t0, UnbondedAmount: math.NewInt(1), UnbondingCompleteTime: t0,
			UnbondingId: 9, StakeReturnTime: t0.Add(types.ExitStakeReturnPeriod)}
		if returned {
			e.StakeReturned, e.StakeReturnedTime = true, e.StakeReturnTime
		}
		return e
	}
	setExit(t, f, vals[0], mk(later, false))
	setExit(t, f, vals[1], mk(t0Time, false))
	setExit(t, f, vals[2], mk(t0Time, true)) // returned: not listed
	pend(t, f, vals[3], 7)                   // pending: not listed

	resp, err := qs.HeldExits(f.ctx, &types.QueryHeldExitsRequest{})
	require.NoError(t, err)
	require.Len(t, resp.Validators, 2)
	require.True(t, resp.Validators[0].Exit.StakeReturnTime.Before(resp.Validators[1].Exit.StakeReturnTime), "by return time")
	require.Equal(t, sdk.AccAddress(vals[1]).String(), resp.Validators[0].ValidatorAddress)

	page, err := qs.HeldExits(f.ctx, &types.QueryHeldExitsRequest{Pagination: &query.PageRequest{Limit: 1, CountTotal: true}})
	require.NoError(t, err)
	require.Len(t, page.Validators, 1)
	require.Equal(t, uint64(2), page.Pagination.Total)
	require.NotEmpty(t, page.Pagination.NextKey)
	next, err := qs.HeldExits(f.ctx, &types.QueryHeldExitsRequest{Pagination: &query.PageRequest{Key: page.Pagination.NextKey, Limit: 1}})
	require.NoError(t, err)
	require.Len(t, next.Validators, 1)
	require.Equal(t, sdk.AccAddress(vals[0]).String(), next.Validators[0].ValidatorAddress)
	require.Empty(t, next.Pagination.NextKey)

	off, err := qs.HeldExits(f.ctx, &types.QueryHeldExitsRequest{Pagination: &query.PageRequest{Offset: 1, Limit: 5}})
	require.NoError(t, err)
	require.Len(t, off.Validators, 1)

	_, err = qs.HeldExits(f.ctx, nil)
	require.Error(t, err)
}

// While the exit's own stake is held its operator cannot delegate to the
// validator on any path (BeforeDelegationCreated): that is how a cancellation of
// the held entry is refused through gov, group, the ICA host or authz too.
func TestTheOperatorCannotDelegateBackWhileHeld(t *testing.T) {
	f, _, vals := heldFixture(t)
	h := f.keeper.Hooks()
	op := sdk.AccAddress(vals[0].Bytes())
	require.ErrorIs(t, h.BeforeDelegationCreated(f.ctx, op, vals[0]), types.ErrExitEffective)
	// Anyone else may; and the operator may delegate elsewhere.
	require.NoError(t, h.BeforeDelegationCreated(f.ctx, sdk.AccAddress(vals[2].Bytes()), vals[0]))
	require.NoError(t, h.BeforeDelegationCreated(f.ctx, op, vals[2]))

	// Once the stake is back, the operator may delegate again (to return).
	at(f, exitOf(t, f, vals[0]).StakeReturnTime)
	require.NoError(t, f.keeper.ReturnExitStakes(f.ctx))
	require.NoError(t, h.BeforeDelegationCreated(f.ctx, op, vals[0]))
}
