package keeper_test

import (
	"testing"
	"time"

	"cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"
	stakingtypes "github.com/cosmos/cosmos-sdk/x/staking/types"
	"github.com/stretchr/testify/require"

	"github.com/saicon-network/saicon/chain/x/validatorregistry/keeper"
	"github.com/saicon-network/saicon/chain/x/validatorregistry/types"
)

var ownStakeNow = time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)

// ownStakeFixture seeds one ACTIVE, unlocked registry record over a bonded
// staking validator holding 3,000 SCN of its operator's own stake.
func ownStakeFixture(t *testing.T) (*fixture, *fakeStaking, sdk.ValAddress) {
	t.Helper()
	sk := newFakeStaking()
	f := initFixtureWithStaking(t, sk)
	f.ctx = sdk.UnwrapSDKContext(f.ctx).WithBlockTime(ownStakeNow).WithBlockHeight(1000)
	val := seedValidator(t, f, "own-stake", types.Status_STATUS_ACTIVE)
	md, _, err := f.keeper.GetValidatorMetadata(f.ctx, val)
	require.NoError(t, err)
	md.LockupDurationSeconds = 0
	require.NoError(t, f.keeper.SetValidatorMetadata(f.ctx, val, md))
	sk.addValidator(t, val, 3_000, 500, true)
	return f, sk, val
}

func setExit(t *testing.T, f *fixture, val sdk.ValAddress, e *types.ValidatorExit) {
	t.Helper()
	md, _, err := f.keeper.GetValidatorMetadata(f.ctx, val)
	require.NoError(t, err)
	md.Exit = e
	require.NoError(t, f.keeper.SetValidatorMetadata(f.ctx, val, md))
}

func TestOwnStakePartialAboveMinimumAllowed(t *testing.T) {
	f, _, val := ownStakeFixture(t)
	require.NoError(t, f.keeper.CheckOwnStakeWithdrawal(f.ctx, val, math.NewInt(500*scn)))
}

func TestOwnStakeToZeroRefused(t *testing.T) {
	f, _, val := ownStakeFixture(t)
	err := f.keeper.CheckOwnStakeWithdrawal(f.ctx, val, math.NewInt(3_000*scn))
	require.ErrorIs(t, err, types.ErrExitNotPossible)
	require.ErrorContains(t, err, "MsgRequestExit")
}

func TestOwnStakeBelowRaisedMinimumRefused(t *testing.T) {
	f, sk, val := ownStakeFixture(t)
	sk.vals[string(val)].MinSelfDelegation = math.NewInt(2_500 * scn)
	require.ErrorIs(t, f.keeper.CheckOwnStakeRemaining(f.ctx, val, math.NewInt(2_400*scn)), types.ErrExitNotPossible)
	require.NoError(t, f.keeper.CheckOwnStakeRemaining(f.ctx, val, math.NewInt(2_500*scn)))
}

func TestOwnStakePendingExitRefusesEverything(t *testing.T) {
	f, _, val := ownStakeFixture(t)
	setExit(t, f, val, &types.ValidatorExit{RequestedHeight: 990, RequestedTime: ownStakeNow})
	require.ErrorIs(t, f.keeper.CheckOwnStakeWithdrawal(f.ctx, val, math.NewInt(1)), types.ErrExitPending)
}

func TestOwnStakeAfterEffectiveExitAllowed(t *testing.T) {
	f, _, val := ownStakeFixture(t)
	setExit(t, f, val, &types.ValidatorExit{RequestedHeight: 990, EffectiveHeight: 1000, EffectiveTime: ownStakeNow, UnbondedAmount: math.ZeroInt()})
	require.NoError(t, f.keeper.CheckOwnStakeRemaining(f.ctx, val, math.ZeroInt()))
}

func TestOwnStakeNoRecordOrInactiveAllowed(t *testing.T) {
	f, sk, _ := ownStakeFixture(t)
	stranger := sdk.ValAddress([]byte("stranger-validator-20"))[:20]
	sk.addValidator(t, stranger, 3_000, 0, true)
	require.NoError(t, f.keeper.CheckOwnStakeRemaining(f.ctx, stranger, math.ZeroInt()))

	gone := seedValidator(t, f, "gone", types.Status_STATUS_INACTIVE)
	sk.addValidator(t, gone, 3_000, 0, false)
	require.NoError(t, f.keeper.CheckOwnStakeRemaining(f.ctx, gone, math.ZeroInt()))
}

