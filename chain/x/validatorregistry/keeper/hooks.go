package keeper

import (
	"context"

	"cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"
	stakingtypes "github.com/cosmos/cosmos-sdk/x/staking/types"
)

// Hooks wraps the validatorregistry Keeper to implement stakingtypes.StakingHooks.
type Hooks struct {
	k Keeper
}

var _ stakingtypes.StakingHooks = Hooks{}

// Hooks returns the staking hooks for the validatorregistry module.
func (k Keeper) Hooks() Hooks {
	return Hooks{k: k}
}

// AfterValidatorBonded activates the validator in the registry when it bonds —
// and, since the V-5 follow-up, resumes service for one whose exit was aborted.
//
// The error is LOGGED, NOT RETURNED. Unlike AfterValidatorRemoved, whose error
// staking merely logs, an error returned from this hook PROPAGATES: staking's
// bondValidator returns it up through ApplyAndReturnValidatorSetUpdates into
// BlockValidatorUpdates and out of the EndBlocker, halting the network. That was
// tolerable while this hook only ran on a validator's first bond; it now also
// runs on every recovery from a downtime jail — the most common validator event
// on any Cosmos chain — so a transient store error would take the chain down
// during precisely the incident it is meant to help the operator recover from.
//
// The trade-off is explicit: a failure here leaves the registry status stale
// (the validator bonded and signing while the registry still says UNBONDING or
// BONDING) rather than halting consensus. That is the same bargain staking
// itself strikes for AfterValidatorRemoved, and the failure is loud in the logs.
// A stale status costs that validator its rewards until an operator intervenes;
// a halt costs the whole network its liveness.
//
// A validator bonding again after its exit took effect has returned to the set
// (ADR-0017): its effective exit is cleared first, so the own-stake rule and the
// re-jail backstop treat it as the live validator it is again. x/staking fires
// this hook only on a transition INTO the bonded set, never for a validator
// unjailed while still bonded — the one case EnforceEffectiveExits undoes.
//
// Since v0.12.0 a validator whose exit's own stake is still held cannot return:
// the ante refuses its MsgUnjail until the stake comes back. One that bonds
// anyway (an unjail executed without the ante) is neither activated nor cleared
// here, and EnforceEffectiveExits jails it again in this block's EndBlock.
func (h Hooks) AfterValidatorBonded(ctx context.Context, _ sdk.ConsAddress, valAddr sdk.ValAddress) error {
	if held, err := h.k.ExitStakeHeld(ctx, valAddr); err == nil && held {
		sdk.UnwrapSDKContext(ctx).Logger().Error(
			"validatorregistry: a validator whose exit's own stake is still held bonded again; it is jailed again in EndBlock",
			"validator", valAddr.String(),
		)
		return nil
	}
	if err := h.k.clearEffectiveExit(ctx, valAddr); err != nil {
		sdk.UnwrapSDKContext(ctx).Logger().Error(
			"validatorregistry: could not clear an effective exit on re-bond",
			"validator", valAddr.String(), "err", err,
		)
	}
	if err := h.k.ActivateOnBond(ctx, valAddr); err != nil {
		sdk.UnwrapSDKContext(ctx).Logger().Error(
			"validatorregistry: activation on bond failed; registry status is now stale for this validator",
			"validator", valAddr.String(), "err", err,
		)
	}
	return nil
}

// The StakingHooks methods below without a comment of their own are no-ops for
// the validatorregistry module.

// AfterValidatorCreated fires when x/staking creates a validator — including a
// re-creation at an address a previous incarnation used, since removal deleted the
// staking keys. V-5 follow-up: discard any stale registry record so re-onboarding
// is a genuinely fresh registration instead of a permanently-INACTIVE ghost.
func (h Hooks) AfterValidatorCreated(ctx context.Context, valAddr sdk.ValAddress) error {
	return h.k.ResetOnValidatorCreated(ctx, valAddr)
}

func (h Hooks) BeforeValidatorModified(_ context.Context, _ sdk.ValAddress) error {
	return nil
}

// AfterValidatorRemoved fires when x/staking deletes a fully-unbonded validator
// (it guards on zero tokens, so the unbonding period has matured). V-5: this is
// the single trigger that moves a validator to STATUS_INACTIVE.
//
// staking only LOGS an error returned here, it does not propagate it — a failure
// would leave the status stale, which UnstakeCooldownInvariant is there to catch.
func (h Hooks) AfterValidatorRemoved(ctx context.Context, _ sdk.ConsAddress, valAddr sdk.ValAddress) error {
	return h.k.CompleteExit(ctx, valAddr)
}

// AfterValidatorBeginUnbonding fires on every bonded→unbonding transition,
// including a jail. V-5: record the exit timing (always) and move ACTIVE or
// QUARANTINED to STATUS_UNBONDING, leaving a JAILED validator jailed.
func (h Hooks) AfterValidatorBeginUnbonding(ctx context.Context, _ sdk.ConsAddress, valAddr sdk.ValAddress) error {
	return h.k.BeginUnbonding(ctx, valAddr)
}

func (h Hooks) BeforeValidatorSlashed(_ context.Context, _ sdk.ValAddress, _ math.LegacyDec) error {
	return nil
}

// BeforeDelegationCreated refuses a delegation from a validator's operator to
// that validator while its exit's own stake is held (v0.12.0). The exit
// undelegated every share of the operator at T0, so any delegation from it to the
// validator is a new one: a MsgDelegate, a redelegation into it, or a
// MsgCancelUnbondingDelegation of the held entry, which x/staking carries out as
// a delegation. The ante refuses the signed-transaction paths with a clearer
// message; this refuses them on every path (gov, group, ICA host, authz), so the
// held entry cannot be taken back into a delegation and unbonded again on the
// ordinary 21 days, and an exited validator has no self-delegation to unjail with.
func (h Hooks) BeforeDelegationCreated(ctx context.Context, del sdk.AccAddress, val sdk.ValAddress) error {
	return h.k.refuseOwnDelegationWhileHeld(ctx, del, val)
}

func (h Hooks) BeforeDelegationSharesModified(_ context.Context, _ sdk.AccAddress, _ sdk.ValAddress) error {
	return nil
}

func (h Hooks) BeforeDelegationRemoved(_ context.Context, _ sdk.AccAddress, _ sdk.ValAddress) error {
	return nil
}

func (h Hooks) AfterDelegationModified(_ context.Context, _ sdk.AccAddress, _ sdk.ValAddress) error {
	return nil
}

// AfterUnbondingInitiated puts the unbonding entry an exit creates at its
// boundary on hold until the exit's return time (v0.12.0, holdExitUnbonding).
// Every other unbonding passes untouched. x/staking only logs an error returned
// here; applyExit checks that the hold was taken.
func (h Hooks) AfterUnbondingInitiated(ctx context.Context, id uint64) error {
	return h.k.holdExitUnbonding(ctx, id)
}
