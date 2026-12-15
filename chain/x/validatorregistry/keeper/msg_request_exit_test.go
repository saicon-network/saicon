package keeper_test

import (
	"testing"
	"time"

	"cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"

	"github.com/saicon-network/saicon/chain/x/validatorregistry/keeper"
	"github.com/saicon-network/saicon/chain/x/validatorregistry/types"
)

func requestExit(t *testing.T, f *fixture, val sdk.ValAddress) (*types.MsgRequestExitResponse, error) {
	t.Helper()
	op, err := f.addressCodec.BytesToString(val.Bytes())
	require.NoError(t, err)
	return keeper.NewMsgServerImpl(f.keeper).RequestExit(f.ctx, &types.MsgRequestExit{Operator: op})
}

func TestRequestExitAcceptedForActive(t *testing.T) {
	f, _, val := ownStakeFixture(t)
	resp, err := requestExit(t, f, val)
	require.NoError(t, err)
	require.Equal(t, int64(1000), resp.RequestedHeight)

	md, _, err := f.keeper.GetValidatorMetadata(f.ctx, val)
	require.NoError(t, err)
	require.True(t, md.Exit.IsPending())
	require.Equal(t, int64(1000), md.Exit.RequestedHeight)
	require.True(t, md.Exit.RequestedTime.Equal(ownStakeNow))
	require.Equal(t, types.Status_STATUS_ACTIVE, md.Status, "the status does not change until the boundary")

	var seen bool
	for _, e := range sdk.UnwrapSDKContext(f.ctx).EventManager().Events() {
		if e.Type == types.EventTypeExitRequested {
			seen = true
		}
	}
	require.True(t, seen, "validator_exit_requested must be emitted")
}

func TestRequestExitAcceptedOutsideTheSet(t *testing.T) {
	for _, st := range []types.Status{types.Status_STATUS_JAILED, types.Status_STATUS_UNBONDING, types.Status_STATUS_QUARANTINED} {
		t.Run(st.HumanString(), func(t *testing.T) {
			f, sk, val := ownStakeFixture(t)
			md, _, err := f.keeper.GetValidatorMetadata(f.ctx, val)
			require.NoError(t, err)
			md.Status = st
			require.NoError(t, f.keeper.SetValidatorMetadata(f.ctx, val, md))
			sk.vals[string(val)].Status = 2 // Unbonding: out of the set
			_, err = requestExit(t, f, val)
			require.NoError(t, err)
		})
	}
}

func TestRequestExitRefusals(t *testing.T) {
	t.Run("no record", func(t *testing.T) {
		f, sk, _ := ownStakeFixture(t)
		stranger := sdk.ValAddress([]byte("stranger-validator-20"))[:20]
		sk.addValidator(t, stranger, 3_000, 0, true)
		_, err := requestExit(t, f, stranger)
		require.ErrorIs(t, err, types.ErrValidatorNotFound)
	})
	t.Run("inactive", func(t *testing.T) {
		f, _, val := ownStakeFixture(t)
		md, _, _ := f.keeper.GetValidatorMetadata(f.ctx, val)
		md.Status = types.Status_STATUS_INACTIVE
		require.NoError(t, f.keeper.SetValidatorMetadata(f.ctx, val, md))
		_, err := requestExit(t, f, val)
		require.ErrorIs(t, err, types.ErrExitNotPossible)
	})
	t.Run("no staking validator", func(t *testing.T) {
		f, sk, val := ownStakeFixture(t)
		delete(sk.vals, string(val))
		_, err := requestExit(t, f, val)
		require.ErrorIs(t, err, types.ErrExitNotPossible)
	})
	t.Run("no own stake", func(t *testing.T) {
		f, sk, val := ownStakeFixture(t)
		delete(sk.own, string(val))
		_, err := requestExit(t, f, val)
		require.ErrorIs(t, err, types.ErrExitNotPossible)
	})
	t.Run("locked", func(t *testing.T) {
		f, _, val := ownStakeFixture(t)
		md, _, _ := f.keeper.GetValidatorMetadata(f.ctx, val)
		md.BondingStart = ownStakeNow.Add(-24 * time.Hour)
		md.LockupDurationSeconds = legacyLockup
		require.NoError(t, f.keeper.SetValidatorMetadata(f.ctx, val, md))
		_, err := requestExit(t, f, val)
		require.ErrorIs(t, err, types.ErrLockupActive)
		require.ErrorContains(t, err, ownStakeNow.Add(-24*time.Hour).Add(60*24*time.Hour).Format(time.RFC3339))
	})
	t.Run("already pending", func(t *testing.T) {
		f, _, val := ownStakeFixture(t)
		_, err := requestExit(t, f, val)
		require.NoError(t, err)
		_, err = requestExit(t, f, val)
		require.ErrorIs(t, err, types.ErrExitPending)
	})
	t.Run("unbonding entries full", func(t *testing.T) {
		f, sk, val := ownStakeFixture(t)
		sk.maxEntries[string(val)] = true
		_, err := requestExit(t, f, val)
		require.ErrorIs(t, err, types.ErrExitNotPossible)
	})
}

// An exit that took effect and was cleared on a later return to the set does not
// block a new request.
func TestRequestExitAfterAReturn(t *testing.T) {
	f, _, val := ownStakeFixture(t)
	setExit(t, f, val, nil)
	_, err := requestExit(t, f, val)
	require.NoError(t, err)
	// And an effective exit still on the record (validator not back) is refused.
	setExit(t, f, val, &types.ValidatorExit{RequestedHeight: 5, EffectiveHeight: 7, EffectiveTime: ownStakeNow, UnbondedAmount: math.ZeroInt()})
	_, err = requestExit(t, f, val)
	require.ErrorIs(t, err, types.ErrExitEffective)
}
