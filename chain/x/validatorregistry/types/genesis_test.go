package types_test

import (
	"testing"
	"time"

	"cosmossdk.io/math"

	"github.com/cosmos/cosmos-sdk/types/bech32"
	"github.com/saicon-network/saicon/chain/x/validatorregistry/types"
	"github.com/stretchr/testify/require"
)

// withLockup is a genesis holding one well-formed validator record with the given
// lock-up duration.
func withLockup(t *testing.T, lockup int64) *types.GenesisState {
	addr, err := bech32.ConvertAndEncode("saicon", make([]byte, 20))
	require.NoError(t, err)
	gs := types.DefaultGenesis()
	gs.Validators = []types.ValidatorMetadata{{
		ValidatorAddress:      addr,
		Status:                types.Status_STATUS_BONDING,
		LockupDurationSeconds: lockup,
	}}
	return gs
}

func TestGenesisState_Validate(t *testing.T) {
	tests := []struct {
		desc     string
		genState *types.GenesisState
		valid    bool
	}{
		{
			desc:     "default is valid",
			genState: types.DefaultGenesis(),
			valid:    true,
		},
		{
			desc:     "valid genesis state",
			genState: &types.GenesisState{},
			valid:    true,
		},
		{
			desc:     "lock-up above the registration cap may predate it",
			genState: withLockup(t, types.MaxLockupDurationSeconds+1),
			valid:    true,
		},
		{
			desc:     "lock-up at the longest representable",
			genState: withLockup(t, types.MaxRepresentableLockupSeconds),
			valid:    true,
		},
		{
			desc:     "lock-up that overflows the expiry",
			genState: withLockup(t, types.MaxRepresentableLockupSeconds+1),
			valid:    false,
		},
	}
	for _, tc := range tests {
		t.Run(tc.desc, func(t *testing.T) {
			err := tc.genState.Validate()
			if tc.valid {
				require.NoError(t, err)
			} else {
				require.Error(t, err)
			}
		})
	}
}

// withExit is a genesis holding one well-formed validator record carrying the
// given exit.
func withExit(t *testing.T, exit *types.ValidatorExit) *types.GenesisState {
	gs := withLockup(t, 0)
	gs.Validators[0].Status = types.Status_STATUS_ACTIVE
	gs.Validators[0].Exit = exit
	return gs
}

func TestGenesisExitPendingValid(t *testing.T) {
	require.NoError(t, withExit(t, &types.ValidatorExit{RequestedHeight: 5, RequestedTime: time.Unix(100, 0).UTC()}).Validate())
}

func TestGenesisExitEffectiveValid(t *testing.T) {
	t0 := time.Unix(110, 0).UTC()
	held := &types.ValidatorExit{
		RequestedHeight: 5, RequestedTime: time.Unix(100, 0).UTC(),
		EffectiveHeight: 7, EffectiveTime: t0,
		UnbondedAmount: math.NewInt(2_000),
		UnbondingId:    3, StakeReturnTime: t0.Add(types.ExitStakeReturnPeriod),
	}
	require.NoError(t, withExit(t, held).Validate())
	returned := *held
	returned.StakeReturned, returned.StakeReturnedTime = true, held.StakeReturnTime
	require.NoError(t, withExit(t, &returned).Validate())
	// Nothing was held (no own stake left at T0): returned at T0.
	nothing := *held
	nothing.UnbondingId, nothing.UnbondedAmount = 0, math.ZeroInt()
	nothing.StakeReturned, nothing.StakeReturnedTime = true, t0
	require.NoError(t, withExit(t, &nothing).Validate())
}

// v0.12.0: the 50-day hold's fields are consistent in genesis.
func TestGenesisExitHoldFields(t *testing.T) {
	t0 := time.Unix(110, 0).UTC()
	base := types.ValidatorExit{
		RequestedHeight: 5, RequestedTime: time.Unix(100, 0).UTC(),
		EffectiveHeight: 7, EffectiveTime: t0, UnbondedAmount: math.NewInt(2_000),
		UnbondingId: 3, StakeReturnTime: t0.Add(types.ExitStakeReturnPeriod),
	}
	for name, mutate := range map[string]func(e *types.ValidatorExit){
		"return time before T0": func(e *types.ValidatorExit) { e.StakeReturnTime = t0.Add(-time.Second) },
		"no return time":        func(e *types.ValidatorExit) { e.StakeReturnTime = time.Time{} },
		"held with no entry":    func(e *types.ValidatorExit) { e.UnbondingId = 0 },
		"held with a returned time": func(e *types.ValidatorExit) {
			e.StakeReturnedTime = e.StakeReturnTime
		},
		"returned before its return time": func(e *types.ValidatorExit) {
			e.StakeReturned, e.StakeReturnedTime = true, e.StakeReturnTime.Add(-time.Second)
		},
		"pending with a return time": func(e *types.ValidatorExit) {
			*e = types.ValidatorExit{RequestedHeight: 5, RequestedTime: time.Unix(100, 0).UTC(), StakeReturnTime: t0}
		},
		"pending with an unbonding id": func(e *types.ValidatorExit) {
			*e = types.ValidatorExit{RequestedHeight: 5, RequestedTime: time.Unix(100, 0).UTC(), UnbondingId: 1}
		},
	} {
		e := base
		mutate(&e)
		require.Error(t, withExit(t, &e).Validate(), name)
	}
}

func TestGenesisExitEffectiveNotAfterRequest(t *testing.T) {
	err := withExit(t, &types.ValidatorExit{RequestedHeight: 5, EffectiveHeight: 5, EffectiveTime: time.Unix(110, 0).UTC()}).Validate()
	require.ErrorContains(t, err, "effective_height")
}

func TestGenesisExitEffectiveWithoutRequest(t *testing.T) {
	err := withExit(t, &types.ValidatorExit{EffectiveHeight: 7, EffectiveTime: time.Unix(110, 0).UTC()}).Validate()
	require.ErrorContains(t, err, "requested_height")
}

func TestGenesisExitPendingWithEffectiveTime(t *testing.T) {
	err := withExit(t, &types.ValidatorExit{RequestedHeight: 5, EffectiveTime: time.Unix(110, 0).UTC()}).Validate()
	require.ErrorContains(t, err, "pending")
}

func TestGenesisExitNegativeAmount(t *testing.T) {
	err := withExit(t, &types.ValidatorExit{
		RequestedHeight: 5, EffectiveHeight: 7, EffectiveTime: time.Unix(110, 0).UTC(), UnbondedAmount: math.NewInt(-1),
	}).Validate()
	require.ErrorContains(t, err, "unbonded_amount")
}
