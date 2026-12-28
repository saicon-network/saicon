package types

import (
	"context"
	"time"

	"cosmossdk.io/core/address"
	"cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"
	stakingtypes "github.com/cosmos/cosmos-sdk/x/staking/types"

	entityregistrytypes "github.com/saicon-network/saicon/chain/x/entityregistry/types"
	participationtypes "github.com/saicon-network/saicon/chain/x/participation/types"
	validatorregistrytypes "github.com/saicon-network/saicon/chain/x/validatorregistry/types"
)

// NOTE (depinject): every interface declares methods only the intended keeper
// has, so depinject finds exactly one implementation (see x/rewards).

type AuthKeeper interface {
	AddressCodec() address.Codec
	GetModuleAddress(name string) sdk.AccAddress
}

type BankKeeper interface {
	GetSupply(ctx context.Context, denom string) sdk.Coin
	GetBalance(ctx context.Context, addr sdk.AccAddress, denom string) sdk.Coin
	SendCoinsFromAccountToModule(ctx context.Context, senderAddr sdk.AccAddress, recipientModule string, amt sdk.Coins) error
	SendCoinsFromModuleToAccount(ctx context.Context, senderModule string, recipientAddr sdk.AccAddress, amt sdk.Coins) error
}

type StakingKeeper interface {
	TotalBondedTokens(ctx context.Context) (math.Int, error)
	GetValidator(ctx context.Context, addr sdk.ValAddress) (stakingtypes.Validator, error)
	GetDelegation(ctx context.Context, delAddr sdk.AccAddress, valAddr sdk.ValAddress) (stakingtypes.Delegation, error)
	GetDelegatorDelegations(ctx context.Context, delegator sdk.AccAddress, maxRetrieve uint16) ([]stakingtypes.Delegation, error)
	GetUnbondingDelegations(ctx context.Context, delegator sdk.AccAddress, maxRetrieve uint16) ([]stakingtypes.UnbondingDelegation, error)
	Delegate(ctx context.Context, delAddr sdk.AccAddress, bondAmt math.Int, tokenSrc stakingtypes.BondStatus,
		validator stakingtypes.Validator, subtractAccount bool) (math.LegacyDec, error)
	// The commission bounds (S11): the floor is x/staking's own parameter, and a
	// clamp rewrites a validator's commission in place.
	UnbondingTime(ctx context.Context) (time.Duration, error)
	MinCommissionRate(ctx context.Context) (math.LegacyDec, error)
	GetAllValidators(ctx context.Context) ([]stakingtypes.Validator, error)
	SetValidator(ctx context.Context, validator stakingtypes.Validator) error
}

type ParticipationKeeper interface {
	EpochLengthBlocks(ctx context.Context) (uint64, error)
	EpochClosedAt(ctx context.Context, height int64) (uint64, bool, error)
	GetSnapshot(ctx context.Context, epoch uint64, addr sdk.ValAddress) (participationtypes.ParticipationScoreSnapshot, bool, error)
	GetEP(ctx context.Context, addr sdk.ValAddress) (participationtypes.EmpiricalPointsState, bool, error)
}

type ValidatorregistryKeeper interface {
	GetValidatorStatus(ctx context.Context, addr sdk.ValAddress) (validatorregistrytypes.Status, bool, error)
	SelfStakeLockup(ctx context.Context, valAddr sdk.ValAddress) (locked bool, unlockAt time.Time, err error)
	// ProcessExits carries out the validator exits due at an epoch boundary —
	// those requested before it (ADR-0017) — in the BeginBlock of the block
	// after it; x/stakeengine drives it because the registry cannot read the
	// epoch length without a keeper cycle.
	ProcessExits(ctx context.Context, boundary int64) error
	CheckOwnStakeRemaining(ctx context.Context, val sdk.ValAddress, remaining math.Int) error
	HasExit(ctx context.Context, val sdk.ValAddress) (bool, error)
}

// EntityregistryKeeper is what the stake engine reads from x/entityregistry.
type EntityregistryKeeper interface {
	EntityOf(ctx context.Context, val sdk.ValAddress) (entityregistrytypes.Member, bool, error)
	MemberValidators(ctx context.Context, entityID string) ([]sdk.ValAddress, error)
	ActiveSeats(ctx context.Context, entityID string) (uint32, error)
	ChargedFrozenSeats(ctx context.Context, entityID string) ([]sdk.ValAddress, error)
	MaxActiveSeats(ctx context.Context) (uint32, error)
	IsFrozenSeat(ctx context.Context, val sdk.ValAddress) (bool, error)
	AttestedEntityIDs(ctx context.Context) ([]string, error)
}
