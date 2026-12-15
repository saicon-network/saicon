package ante

import (
	"bytes"
	"context"

	errorsmod "cosmossdk.io/errors"
	"cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/cosmos/cosmos-sdk/x/authz"
	slashingtypes "github.com/cosmos/cosmos-sdk/x/slashing/types"
	stakingtypes "github.com/cosmos/cosmos-sdk/x/staking/types"

	"github.com/saicon-network/saicon/chain/x/validatorregistry/types"
)

// OwnStakeKeeper is the minimal validatorregistry surface the decorator needs.
type OwnStakeKeeper interface {
	CheckOwnStakeWithdrawal(ctx context.Context, val sdk.ValAddress, amount math.Int) error
	ExitEffectiveAndBonded(ctx context.Context, val sdk.ValAddress) (bool, error)
	ExitStakeHeld(ctx context.Context, val sdk.ValAddress) (bool, error)
}

// OwnStakeDecorator guards a validator operator's own stake (ADR-0012, ADR-0017):
//
//   - MsgUndelegate / MsgBeginRedelegate of the operator's own stake is refused
//     while it is locked, while an exit is pending, and when it would take the
//     validator out of the set at once (a validator leaves through
//     MsgRequestExit, at the epoch boundary);
//   - MsgUnjail is refused while an effective exit's validator is still bonded,
//     in T0's transactions, so the exit cannot be undone in place, and until the
//     exit's own stake is returned (T0 + 50 days, v0.12.0);
//   - the operator's MsgCancelUnbondingDelegation is refused until then too, so
//     the held stake cannot be pulled back.
//
// It recurses into authz.MsgExec so wrapping cannot bypass the checks.
type OwnStakeDecorator struct{ k OwnStakeKeeper }

func NewOwnStakeDecorator(k OwnStakeKeeper) OwnStakeDecorator { return OwnStakeDecorator{k: k} }

func (d OwnStakeDecorator) AnteHandle(ctx sdk.Context, tx sdk.Tx, simulate bool, next sdk.AnteHandler) (sdk.Context, error) {
	if err := d.check(ctx, tx.GetMsgs(), 0); err != nil {
		return ctx, err
	}
	return next(ctx, tx, simulate)
}

const maxAuthzDepth = 5 // bounded recursion for nested authz.MsgExec

func (d OwnStakeDecorator) check(ctx sdk.Context, msgs []sdk.Msg, depth int) error {
	for _, m := range msgs {
		switch msg := m.(type) {
		case *stakingtypes.MsgUndelegate:
			if err := d.withdrawal(ctx, msg.DelegatorAddress, msg.ValidatorAddress, msg.Amount); err != nil {
				return err
			}
		case *stakingtypes.MsgBeginRedelegate:
			if err := d.withdrawal(ctx, msg.DelegatorAddress, msg.ValidatorSrcAddress, msg.Amount); err != nil {
				return err
			}
		case *slashingtypes.MsgUnjail:
			val, err := sdk.ValAddressFromBech32(msg.ValidatorAddr)
			if err != nil {
				continue // malformed address: let the slashing msg server reject it
			}
			// Refused until the exit's own stake is returned, bonded or not: a
			// return before then would undo the exit, and the record that
			// releases the held stake would be cleared with it (no cancellation
			// after T0, ADR-0017; the 50-day return, v0.12.0).
			exited, err := d.k.ExitEffectiveAndBonded(ctx, val)
			if err == nil && !exited {
				exited, err = d.k.ExitStakeHeld(ctx, val)
			}
			if err != nil {
				return err
			}
			if exited {
				return errorsmod.Wrapf(types.ErrExitEffective,
					"validator %s has left the set; it can return with a new self-delegation once its own stake is returned, 50 days after its exit", val.String())
			}
		case *stakingtypes.MsgCancelUnbondingDelegation:
			val, ok := ownStake(msg.DelegatorAddress, msg.ValidatorAddress)
			if !ok {
				continue
			}
			held, err := d.k.ExitStakeHeld(ctx, val)
			if err != nil {
				return err
			}
			if held {
				return errorsmod.Wrapf(types.ErrExitEffective,
					"validator %s's own stake is held after its exit until 50 days after it, and cannot be delegated back", val.String())
			}
		case *authz.MsgExec:
			if depth >= maxAuthzDepth {
				// Fail CLOSED: we refuse to unwrap authz.MsgExec nested beyond the
				// cap, so we cannot prove the inner messages are not a guarded
				// own-stake action. Rejecting is safe — no legitimate tx nests authz
				// this deep; a `continue` here would fail OPEN and let a
				// deeply-wrapped self-undelegate bypass the lock-up and the exit.
				return errorsmod.Wrapf(types.ErrLockupActive,
					"authz.MsgExec nested beyond depth %d; cannot verify own-stake rules", maxAuthzDepth)
			}
			inner, err := msg.GetMessages()
			if err != nil {
				return err
			}
			if err := d.check(ctx, inner, depth+1); err != nil {
				return err
			}
		}
	}
	return nil
}

// withdrawal applies the keeper's own-stake rule when (delegator == validator).
func (d OwnStakeDecorator) withdrawal(ctx sdk.Context, delegator, validator string, coin sdk.Coin) error {
	val, ok := ownStake(delegator, validator)
	if !ok {
		return nil
	}
	amount := coin.Amount
	if amount.IsNil() {
		amount = math.ZeroInt() // malformed amount: x/staking rejects the message itself
	}
	return d.k.CheckOwnStakeWithdrawal(ctx, val, amount)
}

// ownStake returns the validator when delegator is its own operator account.
// Malformed addresses return false: the module's msg server rejects them.
func ownStake(delegator, validator string) (sdk.ValAddress, bool) {
	acc, err := sdk.AccAddressFromBech32(delegator)
	if err != nil {
		return nil, false
	}
	val, err := sdk.ValAddressFromBech32(validator)
	if err != nil {
		return nil, false
	}
	return val, bytes.Equal(acc.Bytes(), val.Bytes())
}
