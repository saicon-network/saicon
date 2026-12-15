package keeper

import (
	"github.com/cosmos/cosmos-sdk/baseapp"
	sdk "github.com/cosmos/cosmos-sdk/types"
	stakingtypes "github.com/cosmos/cosmos-sdk/x/staking/types"

	"github.com/saicon-network/saicon/chain/x/stakeengine/types"
)

// CommissionRouter is the message router x/gov, x/group, x/authz and the ICA host
// execute through (S11, v0.12.0). Those paths pass no ante handler, and the
// staking hooks cannot see everything the commission bounds need: x/staking calls
// BeforeValidatorModified before it writes a new rate, and x/staking's
// MsgUpdateParams calls no hook at all. This router checks the three messages
// that move a commission or its floor before their handler runs, with the same
// predicate as the ante handler (Keeper.CheckCommissionMsg), so a governance
// proposal that sets a floor above the ceiling fails when it is delivered, as a
// tier-2 bound does (ADR-0013 D1). After x/staking's MsgUpdateParams succeeds it
// clamps every validator into the new range and returns the commission_clamped
// events with the message's own. Every other message gets the inner router's
// handler unchanged.
type CommissionRouter struct {
	inner baseapp.MessageRouter
	k     Keeper
}

var _ baseapp.MessageRouter = CommissionRouter{}

// NewCommissionRouter wraps inner.
func NewCommissionRouter(inner baseapp.MessageRouter, k Keeper) CommissionRouter {
	return CommissionRouter{inner: inner, k: k}
}

var (
	typeCreateValidator = sdk.MsgTypeURL(&stakingtypes.MsgCreateValidator{})
	typeEditValidator   = sdk.MsgTypeURL(&stakingtypes.MsgEditValidator{})
	typeStakingParams   = sdk.MsgTypeURL(&stakingtypes.MsgUpdateParams{})
)

func guarded(typeURL string) bool {
	return typeURL == typeCreateValidator || typeURL == typeEditValidator || typeURL == typeStakingParams
}

// Handler implements baseapp.MessageRouter.
func (r CommissionRouter) Handler(msg sdk.Msg) baseapp.MsgServiceHandler {
	return r.HandlerByTypeURL(sdk.MsgTypeURL(msg))
}

// HandlerByTypeURL implements baseapp.MessageRouter.
func (r CommissionRouter) HandlerByTypeURL(typeURL string) baseapp.MsgServiceHandler {
	h := r.inner.HandlerByTypeURL(typeURL)
	if h == nil || !guarded(typeURL) {
		return h
	}
	return func(ctx sdk.Context, msg sdk.Msg) (*sdk.Result, error) {
		if err := r.k.CheckCommissionMsg(ctx, msg); err != nil {
			return nil, err
		}
		res, err := h(ctx, msg)
		if err != nil {
			return res, err
		}
		if _, ok := msg.(*stakingtypes.MsgUpdateParams); ok {
			em := sdk.NewEventManager()
			if _, err := r.k.ClampCommissions(ctx.WithEventManager(em), types.ClampReasonGovernance); err != nil {
				return nil, err
			}
			res.Events = append(res.Events, em.ABCIEvents()...)
		}
		return res, nil
	}
}
