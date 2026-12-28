package keeper

import (
	"context"
	"errors"
	"fmt"

	"cosmossdk.io/collections"
	errorsmod "cosmossdk.io/errors"
	"cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"
	stakingtypes "github.com/cosmos/cosmos-sdk/x/staking/types"

	"github.com/saicon-network/saicon/chain/x/stakeengine/types"
)

// errCeilingNotSet is what a ceiling read returns on params stored before the
// v0.12.0 upgrade, which carry no max_commission_rate until the upgrade's own
// function writes it. Everything that reads the ceiling fails closed on it.
var errCeilingNotSet = errors.New("stakeengine: max_commission_rate is not set; the v0.12.0 upgrade sets it")

// MaxCommissionRate is the commission ceiling (S11, v0.12.0).
func (k Keeper) MaxCommissionRate(ctx context.Context) (math.LegacyDec, error) {
	p, err := k.Params.Get(ctx)
	if err != nil {
		return math.LegacyDec{}, err
	}
	if p.MaxCommissionRate.IsNil() {
		return math.LegacyDec{}, errCeilingNotSet
	}
	// Every write validates the ceiling; a stored value outside its bounds is
	// refused here too, so no check or clamp ever runs against it.
	if err := types.ValidateCommissionCeiling(p.MaxCommissionRate); err != nil {
		return math.LegacyDec{}, fmt.Errorf("stakeengine: stored %w", err)
	}
	return p.MaxCommissionRate, nil
}

// CommissionBounds is the range a validator's commission must lie in: the floor,
// x/staking's min_commission_rate, and the ceiling, max_commission_rate.
func (k Keeper) CommissionBounds(ctx context.Context) (floor, ceiling math.LegacyDec, err error) {
	if floor, err = k.stakingKeeper.MinCommissionRate(ctx); err != nil {
		return math.LegacyDec{}, math.LegacyDec{}, err
	}
	if ceiling, err = k.MaxCommissionRate(ctx); err != nil {
		return math.LegacyDec{}, math.LegacyDec{}, err
	}
	return floor, ceiling, nil
}

// CheckCommissionMsg applies the commission bounds to the three messages that
// can move them: MsgCreateValidator (its rate and its max rate against the
// ceiling), MsgEditValidator (a new rate against the ceiling) and x/staking's
// MsgUpdateParams (the floor against its limit and the ceiling, and from
// v0.13.0 the withdrawal period against its current value). Every other
// message passes without a state read. The floor on a validator's rate is
// x/staking's own check and is not repeated here. The ante handler calls it for
// a transaction's messages, authz unwrapped, and the router guard for the
// messages x/gov, x/group, x/authz and an ICA host execute.
func (k Keeper) CheckCommissionMsg(ctx context.Context, msg sdk.Msg) error {
	// This guard depends on staking alone and must run before the
	// commission bootstrap exception, including during nested execution.
	if update, ok := msg.(*stakingtypes.MsgUpdateParams); ok {
		old, err := k.stakingKeeper.UnbondingTime(ctx)
		if err != nil {
			return err
		}
		if next := update.Params.UnbondingTime; next < old {
			return errorsmod.Wrapf(types.ErrUnbondingDecrease, "current %s, proposed %s", old, next)
		}
	}
	switch msg.(type) {
	case *stakingtypes.MsgCreateValidator, *stakingtypes.MsgEditValidator, *stakingtypes.MsgUpdateParams:
		// Silent before this module's params exist, like the validator-created
		// hook: only InitChain reaches that state (a gentx in a genesis with
		// initial_height > 1, whose height is not 0); InitGenesis clamps those
		// validators instead.
		if ok, err := k.paramsExist(ctx); !ok || err != nil {
			return err
		}
	}
	switch m := msg.(type) {
	case *stakingtypes.MsgCreateValidator:
		ceiling, err := k.MaxCommissionRate(ctx)
		if err != nil {
			return err
		}
		if err := types.CheckCommissionRate(m.Commission.Rate, ceiling); err != nil {
			return err
		}
		return types.CheckCommissionMaxRate(m.Commission.MaxRate, ceiling)
	case *stakingtypes.MsgEditValidator:
		if m.CommissionRate == nil {
			return nil
		}
		ceiling, err := k.MaxCommissionRate(ctx)
		if err != nil {
			return err
		}
		return types.CheckCommissionRate(*m.CommissionRate, ceiling)
	case *stakingtypes.MsgUpdateParams:
		ceiling, err := k.MaxCommissionRate(ctx)
		if err != nil {
			return err
		}
		return types.CheckCommissionFloor(m.Params.MinCommissionRate, ceiling)
	}
	return nil
}

