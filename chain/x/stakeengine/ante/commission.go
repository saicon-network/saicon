package ante

import (
	"context"

	errorsmod "cosmossdk.io/errors"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/cosmos/cosmos-sdk/x/authz"

	"github.com/saicon-network/saicon/chain/x/stakeengine/types"
)

// CommissionKeeper is the stakeengine surface the commission decorator reads.
type CommissionKeeper interface {
	CheckCommissionMsg(ctx context.Context, msg sdk.Msg) error
}

// CommissionDecorator applies the commission bounds (S11, v0.12.0) to a
// transaction's MsgCreateValidator, MsgEditValidator and x/staking
// MsgUpdateParams, with Keeper.CheckCommissionMsg, the predicate the router guard
// applies to the paths no ante handler sees. It recurses into authz.MsgExec and
// fails closed beyond maxAuthzDepth, like the caps and the V-3 lock-up
// decorators.
type CommissionDecorator struct{ k CommissionKeeper }

func NewCommissionDecorator(k CommissionKeeper) CommissionDecorator { return CommissionDecorator{k: k} }

func (d CommissionDecorator) AnteHandle(ctx sdk.Context, tx sdk.Tx, simulate bool, next sdk.AnteHandler) (sdk.Context, error) {
	// Gentxs pass through the ante handler at height 0, inside x/genutil's
	// InitGenesis — before this module's InitGenesis has written its params,
	// which then clamps the genesis validators into the bounds. A genesis with
	// initial_height > 1 reaches the same state at a non-zero height; there the
	// keeper's CheckCommissionMsg passes while the params are not stored.
	if ctx.BlockHeight() == 0 {
		return next(ctx, tx, simulate)
	}
	if err := d.check(ctx, tx.GetMsgs(), 0); err != nil {
		return ctx, err
	}
	return next(ctx, tx, simulate)
}

func (d CommissionDecorator) check(ctx sdk.Context, msgs []sdk.Msg, depth int) error {
	for _, m := range msgs {
		if exec, ok := m.(*authz.MsgExec); ok {
			if depth >= maxAuthzDepth {
				// Fail CLOSED: past the cap the inner messages are not verified.
				return errorsmod.Wrapf(types.ErrAuthzTooDeep, "nested beyond depth %d", maxAuthzDepth)
			}
			inner, err := exec.GetMessages()
			if err != nil {
				return err
			}
			if err := d.check(ctx, inner, depth+1); err != nil {
				return err
			}
			continue
		}
		if err := d.k.CheckCommissionMsg(ctx, m); err != nil {
			return err
		}
	}
	return nil
}