func TestOwnStakeExitInProgressAllowed(t *testing.T) {
	f, _, val := ownStakeFixture(t)
	setExit(t, f, val, &types.ValidatorExit{RequestedHeight: 990, RequestedTime: ownStakeNow})
	ctx := keeper.WithExitInProgress(sdk.UnwrapSDKContext(f.ctx), val)
	require.NoError(t, f.keeper.CheckOwnStakeRemaining(ctx, val, math.ZeroInt()))
	require.True(t, keeper.IsExitInProgress(ctx, val))
	other := sdk.ValAddress([]byte("other-validator-20by"))[:20]
	require.False(t, keeper.IsExitInProgress(ctx, other), "the marker names one validator only")
}

func TestOwnStakeLockedRefusedFirst(t *testing.T) {
	f, _, val := ownStakeFixture(t)
	md, _, err := f.keeper.GetValidatorMetadata(f.ctx, val)
	require.NoError(t, err)
	md.BondingStart = ownStakeNow.Add(-24 * time.Hour)
	md.LockupDurationSeconds = legacyLockup
	require.NoError(t, f.keeper.SetValidatorMetadata(f.ctx, val, md))
	err = f.keeper.CheckOwnStakeWithdrawal(f.ctx, val, math.NewInt(1))
	require.ErrorIs(t, err, types.ErrLockupActive)
}

func TestOwnStakeTokens(t *testing.T) {
	f, _, val := ownStakeFixture(t)
	got, err := f.keeper.OwnStakeTokens(f.ctx, val)
	require.NoError(t, err)
	require.Equal(t, math.NewInt(3_000*scn), got)
	none, err := f.keeper.OwnStakeTokens(f.ctx, sdk.ValAddress([]byte("nobody-validator-20b"))[:20])
	require.NoError(t, err)
	require.True(t, none.IsZero())
}

// The ante's two exit predicates: MsgUnjail is refused only while the exited
// validator is still bonded (so it can unjail to return once it has left), and
// cancel-unbonding only while the exit's unbonding is still running.
func TestExitPredicates(t *testing.T) {
	f, sk, val := ownStakeFixture(t)
	t0 := ownStakeNow.Add(-time.Minute)
	effective := &types.ValidatorExit{
		RequestedHeight: 900, RequestedTime: ownStakeNow.Add(-time.Hour),
		EffectiveHeight: 999, EffectiveTime: t0,
		UnbondedAmount: math.NewInt(3_000 * scn), UnbondingCompleteTime: t0.Add(21 * 24 * time.Hour),
		UnbondingId: 7, StakeReturnTime: t0.Add(types.ExitStakeReturnPeriod),
	}
	check := func(wantBonded, wantHeld bool) {
		t.Helper()
		b, err := f.keeper.ExitEffectiveAndBonded(f.ctx, val)
		require.NoError(t, err)
		require.Equal(t, wantBonded, b, "ExitEffectiveAndBonded")
		o, err := f.keeper.ExitStakeHeld(f.ctx, val)
		require.NoError(t, err)
		require.Equal(t, wantHeld, o, "ExitStakeHeld")
	}

	check(false, false) // no exit
	setExit(t, f, val, &types.ValidatorExit{RequestedHeight: 900, RequestedTime: ownStakeNow})
	check(false, false) // pending is not effective
	setExit(t, f, val, effective)
	check(true, true) // T0's transactions, before x/staking's EndBlock
	sk.vals[string(val)].Status = stakingtypes.Unbonding
	check(false, true) // left the set; unbonding still running
	f.ctx = sdk.UnwrapSDKContext(f.ctx).WithBlockTime(effective.UnbondingCompleteTime)
	check(false, true) // x/staking's entry has matured, but the stake is held until T0 + 50 days
	returned := *effective
	returned.StakeReturned, returned.StakeReturnedTime = true, effective.StakeReturnTime
	setExit(t, f, val, &returned)
	check(false, false) // returned

	other := sdk.ValAddress([]byte("unknown-validator-00"))
	b, err := f.keeper.ExitEffectiveAndBonded(f.ctx, other)
	require.NoError(t, err)
	require.False(t, b)
}
