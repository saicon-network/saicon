package participation

import (
	"cosmossdk.io/core/address"
	"cosmossdk.io/core/appmodule"
	"cosmossdk.io/core/store"
	"cosmossdk.io/depinject"
	"cosmossdk.io/depinject/appconfig"
	"github.com/cosmos/cosmos-sdk/codec"
	authtypes "github.com/cosmos/cosmos-sdk/x/auth/types"
	govkeeper "github.com/cosmos/cosmos-sdk/x/gov/keeper"
	govtypes "github.com/cosmos/cosmos-sdk/x/gov/types"
	stakingkeeper "github.com/cosmos/cosmos-sdk/x/staking/keeper"

	"github.com/saicon-network/saicon/chain/x/participation/keeper"
	"github.com/saicon-network/saicon/chain/x/participation/types"
)

var _ depinject.OnePerModuleType = AppModule{}

// IsOnePerModuleType implements the depinject.OnePerModuleType interface.
func (AppModule) IsOnePerModuleType() {}

func init() {
	appconfig.Register(
		&types.Module{},
		appconfig.Provide(ProvideModule),
		appconfig.Invoke(InvokeSetGovKeeper),
	)
}

type ModuleInputs struct {
	depinject.In

	Config       *types.Module
	StoreService store.KVStoreService
	Cdc          codec.Codec
	AddressCodec address.Codec

	AuthKeeper              types.AuthKeeper
	BankKeeper              types.BankKeeper
	ValidatorregistryKeeper types.ValidatorregistryKeeper
	// Concrete SDK keeper type (approach (a)): depinject provides staking as
	// *stakingkeeper.Keeper. It satisfies the narrow types.StakingKeeper
	// interface that NewKeeper accepts, so taking the concrete type here avoids
	// needing an explicit interface binding.
	StakingKeeper *stakingkeeper.Keeper
	// ConsensusSet is x/selection's ledger (S11). It depends on x/staking
	// only, so there is no cycle with x/selection, which reads this keeper.
	ConsensusSet types.ConsensusSetReader
}

type ModuleOutputs struct {
	depinject.Out

	ParticipationKeeper keeper.Keeper
	Module              appmodule.AppModule
	// GovHooks records each vote by a validator operator account at vote time:
	// x/gov deletes its votes at tally (ADR-0009 open question 2).
	GovHooks govtypes.GovHooksWrapper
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
		in.ValidatorregistryKeeper,
		in.StakingKeeper,
		nil, // the x/gov view is set by InvokeSetGovKeeper
	).WithConsensusSet(in.ConsensusSet)
	m := NewAppModule(in.Cdc, k, in.AuthKeeper, in.BankKeeper)

	return ModuleOutputs{
		ParticipationKeeper: k,
		Module:              m,
		GovHooks:            govtypes.GovHooksWrapper{GovHooks: k.GovHooks()},
	}
}

// GovInputs is what InvokeSetGovKeeper takes.
type GovInputs struct {
	depinject.In

	ParticipationKeeper keeper.Keeper
	// GovKeeper feeds the PS v2 governance signal (S11): which proposals are
	// in their voting period, and whether a proposal still exists. Read only;
	// the votes themselves arrive through the GovHooks above.
	GovKeeper *govkeeper.Keeper
}

// InvokeSetGovKeeper gives the keeper its x/gov view once both are built.
// x/gov cannot be an input of ProvideModule: it takes the app's message
// router, which the S11 commission guard wraps around x/stakeengine's keeper,
// and x/stakeengine takes this module's keeper. An invoker runs after every
// provider, so the cycle does not arise; every copy of the keeper shares the
// view (Keeper.SetGovKeeper).
func InvokeSetGovKeeper(in GovInputs) {
	in.ParticipationKeeper.SetGovKeeper(keeper.NewGovView(in.GovKeeper))
}
