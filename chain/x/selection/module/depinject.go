package selection

import (
	"cosmossdk.io/core/address"
	"cosmossdk.io/core/appmodule"
	"cosmossdk.io/core/store"
	"cosmossdk.io/depinject"
	"cosmossdk.io/depinject/appconfig"
	"github.com/cosmos/cosmos-sdk/codec"
	authtypes "github.com/cosmos/cosmos-sdk/x/auth/types"
	stakingkeeper "github.com/cosmos/cosmos-sdk/x/staking/keeper"

	compliancekeeper "github.com/saicon-network/saicon/chain/x/compliance/keeper"
	entityregistrykeeper "github.com/saicon-network/saicon/chain/x/entityregistry/keeper"
	participationkeeper "github.com/saicon-network/saicon/chain/x/participation/keeper"
	"github.com/saicon-network/saicon/chain/x/selection/keeper"
	"github.com/saicon-network/saicon/chain/x/selection/types"
	stakeenginekeeper "github.com/saicon-network/saicon/chain/x/stakeengine/keeper"
	validatorregistrykeeper "github.com/saicon-network/saicon/chain/x/validatorregistry/keeper"
)

var _ depinject.OnePerModuleType = AppModule{}

// IsOnePerModuleType implements the depinject.OnePerModuleType interface.
func (AppModule) IsOnePerModuleType() {}

func init() {
	appconfig.Register(
		&types.Module{},
		appconfig.Provide(ProvideLedger, ProvideModule),
	)
}

// LedgerInputs are the ledger's dependencies: the module's store and
// x/staking, nothing else, so the modules that read the ledger can depend on
// it without a cycle.
type LedgerInputs struct {
	depinject.In

	StoreService  store.KVStoreService
	Cdc           codec.Codec
	StakingKeeper *stakingkeeper.Keeper
}

// LedgerOutputs are the ledger and x/staking as x/slashing must see it. The
// latter is interface-typed, so no implicit binding picks it: the app binds
// it to x/slashing alone. For that binding to resolve, the module's config
// must come before x/staking's and x/slashing's in the app config.
type LedgerOutputs struct {
	depinject.Out

	Ledger                keeper.Ledger
	SlashingStakingKeeper types.SlashingStakingKeeper
}

// ProvideLedger builds the ledger and the slashing adapter.
func ProvideLedger(in LedgerInputs) LedgerOutputs {
	l := keeper.NewLedger(in.StoreService, in.Cdc, in.StakingKeeper)
	return LedgerOutputs{
		Ledger:                l,
		SlashingStakingKeeper: keeper.NewSlashingAdapter(in.StakingKeeper, l),
	}
}

// ModuleInputs are the module's depinject dependencies.
type ModuleInputs struct {
	depinject.In

	Config       *types.Module
	StoreService store.KVStoreService
	Cdc          codec.Codec
	AddressCodec address.Codec

	Ledger keeper.Ledger
	// Concrete keeper types, as x/randomness takes them: the SAICON keepers
	// are provided by value, so naming them gives a unique bind without
	// explicit interface bindings.
	StakingKeeper           *stakingkeeper.Keeper
	ParticipationKeeper     participationkeeper.Keeper
	StakeengineKeeper       stakeenginekeeper.Keeper
	EntityregistryKeeper    entityregistrykeeper.Keeper
	ValidatorregistryKeeper validatorregistrykeeper.Keeper
	ComplianceKeeper        compliancekeeper.Keeper
	// x/randomness is read through its plain-value readers only; the
	// interface binds implicitly to its keeper, and this module never imports
	// x/randomness.
	RandomnessKeeper types.RandomnessKeeper
}

// ModuleOutputs are what the module provides to the app.
type ModuleOutputs struct {
	depinject.Out

	SelectionKeeper keeper.Keeper
	Module          appmodule.AppModule
}

// ProvideModule builds the keeper and the module; the authority defaults to gov.
func ProvideModule(in ModuleInputs) ModuleOutputs {
	authority := authtypes.NewModuleAddress(types.GovModuleName)
	if in.Config.Authority != "" {
		authority = authtypes.NewModuleAddressOrBech32Address(in.Config.Authority)
	}
	k := keeper.NewKeeper(
		in.StoreService,
		in.Cdc,
		in.AddressCodec,
		authority,
		in.Ledger,
		in.StakingKeeper,
		in.ParticipationKeeper,
		in.StakeengineKeeper,
		in.EntityregistryKeeper,
		in.ValidatorregistryKeeper,
		in.ComplianceKeeper,
		in.RandomnessKeeper,
	)
	// The S11 validator exit adds HasExit to the registry keeper; when it is
	// there, a validator with a filed exit leaves the pool and its seat.
	if r, ok := any(in.ValidatorregistryKeeper).(types.ExitReader); ok {
		k = k.WithExits(r)
	}
	return ModuleOutputs{
		SelectionKeeper: k,
		Module:          NewAppModule(in.Cdc, k),
	}
}
