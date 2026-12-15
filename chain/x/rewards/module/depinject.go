package rewards

import (
	"cosmossdk.io/core/address"
	"cosmossdk.io/core/appmodule"
	"cosmossdk.io/core/store"
	"cosmossdk.io/depinject"
	"cosmossdk.io/depinject/appconfig"
	"github.com/cosmos/cosmos-sdk/codec"
	authtypes "github.com/cosmos/cosmos-sdk/x/auth/types"
	distrkeeper "github.com/cosmos/cosmos-sdk/x/distribution/keeper"
	stakingkeeper "github.com/cosmos/cosmos-sdk/x/staking/keeper"

	compliancekeeper "github.com/saicon-network/saicon/chain/x/compliance/keeper"
	participationkeeper "github.com/saicon-network/saicon/chain/x/participation/keeper"
	"github.com/saicon-network/saicon/chain/x/rewards/keeper"
	"github.com/saicon-network/saicon/chain/x/rewards/types"
	stakeenginekeeper "github.com/saicon-network/saicon/chain/x/stakeengine/keeper"
	validatorregistrykeeper "github.com/saicon-network/saicon/chain/x/validatorregistry/keeper"
)

var _ depinject.OnePerModuleType = AppModule{}

// IsOnePerModuleType implements the depinject.OnePerModuleType interface.
func (AppModule) IsOnePerModuleType() {}

func init() {
	appconfig.Register(
		&types.Module{},
		appconfig.Provide(ProvideModule),
	)
}

type ModuleInputs struct {
	depinject.In

	Config       *types.Module
	StoreService store.KVStoreService
	Cdc          codec.Codec
	AddressCodec address.Codec

	AuthKeeper types.AuthKeeper
	BankKeeper types.BankKeeper
	// Concrete SDK/custom keeper types (mirrors x/participation's depinject
	// approach): depinject provides staking as *stakingkeeper.Keeper and the
	// three SAICON custom keepers by value. Each satisfies the narrow expected-
	// keeper interface NewKeeper accepts, so taking concrete types here gives
	// depinject a unique bind without explicit interface bindings.
	StakingKeeper           *stakingkeeper.Keeper
	ParticipationKeeper     participationkeeper.Keeper
	ValidatorregistryKeeper validatorregistrykeeper.Keeper
	ComplianceKeeper        compliancekeeper.Keeper
	// StakeengineKeeper gives the voting-power preview its validator cap. No
	// cycle: x/stakeengine depends on x/rewards' types only, never its keeper.
	StakeengineKeeper stakeenginekeeper.Keeper
	// DistrKeeper books each validator's epoch reward: commission to the
	// operator, the rest to its delegators (ADR-0011 F3, S10 R1). No cycle:
	// x/distribution takes the auth, bank and staking keepers, never this one.
	DistrKeeper distrkeeper.Keeper
	// ConsensusSet is x/selection's ledger (S11). It depends on x/staking
	// only, so there is no cycle with x/selection.
	ConsensusSet types.ConsensusSetReader
}

type ModuleOutputs struct {
	depinject.Out

	RewardsKeeper keeper.Keeper
	Module        appmodule.AppModule
}

func ProvideModule(in ModuleInputs) ModuleOutputs {
	// default to governance authority if not provided
	authority := authtypes.NewModuleAddress(types.GovModuleName)
	if in.Config.Authority != "" {
		authority = authtypes.NewModuleAddressOrBech32Address(in.Config.Authority)
	}
	k := keeper.NewKeeper(
		in.StoreService,
		in.Cdc,
		in.AddressCodec,
		authority,
		in.AuthKeeper,
		in.BankKeeper,
		in.StakingKeeper,
		in.ParticipationKeeper,
		in.ValidatorregistryKeeper,
		in.ComplianceKeeper,
		in.StakeengineKeeper,
		in.DistrKeeper,
	).WithConsensusSet(in.ConsensusSet)
	m := NewAppModule(in.Cdc, k, in.AuthKeeper, in.BankKeeper)

	return ModuleOutputs{RewardsKeeper: k, Module: m}
}
