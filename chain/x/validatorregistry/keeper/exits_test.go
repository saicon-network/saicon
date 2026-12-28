package keeper_test

import (
	"context"
	"errors"
	"math/rand"
	"testing"
	"time"

	"cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"
	stakingtypes "github.com/cosmos/cosmos-sdk/x/staking/types"
	"github.com/stretchr/testify/require"

	"github.com/saicon-network/saicon/chain/x/validatorregistry/types"
)

// boundary is the epoch boundary the fixture's exits are due at; t0 is the
// first block after it, in whose BeginBlock x/stakeengine has them carried out.
const (
	boundary = int64(1000)
	t0       = boundary + 1
)

// t0Time is T0's block time.
var t0Time = time.Date(2026, 11, 21, 0, 0, 0, 0, time.UTC)

// exitsFixture builds a registry over fakeStaking with one ACTIVE, unlocked
// record per entry of ownSCN, each over a bonded validator holding that much own
// stake (no other delegators). The context sits on T0.
func exitsFixture(t *testing.T, ownSCN ...int64) (*fixture, *fakeStaking, []sdk.ValAddress) {
	t.Helper()
	sk := newFakeStaking()
	f := initFixtureWithStaking(t, sk)
	f.ctx = sdk.UnwrapSDKContext(f.ctx).WithBlockTime(t0Time).WithBlockHeight(t0)
	vals := make([]sdk.ValAddress, len(ownSCN))
	for i, own := range ownSCN {
		vals[i] = seedValidator(t, f, "exit-"+string(rune('a'+i)), types.Status_STATUS_ACTIVE)
		md, _, err := f.keeper.GetValidatorMetadata(f.ctx, vals[i])
		require.NoError(t, err)
		md.LockupDurationSeconds = 0
		require.NoError(t, f.keeper.SetValidatorMetadata(f.ctx, vals[i], md))
		sk.addValidator(t, vals[i], own, 0, true)
	}
	return f, sk, vals
}

func pend(t *testing.T, f *fixture, val sdk.ValAddress, at int64) {
	t.Helper()
	setExit(t, f, val, &types.ValidatorExit{RequestedHeight: at, RequestedTime: t0Time.Add(-time.Minute)})
}

func exitOf(t *testing.T, f *fixture, val sdk.ValAddress) *types.ValidatorExit {
	t.Helper()
	md, found, err := f.keeper.GetValidatorMetadata(f.ctx, val)
	require.NoError(t, err)
	require.True(t, found)
	return md.Exit
}

func deferrals(f *fixture) map[string]string {
	out := map[string]string{}
	for _, e := range sdk.UnwrapSDKContext(f.ctx).EventManager().Events() {
		if e.Type != types.EventTypeExitDeferred {
			continue
		}
		var v, r string
		for _, a := range e.Attributes {
			switch a.Key {
			case types.AttributeKeyValidator:
				v = a.Value
			case types.AttributeKeyReason:
				r = a.Value
			}
		}
		out[v] = r
	}
	return out
}

func TestProcessExitsAppliesARequestFromBeforeTheBoundary(t *testing.T) {
	f, sk, vals := exitsFixture(t, 3_000, 3_000, 3_000, 3_000)
	pend(t, f, vals[0], boundary-1)
	require.NoError(t, f.keeper.ProcessExits(f.ctx, boundary))

	e := exitOf(t, f, vals[0])
	require.True(t, e.IsEffective())
	require.Equal(t, t0, e.EffectiveHeight, "T0 is the first block after the boundary")
	require.True(t, e.EffectiveTime.Equal(t0Time), "and its time")
	require.Equal(t, math.NewInt(3_000*scn), e.UnbondedAmount)
	require.True(t, e.UnbondingCompleteTime.Equal(sk.completion))
	require.Equal(t, []string{vals[0].String()}, sk.undelegated)
	require.True(t, sk.vals[string(vals[0])].Jailed, "x/staking jails it out of the set")

	var effective bool
	for _, ev := range sdk.UnwrapSDKContext(f.ctx).EventManager().Events() {
		effective = effective || ev.Type == types.EventTypeExitEffective
	}
	require.True(t, effective)
}

