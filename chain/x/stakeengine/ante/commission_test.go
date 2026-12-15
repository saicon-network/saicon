package ante_test

import (
	"context"
	"testing"

	"cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"
	stakingtypes "github.com/cosmos/cosmos-sdk/x/staking/types"
	"github.com/stretchr/testify/require"

	seante "github.com/saicon-network/saicon/chain/x/stakeengine/ante"
	"github.com/saicon-network/saicon/chain/x/stakeengine/types"
)

// fakeCommission applies the real predicates to a fixed ceiling, as
// Keeper.CheckCommissionMsg does, and counts the messages it was shown.
type fakeCommission struct {
	ceiling math.LegacyDec
	seen    int
	err     error // returned for every message, when set
}

func (f *fakeCommission) CheckCommissionMsg(_ context.Context, msg sdk.Msg) error {
	f.seen++
	if f.err != nil {
		return f.err
	}
	switch m := msg.(type) {
	case *stakingtypes.MsgCreateValidator:
		if err := types.CheckCommissionRate(m.Commission.Rate, f.ceiling); err != nil {
			return err
		}
		return types.CheckCommissionMaxRate(m.Commission.MaxRate, f.ceiling)
	case *stakingtypes.MsgEditValidator:
		if m.CommissionRate == nil {
			return nil
		}
		return types.CheckCommissionRate(*m.CommissionRate, f.ceiling)
	case *stakingtypes.MsgUpdateParams:
		return types.CheckCommissionFloor(m.Params.MinCommissionRate, f.ceiling)
	}
	return nil
}

func newCommission() *fakeCommission {
	return &fakeCommission{ceiling: math.LegacyNewDecWithPrec(20, 2)}
}

func runCommissionAt(k *fakeCommission, height int64, msgs ...sdk.Msg) error {
	_, err := seante.NewCommissionDecorator(k).AnteHandle(sdk.Context{}.WithBlockHeight(height), msgsTx{msgs}, false, noopNext)
	return err
}

func runCommission(k *fakeCommission, msgs ...sdk.Msg) error { return runCommissionAt(k, 1, msgs...) }

func editRate(v sdk.ValAddress, rate string) sdk.Msg {
	r := math.LegacyMustNewDecFromStr(rate)
	return stakingtypes.NewMsgEditValidator(v.String(), stakingtypes.Description{Moniker: "v"}, &r, nil)
}

func createWith(v sdk.ValAddress, rate, maxRate string) sdk.Msg {
	return &stakingtypes.MsgCreateValidator{
		ValidatorAddress: v.String(),
		Value:            coin(2_000),
		Commission: stakingtypes.NewCommissionRates(math.LegacyMustNewDecFromStr(rate),
			math.LegacyMustNewDecFromStr(maxRate), math.LegacyNewDecWithPrec(1, 2)),
	}
}

func TestCommission_CreateAndEditAgainstTheCeiling(t *testing.T) {
	require.NoError(t, runCommission(newCommission(), createWith(valAddr(1), "0.20", "0.20")), "at the ceiling")
	require.ErrorIs(t, runCommission(newCommission(), createWith(valAddr(1), "0.21", "0.25")), types.ErrCommissionAboveCeiling)
	require.ErrorIs(t, runCommission(newCommission(), createWith(valAddr(1), "0.10", "0.21")), types.ErrMaxCommissionAboveCeiling)

	require.NoError(t, runCommission(newCommission(), editRate(valAddr(1), "0.20")))
	require.ErrorIs(t, runCommission(newCommission(), editRate(valAddr(1), "0.200000000000000001")), types.ErrCommissionAboveCeiling)
	desc := stakingtypes.NewMsgEditValidator(valAddr(1).String(), stakingtypes.Description{Moniker: "renamed"}, nil, nil)
	require.NoError(t, runCommission(newCommission(), desc), "an edit that leaves the rate alone")
}

// The floor's own bounds on an x/staking MsgUpdateParams. Only the gov account
// signs one, so in a transaction it can only arrive inside authz.MsgExec.
func TestCommission_FloorThroughAuthz(t *testing.T) {
	params := stakingtypes.DefaultParams()
	params.MinCommissionRate = math.LegacyNewDecWithPrec(16, 2)
	update := &stakingtypes.MsgUpdateParams{Authority: accAddr(7).String(), Params: params}
	require.ErrorIs(t, runCommission(newCommission(), nestExec(update, 1)), types.ErrCommissionFloorOutOfBounds)
	params.MinCommissionRate = math.LegacyNewDecWithPrec(5, 2)
	require.NoError(t, runCommission(newCommission(), nestExec(&stakingtypes.MsgUpdateParams{Authority: accAddr(7).String(), Params: params}, 1)))
}

// authz.MsgExec is unwrapped to the depth of the other decorators, and past it
// the decorator fails closed, even for a message it would pass.
func TestCommission_AuthzNestingFailsClosed(t *testing.T) {
	require.ErrorIs(t, runCommission(newCommission(), nestExec(editRate(valAddr(1), "0.30"), 5)), types.ErrCommissionAboveCeiling,
		"five layers deep is still unwrapped and checked")
	require.NoError(t, runCommission(newCommission(), nestExec(editRate(valAddr(1), "0.10"), 5)))
	require.ErrorIs(t, runCommission(newCommission(), nestExec(editRate(valAddr(1), "0.10"), 6)), types.ErrAuthzTooDeep)
}

// Every message of the transaction is checked, not only the first.
func TestCommission_EveryMessageIsChecked(t *testing.T) {
	k := newCommission()
	err := runCommission(k, delegate(accAddr(2), valAddr(1), 1), editRate(valAddr(1), "0.10"), editRate(valAddr(2), "0.30"))
	require.ErrorIs(t, err, types.ErrCommissionAboveCeiling)
	require.Equal(t, 3, k.seen)
}

// Gentxs run at height 0, before x/stakeengine's params exist; InitGenesis clamps
// what they declared instead.
func TestCommission_GentxsAtHeightZeroAreNotChecked(t *testing.T) {
	k := newCommission()
	k.err = types.ErrCommissionAboveCeiling
	require.NoError(t, runCommissionAt(k, 0, createWith(valAddr(5), "0.50", "1")))
	require.Zero(t, k.seen)
	require.ErrorIs(t, runCommissionAt(k, 1, createWith(valAddr(5), "0.10", "0.20")), types.ErrCommissionAboveCeiling)
}
