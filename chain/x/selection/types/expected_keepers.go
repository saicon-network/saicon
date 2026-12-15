package types

import (
	"context"

	"cosmossdk.io/core/address"
	"cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"
	slashingtypes "github.com/cosmos/cosmos-sdk/x/slashing/types"
	stakingtypes "github.com/cosmos/cosmos-sdk/x/staking/types"

	compliancetypes "github.com/saicon-network/saicon/chain/x/compliance/types"
	entityregistrytypes "github.com/saicon-network/saicon/chain/x/entityregistry/types"
	participationtypes "github.com/saicon-network/saicon/chain/x/participation/types"
	vrtypes "github.com/saicon-network/saicon/chain/x/validatorregistry/types"
)

// StakingKeeper is what the selection reads of x/staking.
type StakingKeeper interface {
	ValidatorAddressCodec() address.Codec
	ConsensusAddressCodec() address.Codec
	GetValidator(ctx context.Context, addr sdk.ValAddress) (stakingtypes.Validator, error)
	IterateBondedValidatorsByPower(ctx context.Context, fn func(index int64, validator stakingtypes.ValidatorI) (stop bool)) error
	IterateLastValidatorPowers(ctx context.Context, handler func(operator sdk.ValAddress, power int64) (stop bool)) error
	PowerReduction(ctx context.Context) math.Int
}

// ParticipationKeeper gives the WARP of a validator and its parameters.
type ParticipationKeeper interface {
	GetWarp(ctx context.Context, addr sdk.ValAddress) (participationtypes.WarpState, bool, error)
	WarpParams(ctx context.Context) (participationtypes.WarpParams, error)
}

// StakeengineKeeper gives the caps.
type StakeengineKeeper interface {
	ValidatorCap(ctx context.Context) (math.Int, error)
	EntityCap(ctx context.Context) (math.Int, error)
}

// EntityregistryKeeper gives entities, frozen seats and the seat cap.
type EntityregistryKeeper interface {
	EntityOf(ctx context.Context, val sdk.ValAddress) (entityregistrytypes.Member, bool, error)
	FrozenSeatOf(ctx context.Context, val sdk.ValAddress) (entityregistrytypes.FrozenSeat, bool, error)
	MaxActiveSeats(ctx context.Context) (uint32, error)
}

// ValidatorregistryKeeper gives a validator's SAICON status.
type ValidatorregistryKeeper interface {
	GetValidatorStatus(ctx context.Context, addr sdk.ValAddress) (vrtypes.Status, bool, error)
}

// ExitReader reports a filed exit. x/validatorregistry gains it with the S11
// validator exit; until then the module has no exit and the condition is
// absent.
type ExitReader interface {
	HasExit(ctx context.Context, val sdk.ValAddress) (bool, error)
}

// ComplianceKeeper gives C: a validator without a record is compliant.
type ComplianceKeeper interface {
	GetCompliance(ctx context.Context, addr sdk.ValAddress) (compliancetypes.ComplianceState, bool, error)
}

// RandomnessKeeper gives x/randomness's rounds as plain values: the module
// never reads a draw record or its winners.
type RandomnessKeeper interface {
	// LatestClosedRound is the newest closed round; found is false before
	// the first round closes.
	LatestClosedRound(ctx context.Context) (round uint64, found bool, err error)
	// ClosedRoundSeed is the seed of a closed round and whether the round was
	// drawn (its quorum met).
	ClosedRoundSeed(ctx context.Context, round uint64) (seed []byte, drawn, found bool, err error)
	// FreshWindow is the current round when its window is open and no output
	// has been submitted to it yet.
	FreshWindow(ctx context.Context) (round uint64, fresh bool, err error)
}

// SlashingStakingKeeper is x/slashing's view of x/staking, which the ledger
// provides with the power converted to stock power (S11 design R4). The app
// binds it to x/slashing only.
type SlashingStakingKeeper interface {
	slashingtypes.StakingKeeper
}