func TestProcessExitsLeavesARequestFromTheBoundaryBlockPending(t *testing.T) {
	f, sk, vals := exitsFixture(t, 3_000, 3_000, 3_000, 3_000)
	pend(t, f, vals[0], boundary)
	require.NoError(t, f.keeper.ProcessExits(f.ctx, boundary))
	require.True(t, exitOf(t, f, vals[0]).IsPending())
	require.Empty(t, sk.undelegated)
}

func TestProcessExitsNeverTakesTheLastBondedValidator(t *testing.T) {
	f, sk, vals := exitsFixture(t, 3_000)
	pend(t, f, vals[0], boundary-1)
	require.NoError(t, f.keeper.ProcessExits(f.ctx, boundary))
	require.True(t, exitOf(t, f, vals[0]).IsPending())
	require.Empty(t, sk.undelegated)
	require.Equal(t, types.ExitDeferredLastValidator, deferrals(f)[vals[0].String()])
}

func TestProcessExitsPowerLimit(t *testing.T) {
	// 4,000 of 9,000 is ≥ ⅓: it goes alone (first of the boundary), the next waits.
	f, sk, vals := exitsFixture(t, 4_000, 1_000, 4_000)
	pend(t, f, vals[0], boundary-2)
	pend(t, f, vals[1], boundary-1)
	require.NoError(t, f.keeper.ProcessExits(f.ctx, boundary))
	require.True(t, exitOf(t, f, vals[0]).IsEffective(), "the first exit of a boundary always goes")
	require.True(t, exitOf(t, f, vals[1]).IsPending())
	require.Equal(t, types.ExitDeferredPowerLimit, deferrals(f)[vals[1].String()])

	// Next boundary: x/staking has removed the first; the second goes.
	sk.vals[string(vals[0])].Status = stakingtypes.Unbonding
	f.ctx = sdk.UnwrapSDKContext(f.ctx).WithBlockHeight(boundary + 101).WithEventManager(sdk.NewEventManager())
	require.NoError(t, f.keeper.ProcessExits(f.ctx, boundary+100))
	require.Equal(t, boundary+101, exitOf(t, f, vals[1]).EffectiveHeight)
	require.Equal(t, []string{vals[0].String(), vals[1].String()}, sk.undelegated)
}

func TestProcessExitsSmallExitsUnderAThirdAllGo(t *testing.T) {
	f, _, vals := exitsFixture(t, 1_000, 1_000, 1_000, 7_000)
	for i := 0; i < 3; i++ {
		pend(t, f, vals[i], boundary-1)
	}
	// 3 · 2,000 = 6,000 < 10,000 for the first two; 3 · 3,000 = 9,000 < 10,000 for the third.
	require.NoError(t, f.keeper.ProcessExits(f.ctx, boundary))
	for i := 0; i < 3; i++ {
		require.True(t, exitOf(t, f, vals[i]).IsEffective(), "exit %d", i)
	}
}

func TestProcessExitsProcessesInRequestOrder(t *testing.T) {
	f, _, vals := exitsFixture(t, 4_000, 4_000, 1_000)
	pend(t, f, vals[1], boundary-5) // earlier request
	pend(t, f, vals[0], boundary-1)
	require.NoError(t, f.keeper.ProcessExits(f.ctx, boundary))
	require.True(t, exitOf(t, f, vals[1]).IsEffective())
	require.True(t, exitOf(t, f, vals[0]).IsPending())
}

func TestProcessExitsOutsideTheSetHasNoLimit(t *testing.T) {
	f, sk, vals := exitsFixture(t, 3_000, 3_000, 3_000)
	// Two validators already out of the set (a downtime jail), one bonded left.
	for i := 0; i < 2; i++ {
		sk.vals[string(vals[i])].Status = stakingtypes.Unbonding
		sk.vals[string(vals[i])].Jailed = true
		md, _, _ := f.keeper.GetValidatorMetadata(f.ctx, vals[i])
		md.Status = types.Status_STATUS_UNBONDING
		require.NoError(t, f.keeper.SetValidatorMetadata(f.ctx, vals[i], md))
		pend(t, f, vals[i], boundary-1)
	}
	require.NoError(t, f.keeper.ProcessExits(f.ctx, boundary))
	for i := 0; i < 2; i++ {
		e := exitOf(t, f, vals[i])
		require.True(t, e.IsEffective(), "exit %d", i)
		require.Equal(t, math.NewInt(3_000*scn), e.UnbondedAmount)
	}
}

