package keeper

import (
	"context"
	"errors"
	"time"

	errorsmod "cosmossdk.io/errors"
	"cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"
	stakingtypes "github.com/cosmos/cosmos-sdk/x/staking/types"

	"github.com/saicon-network/saicon/chain/x/validatorregistry/types"
)

// exitInProgressKey marks a context on which the epoch boundary is carrying out
// one validator's exit, so the own-stake rule lets that undelegation through.
type exitInProgressKey struct{}

// WithExitInProgress returns ctx marked as carrying out val's exit.
func WithExitInProgress(ctx sdk.Context, val sdk.ValAddress) sdk.Context {
	return ctx.WithValue(exitInProgressKey{}, string(val.Bytes()))
}

// IsExitInProgress reports whether ctx was marked by WithExitInProgress for val.
func IsExitInProgress(ctx context.Context, val sdk.ValAddress) bool {
	got, ok := exitInProgressValidator(ctx)
	return ok && string(got) == string(val.Bytes())
}

// exitInProgressValidator returns the validator whose exit ctx was marked as
// carrying out, if any.
func exitInProgressValidator(ctx context.Context) (sdk.ValAddress, bool) {
	got, ok := sdk.UnwrapSDKContext(ctx).Value(exitInProgressKey{}).(string)
	if !ok || got == "" {
		return nil, false
	}
	return sdk.ValAddress(got), true
}

// OwnStakeTokens returns the tokens behind the operator's own delegation to its
// validator (truncated), or zero when there is none.
func (k Keeper) OwnStakeTokens(ctx context.Context, val sdk.ValAddress) (math.Int, error) {
	del, err := k.stakingKeeper.GetDelegation(ctx, sdk.AccAddress(val.Bytes()), val)
	if errors.Is(err, stakingtypes.ErrNoDelegation) {
		return math.ZeroInt(), nil
	}
	if err != nil {
		return math.Int{}, err
	}
	v, err := k.stakingKeeper.GetValidator(ctx, val)
	if errors.Is(err, stakingtypes.ErrNoValidatorFound) {
		return math.ZeroInt(), nil
	}
	if err != nil {
		return math.Int{}, err
	}
	return v.TokensFromShares(del.Shares).TruncateInt(), nil
}

// CheckOwnStakeWithdrawal is the ante's own-stake rule for a withdrawal of
// amount tokens (MsgUndelegate, MsgBeginRedelegate) by the operator from its own
// validator: the lock-up first (V-3), then CheckOwnStakeRemaining on what would
// be left.
func (k Keeper) CheckOwnStakeWithdrawal(ctx context.Context, val sdk.ValAddress, amount math.Int) error {
	locked, unlockAt, err := k.SelfStakeLockup(ctx, val)
	if err != nil {
		return err
	}
	if locked {
		return errorsmod.Wrapf(types.ErrLockupActive,
			"validator %s self-stake locked until %s", val.String(), unlockAt.UTC().Format(time.RFC3339))
	}
	own, err := k.OwnStakeTokens(ctx, val)
	if err != nil {
		return err
	}
	remaining := own.Sub(amount)
	if remaining.IsNegative() {
		remaining = math.ZeroInt() // x/staking refuses the overdraw itself
	}
	return k.CheckOwnStakeRemaining(ctx, val, remaining)
}

// CheckOwnStakeRemaining enforces that a validator leaves only through
// MsgRequestExit (ADR-0017, spec §4.5). It refuses an own-stake withdrawal that
// would leave less than the validator's MinSelfDelegation — the withdrawal
// x/staking answers by jailing the validator out of the set in the same block —
// while the validator has a live registry record and no effective exit. While an
// exit is pending every own-stake withdrawal is refused: the boundary takes all
// of it. The undelegation the boundary itself performs carries the
// WithExitInProgress marker and passes.
//
// It does not check the lock-up; callers do that first (the ante through
// CheckOwnStakeWithdrawal, the x/stakeengine hook through SelfStakeLockup).
func (k Keeper) CheckOwnStakeRemaining(ctx context.Context, val sdk.ValAddress, remaining math.Int) error {
	md, found, err := k.GetValidatorMetadata(ctx, val)
	if err != nil {
		return err
	}
	if !found || md.Status == types.Status_STATUS_INACTIVE {
		return nil
	}
	if IsExitInProgress(ctx, val) {
		return nil
	}
	if md.Exit.IsPending() {
		return errorsmod.Wrapf(types.ErrExitPending,
			"validator %s leaves with all of its own stake at the next epoch boundary", val.String())
	}
	if md.Exit.IsEffective() {
		return nil
	}
	v, err := k.stakingKeeper.GetValidator(ctx, val)
	if errors.Is(err, stakingtypes.ErrNoValidatorFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if remaining.LT(v.MinSelfDelegation) {
		return errorsmod.Wrapf(types.ErrExitNotPossible,
			"withdrawing this would take validator %s out of the set at once; send MsgRequestExit to leave at the next epoch boundary", val.String())
	}
	return nil
}

// ExitEffectiveAndBonded reports whether val's exit has taken effect while the
// staking validator is still bonded — T0's transactions, after its BeginBlock
// applied the exit and before x/staking's EndBlock takes the validator out. The
// ante refuses MsgUnjail then, and for as long as the exit's own
// stake is held (ExitStakeHeld); an exited validator returns only after that,
// through a fresh self-delegation (AfterValidatorBonded clears the exit).
func (k Keeper) ExitEffectiveAndBonded(ctx context.Context, val sdk.ValAddress) (bool, error) {
	md, found, err := k.GetValidatorMetadata(ctx, val)
	if err != nil || !found || !md.Exit.IsEffective() {
		return false, err
	}
	v, err := k.stakingKeeper.GetValidator(ctx, val)
	if errors.Is(err, stakingtypes.ErrNoValidatorFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return v.IsBonded(), nil
}

// ExitStakeHeld reports whether val's exit has taken effect and the operator's
// own stake undelegated at T0 is still held, which it is until its return time
// (T0 + ExitStakeReturnPeriod, v0.12.0). For that long the ante refuses the
// operator's MsgCancelUnbondingDelegation (it would pull the held stake back into
// the set) and MsgUnjail for the validator (a return before the stake is back
// would undo the exit).
func (k Keeper) ExitStakeHeld(ctx context.Context, val sdk.ValAddress) (bool, error) {
	md, found, err := k.GetValidatorMetadata(ctx, val)
	if err != nil || !found {
		return false, err
	}
	return md.Exit.StakeHeld(), nil
}
