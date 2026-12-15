package keeper

import (
	"context"
	"errors"
	"fmt"

	"cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"
	stakingtypes "github.com/cosmos/cosmos-sdk/x/staking/types"

	"github.com/saicon-network/saicon/chain/x/selection/types"
	vrtypes "github.com/saicon-network/saicon/chain/x/validatorregistry/types"
)

// env is the state every profile of one block reads.
type env struct {
	validatorCap   math.Int
	entityCap      math.Int
	warpInitial    math.LegacyDec
	warpThreshold  math.LegacyDec
	maxActiveSeats uint32
	powerReduction math.Int
}

func (k Keeper) loadEnv(ctx context.Context) (env, error) {
	wp, err := k.participation.WarpParams(ctx)
	if err != nil {
		return env{}, err
	}
	if wp.Initial.IsNil() || wp.Threshold.IsNil() {
		return env{}, errors.New("x/participation WARP parameters are not set")
	}
	valCap, err := k.stakeengine.ValidatorCap(ctx)
	if err != nil {
		return env{}, fmt.Errorf("validator cap: %w", err)
	}
	entityCap, err := k.stakeengine.EntityCap(ctx)
	if err != nil {
		return env{}, fmt.Errorf("entity cap: %w", err)
	}
	maxSeats, err := k.entities.MaxActiveSeats(ctx)
	if err != nil {
		return env{}, err
	}
	return env{
		validatorCap:   valCap,
		entityCap:      entityCap,
		warpInitial:    wp.Initial,
		warpThreshold:  wp.Threshold,
		maxActiveSeats: maxSeats,
		powerReduction: k.staking.PowerReduction(ctx),
	}, nil
}

// profile reads one validator. seat is the first staking fact that ends its
// signing duty (jailed, not bonded): only those, and a power of 0, eject a
// seat (S11 design R4). pool is the first condition that keeps it out of the
// pool and from a new seat: a seat reason, not ACTIVE, an exit filed,
// non-compliant (R3). WARP and the entity caps are the pool's too, judged at
// the snapshot.
func (k Keeper) profile(ctx context.Context, e env, op sdk.ValAddress) (p types.Profile, seat, pool string, err error) {
	v, err := k.staking.GetValidator(ctx, op)
	if errors.Is(err, stakingtypes.ErrNoValidatorFound) {
		return types.Profile{Operator: op}, types.ReasonNotBonded, types.ReasonNotBonded, nil
	}
	if err != nil {
		return types.Profile{}, "", "", err
	}
	return k.profileOf(ctx, e, op, v)
}

func (k Keeper) profileOf(ctx context.Context, e env, op sdk.ValAddress, v stakingtypes.Validator) (p types.Profile, seat, pool string, err error) {
	p = types.Profile{Operator: op, Bonded: v.GetBondedTokens()}
	p.Capped = math.MinInt(v.GetTokens(), e.validatorCap)

	warp := e.warpInitial
	w, found, err := k.participation.GetWarp(ctx, op)
	if err != nil {
		return types.Profile{}, "", "", err
	}
	if found {
		if w.Value.IsNil() {
			return types.Profile{}, "", "", fmt.Errorf("stored WARP of %s is not set", op)
		}
		warp = w.Value
	}
	p.Warp = warp

	member, isMember, err := k.entities.EntityOf(ctx, op)
	if err != nil {
		return types.Profile{}, "", "", err
	}
	switch {
	case isMember:
		p.Group, p.Verified = member.EntityId, true
	default:
		frozen, isFrozen, err := k.entities.FrozenSeatOf(ctx, op)
		if err != nil {
			return types.Profile{}, "", "", err
		}
		if isFrozen {
			p.Group = frozen.FormerEntityId
		} else {
			p.Group = op.String()
		}
	}

	comp, compFound, err := k.compliance.GetCompliance(ctx, op)
	if err != nil {
		return types.Profile{}, "", "", err
	}
	p.Compliant = !compFound || comp.Compliant

	// Jailed first: jailing unbonds the validator in the same EndBlock, so
	// "not bonded" would hide why.
	switch {
	case v.IsJailed():
		seat = types.ReasonJailed
	case !v.IsBonded():
		seat = types.ReasonNotBonded
	}
	if seat != "" {
		return p, seat, seat, nil
	}
	status, found, err := k.registry.GetValidatorStatus(ctx, op)
	if err != nil {
		return types.Profile{}, "", "", err
	}
	if !found || status != vrtypes.Status_STATUS_ACTIVE {
		return p, "", types.ReasonNotActive, nil
	}
	if k.exits != nil {
		exiting, err := k.exits.HasExit(ctx, op)
		if err != nil {
			return types.Profile{}, "", "", err
		}
		if exiting {
			return p, "", types.ReasonExitFiled, nil
		}
	}
	if !p.Compliant {
		return p, "", types.ReasonNonCompliant, nil
	}
	return p, "", "", nil
}

// zeroReason says why a seat's power is 0: non-compliant (C = 0) or a VP
// of 0.
func zeroReason(p types.Profile) string {
	if !p.Compliant {
		return types.ReasonNonCompliant
	}
	return types.ReasonZeroVP
}
