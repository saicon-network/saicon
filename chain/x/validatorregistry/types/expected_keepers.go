package types

import (
	"context"
	"time"

	"cosmossdk.io/core/address"
	"cosmossdk.io/math"
	stakingtypes "github.com/cosmos/cosmos-sdk/x/staking/types"

	sdk "github.com/cosmos/cosmos-sdk/types"
)

// ConsensusSetReader returns power keyed by raw operator address.
// An empty map means the mirror has not been initialized.
type ConsensusSetReader interface {
	ConsensusPowers(context.Context) (map[string]int64, error)
}

// StakingKeeper defines the expected interface for the Staking module.
type StakingKeeper interface {
	ConsensusAddressCodec() address.Codec
	ValidatorByConsAddr(context.Context, sdk.ConsAddress) (stakingtypes.ValidatorI, error)
	// GetUnbondingDelegation is used by the V-3 self-stake lock-up invariant to
	// detect a self-unbonding on a still-locked validator.
	GetUnbondingDelegation(ctx context.Context, delAddr sdk.AccAddress, valAddr sdk.ValAddress) (stakingtypes.UnbondingDelegation, error)
	// GetRedelegationsFromSrcValidator is used by the V-3 invariant to detect a
	// self-redelegation moving self-stake away from a still-locked validator
	// (redelegation creates a Redelegation, not an UnbondingDelegation, so it is
	// a distinct escape vector that GetUnbondingDelegation cannot see).
	GetRedelegationsFromSrcValidator(ctx context.Context, valAddr sdk.ValAddress) ([]stakingtypes.Redelegation, error)
	// GetValidator is used by the V-5 exit lifecycle: when unbonding begins, the
	// staking record already carries UnbondingTime — the instant the cooldown ends —
	// which is frozen into ValidatorMetadata.
	GetValidator(ctx context.Context, addr sdk.ValAddress) (stakingtypes.Validator, error)
	// UnbondingTime is the fallback cooldown length used only when the staking
	// validator record cannot be read at begin-unbonding.
	UnbondingTime(ctx context.Context) (time.Duration, error)

	// The exit lifecycle (v0.12.0, ADR-0017). GetDelegation reads the operator's
	// own stake; HasMaxUnbondingDelegationEntries keeps a request from being
	// accepted when its boundary undelegation could not be; Undelegate carries the
	// exit out in the first block after the boundary (T0); GetBondedValidatorsByPower
	// sizes the boundary's safety rule; Jail re-jails a validator unjailed after
	// its exit.
	GetDelegation(ctx context.Context, delAddr sdk.AccAddress, valAddr sdk.ValAddress) (stakingtypes.Delegation, error)
	HasMaxUnbondingDelegationEntries(ctx context.Context, delAddr sdk.AccAddress, valAddr sdk.ValAddress) (bool, error)
	Undelegate(ctx context.Context, delAddr sdk.AccAddress, valAddr sdk.ValAddress, sharesAmount math.LegacyDec) (time.Time, math.Int, error)
	GetBondedValidatorsByPower(ctx context.Context) ([]stakingtypes.Validator, error)
	Jail(ctx context.Context, consAddr sdk.ConsAddress) error

	// The 50-day return of an exit's own stake (v0.12.0, ADR-0017) uses
	// x/staking's own hold on an unbonding entry. The AfterUnbondingInitiated
	// hook reads the new entry by id and puts it on hold; the release finds it
	// again, re-indexes it under a fresh id when the id index did not survive a
	// zero-height restart (x/staking's InitGenesis does not restore it), and
	// lets it complete.
	GetUnbondingType(ctx context.Context, id uint64) (stakingtypes.UnbondingType, error)
	GetUnbondingDelegationByUnbondingID(ctx context.Context, id uint64) (stakingtypes.UnbondingDelegation, error)
	PutUnbondingOnHold(ctx context.Context, id uint64) error
	UnbondingCanComplete(ctx context.Context, id uint64) error
	IncrementUnbondingID(ctx context.Context) (uint64, error)
	SetUnbondingDelegation(ctx context.Context, ubd stakingtypes.UnbondingDelegation) error
	SetUnbondingDelegationByUnbondingID(ctx context.Context, ubd stakingtypes.UnbondingDelegation, id uint64) error
}

// ActivationGate decides whether a validator may enter STATUS_ACTIVE.
// x/entityregistry implements it (ADR-0014 D1: attestation before activation).
// A refusal must wrap ErrActivationHeld; any other error is a failure.
type ActivationGate interface {
	MayActivate(ctx context.Context, val sdk.ValAddress) error
}

// AuthKeeper defines the expected interface for the Auth module.
type AuthKeeper interface {
	AddressCodec() address.Codec
	GetAccount(context.Context, sdk.AccAddress) sdk.AccountI // only used for simulation
	// Methods imported from account should be defined here
}

// BankKeeper defines the expected interface for the Bank module.
type BankKeeper interface {
	SpendableCoins(context.Context, sdk.AccAddress) sdk.Coins
	// Methods imported from bank should be defined here
}

// ParamSubspace defines the expected Subspace interface for parameters.
type ParamSubspace interface {
	Get(context.Context, []byte, interface{})
	Set(context.Context, []byte, interface{})
}