// ClampCommissions moves every validator's commission inside the bounds in force
// (types.ClampCommission), writes each validator it changed and emits
// commission_clamped for it, with the reason. It returns how many it changed.
// Bounds that are themselves out of their limits are refused, never clamped
// into. It writes x/staking directly: no staking hook fires (every module of this
// chain does nothing on BeforeValidatorModified), and the power index does not
// move, since the commission is no part of it.
func (k Keeper) ClampCommissions(ctx context.Context, reason string) (int, error) {
	floor, ceiling, err := k.CommissionBounds(ctx)
	if err != nil {
		return 0, err
	}
	if err := types.CheckCommissionFloor(floor, ceiling); err != nil {
		return 0, err
	}
	vals, err := k.stakingKeeper.GetAllValidators(ctx)
	if err != nil {
		return 0, err
	}
	em := sdk.UnwrapSDKContext(ctx).EventManager()
	n := 0
	for _, v := range vals {
		c, changed := types.ClampCommission(v.Commission, floor, ceiling)
		if !changed {
			continue
		}
		before := v.Commission
		v.Commission = c
		if err := k.stakingKeeper.SetValidator(ctx, v); err != nil {
			return n, fmt.Errorf("clamping the commission of %s: %w", v.OperatorAddress, err)
		}
		em.EmitEvent(sdk.NewEvent(types.EventTypeCommissionClamped,
			sdk.NewAttribute(types.AttributeKeyValidator, v.OperatorAddress),
			sdk.NewAttribute(types.AttributeKeyReason, reason),
			sdk.NewAttribute(types.AttributeKeyRateBefore, before.Rate.String()),
			sdk.NewAttribute(types.AttributeKeyRate, c.Rate.String()),
			sdk.NewAttribute(types.AttributeKeyMaxRateBefore, before.MaxRate.String()),
			sdk.NewAttribute(types.AttributeKeyMaxRate, c.MaxRate.String()),
			sdk.NewAttribute(types.AttributeKeyMaxChangeRateBefore, before.MaxChangeRate.String()),
			sdk.NewAttribute(types.AttributeKeyMaxChangeRate, c.MaxChangeRate.String()),
		))
		n++
	}
	return n, nil
}

// CommissionInvariant holds when the floor and the ceiling are within their
// limits and every validator's commission lies inside them: floor <= rate <=
// ceiling and max_rate <= ceiling. Tests and the v0.12.0 upgrade run it; EndBlock
// does not, since it reads every validator.
func (k Keeper) CommissionInvariant(ctx context.Context) (string, bool) {
	floor, ceiling, err := k.CommissionBounds(ctx)
	if err != nil {
		return fmt.Sprintf("commission bounds: cannot read them: %v", err), true
	}
	if err := types.CheckCommissionFloor(floor, ceiling); err != nil {
		return fmt.Sprintf("commission bounds broken: %v", err), true
	}
	vals, err := k.stakingKeeper.GetAllValidators(ctx)
	if err != nil {
		return fmt.Sprintf("commission bounds: cannot read the validators: %v", err), true
	}
	for _, v := range vals {
		c := v.Commission
		if c.Rate.LT(floor) || c.Rate.GT(ceiling) || c.MaxRate.GT(ceiling) {
			return fmt.Sprintf("commission bounds broken: validator %s charges %s with max rate %s, outside [%s, %s]",
				v.OperatorAddress, c.Rate, c.MaxRate, floor, ceiling), true
		}
	}
	return "", false
}

// paramsExist is false before this module's InitGenesis: genesis with
// initial_height > 1 runs the gentx hooks and the ante handler with a non-zero
// height.
func (k Keeper) paramsExist(ctx context.Context) (bool, error) {
	_, err := k.Params.Get(ctx)
	if errors.Is(err, collections.ErrNotFound) {
		return false, nil
	}
	return err == nil, err
}