func TestProcessExitsWritesT0WhenTheUndelegationRemovesTheValidator(t *testing.T) {
	f, sk, vals := exitsFixture(t, 3_000, 3_000)
	sk.vals[string(vals[0])].Status = stakingtypes.Unbonded
	sk.onUndelegate = func(ctx context.Context, val sdk.ValAddress) {
		require.NoError(t, f.keeper.CompleteExit(ctx, val)) // AfterValidatorRemoved
	}
	md, _, _ := f.keeper.GetValidatorMetadata(f.ctx, vals[0])
	md.Status = types.Status_STATUS_UNBONDING
	require.NoError(t, f.keeper.SetValidatorMetadata(f.ctx, vals[0], md))
	pend(t, f, vals[0], boundary-1)

	require.NoError(t, f.keeper.ProcessExits(f.ctx, boundary))
	got, _, err := f.keeper.GetValidatorMetadata(f.ctx, vals[0])
	require.NoError(t, err)
	require.Equal(t, types.Status_STATUS_INACTIVE, got.Status, "the removal's status change is not overwritten")
	require.True(t, got.Exit.IsEffective())
	require.Equal(t, t0, got.Exit.EffectiveHeight)
}

func TestProcessExitsWithNoOwnStakeLeft(t *testing.T) {
	f, sk, vals := exitsFixture(t, 3_000, 3_000)
	delete(sk.own, string(vals[0]))
	pend(t, f, vals[0], boundary-1)
	require.NoError(t, f.keeper.ProcessExits(f.ctx, boundary))
	e := exitOf(t, f, vals[0])
	require.True(t, e.IsEffective())
	require.True(t, e.UnbondedAmount.IsZero())
	require.True(t, e.UnbondingCompleteTime.IsZero())
	require.Empty(t, sk.undelegated)
	// Nothing to hold: recorded as returned at T0, so nothing waits 50 days.
	require.Zero(t, e.UnbondingId)
	require.True(t, e.StakeReturned)
	require.True(t, e.StakeReturnedTime.Equal(t0Time))
	require.True(t, e.StakeReturnTime.Equal(t0Time.Add(types.ExitStakeReturnPeriod)))
}

func TestProcessExitsAnErrorLeavesItPending(t *testing.T) {
	f, sk, vals := exitsFixture(t, 3_000, 3_000)
	sk.undelegateErr = errors.New("boom")
	pend(t, f, vals[0], boundary-1)
	require.NoError(t, f.keeper.ProcessExits(f.ctx, boundary))
	require.True(t, exitOf(t, f, vals[0]).IsPending())
	require.Equal(t, types.ExitDeferredError, deferrals(f)[vals[0].String()])
}

func TestEnforceEffectiveExitsReJailsAnUnjailedExitedValidator(t *testing.T) {
	f, sk, vals := exitsFixture(t, 3_000, 3_000, 3_000)
	for _, v := range vals {
		setExit(t, f, v, &types.ValidatorExit{RequestedHeight: 990, EffectiveHeight: boundary - 1, EffectiveTime: t0Time, UnbondedAmount: math.ZeroInt()})
	}
	// vals[0]: bonded and unjailed — the bypass. vals[1]: bonded, still jailed.
	// vals[2]: out of the set.
	sk.vals[string(vals[1])].Jailed = true
	sk.vals[string(vals[2])].Status = stakingtypes.Unbonding

	require.NoError(t, f.keeper.EnforceEffectiveExits(f.ctx))
	require.Equal(t, []string{vals[0].String()}, sk.jailed)
	var enforced int
	for _, e := range sdk.UnwrapSDKContext(f.ctx).EventManager().Events() {
		if e.Type == types.EventTypeExitEnforced {
			enforced++
		}
	}
	require.Equal(t, 1, enforced)
}

