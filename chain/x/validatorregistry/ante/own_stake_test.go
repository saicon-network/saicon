package ante_test

import (
	"context"
	"testing"
	"time"

	"cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/cosmos/cosmos-sdk/x/authz"
	banktypes "github.com/cosmos/cosmos-sdk/x/bank/types"
	slashingtypes "github.com/cosmos/cosmos-sdk/x/slashing/types"
	stakingtypes "github.com/cosmos/cosmos-sdk/x/staking/types"
	"github.com/stretchr/testify/require"
	protov2 "google.golang.org/protobuf/proto"

	vrante "github.com/saicon-network/saicon/chain/x/validatorregistry/ante"
	vrtypes "github.com/saicon-network/saicon/chain/x/validatorregistry/types"
)

// nestExec wraps inner in `depth` layers of authz.MsgExec (grantee == self is
// irrelevant to the decorator; it recurses regardless). Returns the outermost
// *authz.MsgExec.
func nestExec(grantee sdk.AccAddress, inner sdk.Msg, depth int) sdk.Msg {
	m := inner
	for i := 0; i < depth; i++ {
		e := authz.NewMsgExec(grantee, []sdk.Msg{m})
		m = &e
	}
	return m
}

// stubKeeper is the OwnStakeKeeper double: lockedVal is locked, pendingVal has
// a pending exit, exitedBonded has an effective exit and is still bonded,
// exitedUnbonding has an effective exit whose unbonding is still running.
type stubKeeper struct {
	lockedVal, pendingVal, exitedBonded, exitedUnbonding string
	lastAmount                                           *math.Int
}

func (s stubKeeper) CheckOwnStakeWithdrawal(_ context.Context, val sdk.ValAddress, amount math.Int) error {
	if s.lastAmount != nil {
		*s.lastAmount = amount
	}
	switch val.String() {
	case s.lockedVal:
		return vrtypes.ErrLockupActive
	case s.pendingVal:
		return vrtypes.ErrExitPending
	}
	return nil
}

func (s stubKeeper) ExitEffectiveAndBonded(_ context.Context, val sdk.ValAddress) (bool, error) {
	return val.String() == s.exitedBonded, nil
}

func (s stubKeeper) ExitStakeHeld(_ context.Context, val sdk.ValAddress) (bool, error) {
	return val.String() == s.exitedUnbonding, nil
}

func noopNext(ctx sdk.Context, _ sdk.Tx, _ bool) (sdk.Context, error) { return ctx, nil }

// minimal sdk.Tx wrapper around a message slice.
type msgsTx struct{ msgs []sdk.Msg }

func (t msgsTx) GetMsgs() []sdk.Msg                    { return t.msgs }
func (t msgsTx) GetMsgsV2() ([]protov2.Message, error) { return nil, nil }

func TestOwnStakeDecorator(t *testing.T) {
	valA := sdk.ValAddress([]byte("validatorAAAAAAAAAAA")) // 20 bytes
	valB := sdk.ValAddress([]byte("validatorBBBBBBBBBBB"))
	selfAccA := sdk.AccAddress(valA.Bytes()) // self-delegator of valA
	other := sdk.AccAddress([]byte("someotherdelegator00"))

	dec := vrante.NewOwnStakeDecorator(stubKeeper{lockedVal: valA.String()})
	run := func(msgs ...sdk.Msg) error {
		_, err := dec.AnteHandle(sdk.Context{}.WithBlockTime(time.Now()), msgsTx{msgs}, false, noopNext)
		return err
	}

	// self-undelegate of a LOCKED validator -> rejected with ErrLockupActive
	require.ErrorIs(t, run(&stakingtypes.MsgUndelegate{DelegatorAddress: selfAccA.String(), ValidatorAddress: valA.String()}), vrtypes.ErrLockupActive)
	// self-undelegate of an UNLOCKED validator (valB) -> ok
	require.NoError(t, run(&stakingtypes.MsgUndelegate{DelegatorAddress: sdk.AccAddress(valB.Bytes()).String(), ValidatorAddress: valB.String()}))
	// non-self (third-party delegator) undelegate from locked valA -> ok
	require.NoError(t, run(&stakingtypes.MsgUndelegate{DelegatorAddress: other.String(), ValidatorAddress: valA.String()}))
	// self-redelegate away from locked valA -> rejected with ErrLockupActive
	require.ErrorIs(t, run(&stakingtypes.MsgBeginRedelegate{DelegatorAddress: selfAccA.String(), ValidatorSrcAddress: valA.String(), ValidatorDstAddress: valB.String()}), vrtypes.ErrLockupActive)
	// non-staking msg -> ok
	require.NoError(t, run(&banktypes.MsgSend{}))
	// multi-msg tx: a benign MsgSend followed by a locked self-undelegate -> whole
	// tx rejected (the decorator must scan every msg, not just msgs[0]).
	require.ErrorIs(t, run(
		&banktypes.MsgSend{},
		&stakingtypes.MsgUndelegate{DelegatorAddress: selfAccA.String(), ValidatorAddress: valA.String()},
	), vrtypes.ErrLockupActive)
	// authz-wrapped self-undelegate of locked valA -> rejected (recursive unwrap)
	inner := &stakingtypes.MsgUndelegate{DelegatorAddress: selfAccA.String(), ValidatorAddress: valA.String()}
	exec := authz.NewMsgExec(other, []sdk.Msg{inner})
	require.ErrorIs(t, run(&exec), vrtypes.ErrLockupActive)

	// --- authz depth: fail-CLOSED regression (V-3 T5 review finding #1) ---
	// A self-undelegate of locked valA wrapped exactly at the cap (maxAuthzDepth
	// layers) is still fully unwrapped and caught by the real self-check.
	require.ErrorIs(t, run(nestExec(other, inner, 5)), vrtypes.ErrLockupActive)
	// Nested one layer BEYOND the cap must NOT slip through: the decorator can no
	// longer see the inner self-undelegate, so it must fail closed (reject),
	// not fail open (allow). This is the bypass the review proved.
	require.ErrorIs(t, run(nestExec(other, inner, 6)), vrtypes.ErrLockupActive)
	require.ErrorIs(t, run(nestExec(other, inner, 9)), vrtypes.ErrLockupActive)
	// A NON-self (third-party) undelegate wrapped beyond the cap is also rejected
	// (fail-closed is content-blind past the cap) — acceptable: no legitimate tx
	// nests authz this deep. Documents the intended over-rejection.
	deepOther := &stakingtypes.MsgUndelegate{DelegatorAddress: other.String(), ValidatorAddress: valA.String()}
	require.ErrorIs(t, run(nestExec(other, deepOther, 6)), vrtypes.ErrLockupActive)
}

