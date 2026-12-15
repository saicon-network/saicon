package app

import (
	"context"
	"testing"

	"cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/cosmos/cosmos-sdk/x/auth/ante"
	authtypes "github.com/cosmos/cosmos-sdk/x/auth/types"
	"github.com/stretchr/testify/require"
)

type stubAccountKeeper struct{ ante.AccountKeeper }
type stubBankKeeper struct{ authtypes.BankKeeper }
type stubOwnStakeKeeper struct{}

func (stubOwnStakeKeeper) CheckOwnStakeWithdrawal(context.Context, sdk.ValAddress, math.Int) error {
	return nil
}
func (stubOwnStakeKeeper) ExitEffectiveAndBonded(context.Context, sdk.ValAddress) (bool, error) {
	return false, nil
}
func (stubOwnStakeKeeper) ExitStakeHeld(context.Context, sdk.ValAddress) (bool, error) {
	return false, nil
}

// A chain whose ante handler silently lacks the stake caps would accept any
// staking message; building it must fail instead.
func TestNewAnteHandlerRefusesAMissingCapsKeeper(t *testing.T) {
	_, err := NewAnteHandler(HandlerOptions{
		HandlerOptions: ante.HandlerOptions{AccountKeeper: stubAccountKeeper{}, BankKeeper: stubBankKeeper{}},
		OwnStakeKeeper: stubOwnStakeKeeper{},
	})
	require.ErrorContains(t, err, "stake caps keeper is required")
}