func TestAfterValidatorBondedClearsAnEffectiveExitOnly(t *testing.T) {
	f, _, vals := exitsFixture(t, 3_000, 3_000, 3_000)
	for _, v := range vals {
		md, _, _ := f.keeper.GetValidatorMetadata(f.ctx, v)
		md.Status = types.Status_STATUS_UNBONDING
		md.PreUnbondingStatus = types.Status_STATUS_ACTIVE
		require.NoError(t, f.keeper.SetValidatorMetadata(f.ctx, v, md))
	}
	returned := &types.ValidatorExit{RequestedHeight: 990, EffectiveHeight: 995, EffectiveTime: t0Time,
		UnbondedAmount: math.ZeroInt(), UnbondingId: 4, StakeReturnTime: t0Time.Add(types.ExitStakeReturnPeriod),
		StakeReturned: true, StakeReturnedTime: t0Time.Add(types.ExitStakeReturnPeriod)}
	setExit(t, f, vals[0], returned)
	pend(t, f, vals[1], 990)
	held := *returned
	held.StakeReturned, held.StakeReturnedTime = false, time.Time{}
	setExit(t, f, vals[2], &held)

	for _, v := range vals {
		require.NoError(t, f.keeper.Hooks().AfterValidatorBonded(f.ctx, nil, v))
	}
	require.Nil(t, exitOf(t, f, vals[0]), "a real return clears the exit")
	require.Equal(t, types.Status_STATUS_ACTIVE, regStatusOf(t, f, vals[0]), "and activates it")
	require.True(t, exitOf(t, f, vals[1]).IsPending(), "a pending exit still stands")
	// v0.12.0: a validator bonding while its exit's own stake is held is neither
	// cleared nor activated; EnforceEffectiveExits jails it again.
	require.True(t, exitOf(t, f, vals[2]).StakeHeld(), "the held exit stands")
	require.Equal(t, types.Status_STATUS_UNBONDING, regStatusOf(t, f, vals[2]), "and is not activated")
}

func regStatusOf(t *testing.T, f *fixture, val sdk.ValAddress) types.Status {
	t.Helper()
	md, found, err := f.keeper.GetValidatorMetadata(f.ctx, val)
	require.NoError(t, err)
	require.True(t, found)
	return md.Status
}

func TestPendingExitsInProcessingOrder(t *testing.T) {
	f, _, vals := exitsFixture(t, 1_000, 1_000, 1_000, 1_000)
	pend(t, f, vals[2], 10)
	pend(t, f, vals[0], 20)
	pend(t, f, vals[1], 10)
	setExit(t, f, vals[3], &types.ValidatorExit{RequestedHeight: 5, EffectiveHeight: 7, EffectiveTime: t0Time, UnbondedAmount: math.ZeroInt()})

	got, err := f.keeper.PendingExits(f.ctx)
	require.NoError(t, err)
	require.Len(t, got, 3)
	first, second := vals[1], vals[2]
	if string(vals[2]) < string(vals[1]) {
		first, second = vals[2], vals[1]
	}
	addr := func(v sdk.ValAddress) string { s, _ := f.addressCodec.BytesToString(v); return s }
	require.Equal(t, []string{addr(first), addr(second), addr(vals[0])},
		[]string{got[0].ValidatorAddress, got[1].ValidatorAddress, got[2].ValidatorAddress})
}