// The exit lifecycle (ADR-0017): the amount reaches the keeper, a pending exit
// refuses the withdrawal, MsgUnjail is refused in T0's transactions, and the
// exited stake cannot be pulled back by cancelling its unbonding.
func TestOwnStakeDecoratorExitCases(t *testing.T) {
	valP := sdk.ValAddress([]byte("validatorPPPPPPPPPPP"))
	valE := sdk.ValAddress([]byte("validatorEEEEEEEEEEE"))
	valU := sdk.ValAddress([]byte("validatorUUUUUUUUUUU"))
	valOK := sdk.ValAddress([]byte("validatorOKOKOKOKOKO"))
	other := sdk.AccAddress([]byte("someotherdelegator00"))
	var seen math.Int
	dec := vrante.NewOwnStakeDecorator(stubKeeper{
		pendingVal: valP.String(), exitedBonded: valE.String(), exitedUnbonding: valU.String(), lastAmount: &seen,
	})
	run := func(msgs ...sdk.Msg) error {
		_, err := dec.AnteHandle(sdk.Context{}.WithBlockTime(time.Now()), msgsTx{msgs}, false, noopNext)
		return err
	}
	self := func(v sdk.ValAddress) string { return sdk.AccAddress(v.Bytes()).String() }

	require.NoError(t, run(&stakingtypes.MsgUndelegate{DelegatorAddress: self(valOK), ValidatorAddress: valOK.String(), Amount: sdk.NewInt64Coin("nscn", 42)}))
	require.Equal(t, math.NewInt(42), seen, "the withdrawn amount reaches the keeper")
	require.NoError(t, run(&stakingtypes.MsgUndelegate{DelegatorAddress: self(valOK), ValidatorAddress: valOK.String()}),
		"a message without an amount is passed as zero, not a nil Int")

	require.ErrorIs(t, run(&stakingtypes.MsgUndelegate{DelegatorAddress: self(valP), ValidatorAddress: valP.String()}), vrtypes.ErrExitPending)
	require.ErrorIs(t, run(&stakingtypes.MsgBeginRedelegate{DelegatorAddress: self(valP), ValidatorSrcAddress: valP.String(), ValidatorDstAddress: valOK.String()}), vrtypes.ErrExitPending)

	require.ErrorIs(t, run(&slashingtypes.MsgUnjail{ValidatorAddr: valE.String()}), vrtypes.ErrExitEffective)
	require.ErrorIs(t, run(&slashingtypes.MsgUnjail{ValidatorAddr: valU.String()}), vrtypes.ErrExitEffective, "out of the set, its exit's unbonding still running")
	require.NoError(t, run(&slashingtypes.MsgUnjail{ValidatorAddr: valOK.String()}))
	require.ErrorIs(t, run(nestExec(other, &slashingtypes.MsgUnjail{ValidatorAddr: valE.String()}, 2)), vrtypes.ErrExitEffective)

	require.ErrorIs(t, run(&stakingtypes.MsgCancelUnbondingDelegation{DelegatorAddress: self(valU), ValidatorAddress: valU.String()}), vrtypes.ErrExitEffective)
	require.NoError(t, run(&stakingtypes.MsgCancelUnbondingDelegation{DelegatorAddress: other.String(), ValidatorAddress: valU.String()}),
		"another delegator's cancel is not the exited stake")
	require.NoError(t, run(&stakingtypes.MsgCancelUnbondingDelegation{DelegatorAddress: self(valOK), ValidatorAddress: valOK.String()}))
}