// A zero-height export restarts the chain near height 1. A pending exit's
// request height is rebased with the other heights, so the exit applies at the
// first boundary of the restarted chain instead of waiting for the old height.
func TestAZeroHeightRestartRebasesAPendingExit(t *testing.T) {
	f, _, vals := exitsFixture(t, 3_000, 3_000, 3_000, 3_000)
	pend(t, f, vals[0], 12_000_000)
	exported, err := f.keeper.ExportGenesis(f.ctx)
	require.NoError(t, err)

	g, _, _ := exitsFixture(t, 3_000, 3_000, 3_000, 3_000) // same addresses, fresh store
	g.ctx = sdk.UnwrapSDKContext(g.ctx).WithBlockHeight(1)
	require.NoError(t, g.keeper.InitGenesis(g.ctx, *exported))
	require.Equal(t, int64(1), exitOf(t, g, vals[0]).RequestedHeight, "rebased to the restart height")

	g.ctx = sdk.UnwrapSDKContext(g.ctx).WithBlockHeight(101)
	require.NoError(t, g.keeper.ProcessExits(g.ctx, 100))
	require.True(t, exitOf(t, g, vals[0]).IsEffective(), "applied at the first boundary after the restart")
	again, err := g.keeper.ExportGenesis(g.ctx)
	require.NoError(t, err)
	require.NoError(t, again.Validate(), "the re-export is a valid genesis")
}

type exitMirror map[string]int64

func (m exitMirror) ConsensusPowers(context.Context) (map[string]int64, error) { return m, nil }

func TestExitPowerRules(t *testing.T) {
	for _, tc := range []struct {
		name   string
		powers []int64
		jailed int
		want   []bool
	}{
		{"no seats before and after first powered exit", []int64{0, 40, 0, 30, 30}, -1, []bool{true, true, true, false, false}},
		{"last seat before two unseated", []int64{100, 0, 0}, -1, []bool{false, true, true}},
		{"earlier jail excluded", []int64{10, 20, 50, 100}, 3, []bool{true, false, false}},
		{"below third", []int64{10, 20, 70}, -1, []bool{true, true, false}},
		{"exact third", []int64{10, 20, 60}, -1, []bool{true, false, false}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stakes := make([]int64, len(tc.powers))
			for i := range stakes {
				stakes[i] = 3000
			}
			f, sk, v := exitsFixture(t, stakes...)
			m := exitMirror{}
			for i, p := range tc.powers {
				if p > 0 {
					m[string(v[i])] = p
				}
				if i == tc.jailed {
					sk.vals[string(v[i])].Jailed = true
					continue
				}
				pend(t, f, v[i], int64(i+1))
			}
			f.keeper = f.keeper.WithConsensusSet(m)
			require.NoError(t, f.keeper.ProcessExits(f.ctx, boundary))
			for i, w := range tc.want {
				require.Equal(t, w, exitOf(t, f, v[i]).IsEffective(), "validator %d", i)
			}
		})
	}
}

func TestStockExitPower(t *testing.T) {
	r := rand.New(rand.NewSource(20261228))
	for trial := 0; trial < 100; trial++ {
		stakes := make([]int64, 2+r.Intn(8))
		for i := range stakes {
			stakes[i] = 2000 + r.Int63n(100000)
		}
		run := func(mirror bool) []bool {
			f, _, v := exitsFixture(t, stakes...)
			m := exitMirror{}
			for i, s := range stakes {
				pend(t, f, v[i], int64(i+1))
				if mirror {
					m[string(v[i])] = s * 100
				}
			}
			f.keeper = f.keeper.WithConsensusSet(m)
			require.NoError(t, f.keeper.ProcessExits(f.ctx, boundary))
			var result []bool
			for _, a := range v {
				result = append(result, exitOf(t, f, a).IsEffective())
			}
			return result
		}
		require.Equal(t, run(false), run(true))
	}
	// The final nscn clears the strict token limit but truncates in power.
	for _, mirror := range []bool{true, false} {
		f, sk, v := exitsFixture(t, 3000, 3000, 12000)
		sk.vals[string(v[2])].Tokens = sk.vals[string(v[2])].Tokens.AddRaw(1)
		if mirror {
			f.keeper = f.keeper.WithConsensusSet(exitMirror{string(v[0]): 300000, string(v[1]): 300000, string(v[2]): 1200000})
		}
		pend(t, f, v[0], 1)
		pend(t, f, v[1], 2)
		require.NoError(t, f.keeper.ProcessExits(f.ctx, boundary))
		require.Equal(t, mirror, exitOf(t, f, v[1]).IsPending())
	}
}
