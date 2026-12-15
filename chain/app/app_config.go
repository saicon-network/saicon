package app

import (
	"time"

	runtimev1alpha1 "cosmossdk.io/api/cosmos/app/runtime/v1alpha1"
	appv1alpha1 "cosmossdk.io/api/cosmos/app/v1alpha1"
	authmodulev1 "cosmossdk.io/api/cosmos/auth/module/v1"
	authzmodulev1 "cosmossdk.io/api/cosmos/authz/module/v1"
	bankmodulev1 "cosmossdk.io/api/cosmos/bank/module/v1"
	circuitmodulev1 "cosmossdk.io/api/cosmos/circuit/module/v1"
	consensusmodulev1 "cosmossdk.io/api/cosmos/consensus/module/v1"
	distrmodulev1 "cosmossdk.io/api/cosmos/distribution/module/v1"
	epochsmodulev1 "cosmossdk.io/api/cosmos/epochs/module/v1"
	evidencemodulev1 "cosmossdk.io/api/cosmos/evidence/module/v1"
	feegrantmodulev1 "cosmossdk.io/api/cosmos/feegrant/module/v1"
	genutilmodulev1 "cosmossdk.io/api/cosmos/genutil/module/v1"
	govmodulev1 "cosmossdk.io/api/cosmos/gov/module/v1"
	groupmodulev1 "cosmossdk.io/api/cosmos/group/module/v1"
	nftmodulev1 "cosmossdk.io/api/cosmos/nft/module/v1"
	paramsmodulev1 "cosmossdk.io/api/cosmos/params/module/v1"
	slashingmodulev1 "cosmossdk.io/api/cosmos/slashing/module/v1"
	stakingmodulev1 "cosmossdk.io/api/cosmos/staking/module/v1"
	txconfigv1 "cosmossdk.io/api/cosmos/tx/config/v1"
	upgrademodulev1 "cosmossdk.io/api/cosmos/upgrade/module/v1"
	vestingmodulev1 "cosmossdk.io/api/cosmos/vesting/module/v1"
	"cosmossdk.io/depinject/appconfig"
	_ "cosmossdk.io/x/circuit" // import for side-effects
	circuittypes "cosmossdk.io/x/circuit/types"
	_ "cosmossdk.io/x/evidence" // import for side-effects
	evidencetypes "cosmossdk.io/x/evidence/types"
	"cosmossdk.io/x/feegrant"
	_ "cosmossdk.io/x/feegrant/module" // import for side-effects
	"cosmossdk.io/x/nft"
	_ "cosmossdk.io/x/nft/module" // import for side-effects
	_ "cosmossdk.io/x/upgrade"    // import for side-effects
	upgradetypes "cosmossdk.io/x/upgrade/types"
	"github.com/cosmos/cosmos-sdk/runtime"
	_ "github.com/cosmos/cosmos-sdk/x/auth/tx/config" // import for side-effects
	authtypes "github.com/cosmos/cosmos-sdk/x/auth/types"
	_ "github.com/cosmos/cosmos-sdk/x/auth/vesting" // import for side-effects
	vestingtypes "github.com/cosmos/cosmos-sdk/x/auth/vesting/types"
	"github.com/cosmos/cosmos-sdk/x/authz"
	_ "github.com/cosmos/cosmos-sdk/x/authz/module" // import for side-effects
	_ "github.com/cosmos/cosmos-sdk/x/bank"         // import for side-effects
	banktypes "github.com/cosmos/cosmos-sdk/x/bank/types"
	_ "github.com/cosmos/cosmos-sdk/x/consensus" // import for side-effects
	consensustypes "github.com/cosmos/cosmos-sdk/x/consensus/types"
	_ "github.com/cosmos/cosmos-sdk/x/distribution" // import for side-effects
	distrtypes "github.com/cosmos/cosmos-sdk/x/distribution/types"
	_ "github.com/cosmos/cosmos-sdk/x/epochs" // import for side-effects
	epochstypes "github.com/cosmos/cosmos-sdk/x/epochs/types"
	genutiltypes "github.com/cosmos/cosmos-sdk/x/genutil/types"
	_ "github.com/cosmos/cosmos-sdk/x/gov" // import for side-effects
	govtypes "github.com/cosmos/cosmos-sdk/x/gov/types"
	"github.com/cosmos/cosmos-sdk/x/group"
	_ "github.com/cosmos/cosmos-sdk/x/group/module" // import for side-effects
	_ "github.com/cosmos/cosmos-sdk/x/params"       // import for side-effects
	paramstypes "github.com/cosmos/cosmos-sdk/x/params/types"
	_ "github.com/cosmos/cosmos-sdk/x/slashing" // import for side-effects
	slashingtypes "github.com/cosmos/cosmos-sdk/x/slashing/types"
	_ "github.com/cosmos/cosmos-sdk/x/staking" // import for side-effects
	stakingtypes "github.com/cosmos/cosmos-sdk/x/staking/types"
	icatypes "github.com/cosmos/ibc-go/v10/modules/apps/27-interchain-accounts/types"
	ibctransfertypes "github.com/cosmos/ibc-go/v10/modules/apps/transfer/types"
	ibcexported "github.com/cosmos/ibc-go/v10/modules/core/exported"
	_ "github.com/saicon-network/saicon/chain/x/compliance/module"
	compliancemoduletypes "github.com/saicon-network/saicon/chain/x/compliance/types"
	_ "github.com/saicon-network/saicon/chain/x/delegationrouter/module"
	delegationroutermoduletypes "github.com/saicon-network/saicon/chain/x/delegationrouter/types"
	_ "github.com/saicon-network/saicon/chain/x/entityregistry/module"
	entityregistrymoduletypes "github.com/saicon-network/saicon/chain/x/entityregistry/types"
	_ "github.com/saicon-network/saicon/chain/x/participation/module"
	participationmoduletypes "github.com/saicon-network/saicon/chain/x/participation/types"
	_ "github.com/saicon-network/saicon/chain/x/randomness/module"
	randomnessmoduletypes "github.com/saicon-network/saicon/chain/x/randomness/types"
	_ "github.com/saicon-network/saicon/chain/x/rewards/module"
	rewardsmoduletypes "github.com/saicon-network/saicon/chain/x/rewards/types"
	_ "github.com/saicon-network/saicon/chain/x/selection/module"
	selectionmoduletypes "github.com/saicon-network/saicon/chain/x/selection/types"
	_ "github.com/saicon-network/saicon/chain/x/stakeengine/module"
	stakeenginemoduletypes "github.com/saicon-network/saicon/chain/x/stakeengine/types"
	_ "github.com/saicon-network/saicon/chain/x/validatorregistry/module"
	validatorregistrymoduletypes "github.com/saicon-network/saicon/chain/x/validatorregistry/types"
	"google.golang.org/protobuf/types/known/durationpb"
)

var (
	moduleAccPerms = []*authmodulev1.ModuleAccountPermission{
		{Account: authtypes.FeeCollectorName},
		{Account: distrtypes.ModuleName},
		{Account: stakingtypes.BondedPoolName, Permissions: []string{authtypes.Burner, stakingtypes.ModuleName}},
		{Account: stakingtypes.NotBondedPoolName, Permissions: []string{authtypes.Burner, stakingtypes.ModuleName}},
		{Account: govtypes.ModuleName, Permissions: []string{authtypes.Burner}},
		{Account: nft.ModuleName},
		{Account: ibctransfertypes.ModuleName, Permissions: []string{authtypes.Minter, authtypes.Burner}},
		{Account: icatypes.ModuleName},
		// x/validatorregistry holds no Minter/Burner/Staking: it never mints, burns
		// or delegates — its bank surface is SpendableCoins alone. The permissions were
		// scaffolding, and an unused Minter is a module account that COULD create SCN
		// outside the 21M ceiling.
		{Account: validatorregistrymoduletypes.ModuleName},
		{Account: rewardsmoduletypes.ModuleName, Permissions: []string{authtypes.Minter}},
		// x/stakeengine's account is the stake queue's escrow. No permissions: it
		// never mints, burns or delegates — a fill hands the coins back to the
		// delegator, whose own account delegates them.
		{Account: stakeenginemoduletypes.ModuleName}}

	// blocked account addresses
	blockAccAddrs = []string{
		authtypes.FeeCollectorName,
		distrtypes.ModuleName,
		stakingtypes.BondedPoolName,
		stakingtypes.NotBondedPoolName,
		nft.ModuleName,
		// The stake queue's escrow (V-10): its balance must equal the queue's sum
		// exactly, and a transfer from outside would halt the chain.
		stakeenginemoduletypes.ModuleName,
		// We allow the following module accounts to receive funds:
		// govtypes.ModuleName
	}

	// application configuration (used by depinject)
	appConfig = appconfig.Compose(&appv1alpha1.Config{
		Modules: []*appv1alpha1.ModuleConfig{
			{
				Name: runtime.ModuleName,
				Config: appconfig.WrapAny(&runtimev1alpha1.Module{
					AppName: Name,
					// NOTE: upgrade module is required to be prioritized
					PreBlockers: []string{
						upgradetypes.ModuleName,
						authtypes.ModuleName,
						// x/stakeengine LAST: opens the window in which its staking backstop
						// sleeps through BeginBlock slashing (S7 spec §6.4).
						stakeenginemoduletypes.ModuleName,
					},
					// During begin block slashing happens after distr.BeginBlocker so that
					// there is nothing left over in the validator fee pool, so as to keep the
					// CanWithdrawInvariant invariant.
					// NOTE: staking module is required if HistoricalEntries param > 0
					BeginBlockers: []string{
						// x/rewards runs FIRST: it observes the fee collector so gas revenue can
						// offset issuance (ADR-0011 D2). x/distribution empties the collector
						// every block, so this is the only point at which the revenue is
						// visible. The observation is read-only — nothing downstream changes.
						rewardsmoduletypes.ModuleName,
						distrtypes.ModuleName,
						slashingtypes.ModuleName,
						evidencetypes.ModuleName,
						stakingtypes.ModuleName,
						authz.ModuleName,
						epochstypes.ModuleName,
						// ibc modules
						ibcexported.ModuleName,
						// chain modules
						validatorregistrymoduletypes.ModuleName, compliancemoduletypes.ModuleName, participationmoduletypes.ModuleName,
						// x/stakeengine LAST: its BeginBlocker closes the window PreBlock opened,
						// so every slashing BeginBlocker above runs inside it (S7 spec §6.4).
						stakeenginemoduletypes.ModuleName},
					EndBlockers: []string{
						govtypes.ModuleName,
						stakingtypes.ModuleName,
						feegrant.ModuleName,
						group.ModuleName,
						// chain modules
						validatorregistrymoduletypes.ModuleName, compliancemoduletypes.ModuleName, participationmoduletypes.ModuleName, rewardsmoduletypes.ModuleName,
						// After x/staking (which fires the bond hooks it may hold) and x/participation (an epoch closes before a newly promoted validator starts its first).
						entityregistrymoduletypes.ModuleName,
						// x/stakeengine last: it reads the epoch x/participation just closed, and
						// fills the queue against the bonded total x/staking has settled.
						stakeenginemoduletypes.ModuleName,
						// x/randomness last: its snapshot reads the entities x/entityregistry just promoted and the caps x/stakeengine just recomputed.
						randomnessmoduletypes.ModuleName,
						// x/selection after everything (S11): it rotates in the block x/randomness closes a round, reads
						// the state every module settled, and is the one module that returns validator updates
						// (x/staking's are recorded by the app's wrapper, see app.go).
						selectionmoduletypes.ModuleName},
					// The following is mostly only needed when ModuleName != StoreKey name.
					OverrideStoreKeys: []*runtimev1alpha1.StoreKeyConfig{
						{
							ModuleName: authtypes.ModuleName,
							KvStoreKey: "acc",
						},
					},
					// NOTE: The genutils module must occur after staking so that pools are
					// properly initialized with tokens from genesis accounts.
					// NOTE: The genutils module must also occur after auth so that it can access the params from auth.
					InitGenesis: []string{
						consensustypes.ModuleName,
						authtypes.ModuleName,
						banktypes.ModuleName,
						distrtypes.ModuleName,
						// Before x/staking and x/genutil: gentx validators bond inside InitChain, and the activation gate must already know their entities (spec §7.4).
						entityregistrymoduletypes.ModuleName,
						stakingtypes.ModuleName,
						slashingtypes.ModuleName,
						govtypes.ModuleName,
						genutiltypes.ModuleName,
						evidencetypes.ModuleName,
						authz.ModuleName,
						feegrant.ModuleName,
						vestingtypes.ModuleName,
						nft.ModuleName,
						group.ModuleName,
						upgradetypes.ModuleName,
						circuittypes.ModuleName,
						epochstypes.ModuleName,
						// ibc modules
						ibcexported.ModuleName,
						ibctransfertypes.ModuleName,
						icatypes.ModuleName,
						// chain modules
						validatorregistrymoduletypes.ModuleName, compliancemoduletypes.ModuleName, participationmoduletypes.ModuleName, rewardsmoduletypes.ModuleName,
						// After x/genutil: the first caps are computed from the bonded genesis set.
						stakeenginemoduletypes.ModuleName,
						delegationroutermoduletypes.ModuleName,
						// Round 1 is created here and scheduled by the first EndBlock; nothing it reads is needed yet, so it simply follows its dependencies.
						randomnessmoduletypes.ModuleName,
						// After x/staking and x/genutil: the mirror starts as the set InitChain gives CometBFT.
						selectionmoduletypes.ModuleName},
				}),
			},
			{
				Name: authtypes.ModuleName,
				Config: appconfig.WrapAny(&authmodulev1.Module{
					Bech32Prefix:                AccountAddressPrefix,
					ModuleAccountPermissions:    moduleAccPerms,
					EnableUnorderedTransactions: true,
					// By default modules authority is the governance module. This is configurable with the following:
					// Authority: "group", // A custom module authority can be set using a module name
					// Authority: "cosmos1cwwv22j5ca08ggdv9c2uky355k908694z577tv", // or a specific address
				}),
			},
			{
				Name:   vestingtypes.ModuleName,
				Config: appconfig.WrapAny(&vestingmodulev1.Module{}),
			},
			{
				Name: banktypes.ModuleName,
				Config: appconfig.WrapAny(&bankmodulev1.Module{
					BlockedModuleAccountsOverride: blockAccAddrs,
				}),
			},
			// x/selection before x/staking and x/slashing (S11): depinject resolves
			// the explicit binding of x/slashing's StakingKeeper (AppConfig, app.go)
			// when x/slashing's provider is registered, so the binding's target,
			// which x/selection provides, must already be registered then; and it
			// is interface-typed, so registering it before x/staking keeps
			// x/staking's keeper out of its implicit match.
			{
				Name:   selectionmoduletypes.ModuleName,
				Config: appconfig.WrapAny(&selectionmoduletypes.Module{}),
			},
			{
				Name:   stakingtypes.ModuleName,
				Config: appconfig.WrapAny(&stakingmodulev1.Module{}),
			},
			{
				Name:   slashingtypes.ModuleName,
				Config: appconfig.WrapAny(&slashingmodulev1.Module{}),
			},
			{
				Name:   "tx",
				Config: appconfig.WrapAny(&txconfigv1.Config{}),
			},
			{
				Name:   genutiltypes.ModuleName,
				Config: appconfig.WrapAny(&genutilmodulev1.Module{}),
			},
			{
				Name:   authz.ModuleName,
				Config: appconfig.WrapAny(&authzmodulev1.Module{}),
			},
			{
				Name:   upgradetypes.ModuleName,
				Config: appconfig.WrapAny(&upgrademodulev1.Module{}),
			},
			{
				Name:   distrtypes.ModuleName,
				Config: appconfig.WrapAny(&distrmodulev1.Module{}),
			},
			{
				Name:   evidencetypes.ModuleName,
				Config: appconfig.WrapAny(&evidencemodulev1.Module{}),
			},
			{
				Name: group.ModuleName,
				Config: appconfig.WrapAny(&groupmodulev1.Module{
					MaxExecutionPeriod: durationpb.New(time.Second * 1209600),
					MaxMetadataLen:     255,
				}),
			},
			{
				Name:   nft.ModuleName,
				Config: appconfig.WrapAny(&nftmodulev1.Module{}),
			},
			{
				Name:   feegrant.ModuleName,
				Config: appconfig.WrapAny(&feegrantmodulev1.Module{}),
			},
			{
				Name:   govtypes.ModuleName,
				Config: appconfig.WrapAny(&govmodulev1.Module{}),
			},
			{
				Name:   consensustypes.ModuleName,
				Config: appconfig.WrapAny(&consensusmodulev1.Module{}),
			},
			{
				Name:   circuittypes.ModuleName,
				Config: appconfig.WrapAny(&circuitmodulev1.Module{}),
			},
			{
				Name:   paramstypes.ModuleName,
				Config: appconfig.WrapAny(&paramsmodulev1.Module{}),
			},
			{
				Name:   epochstypes.ModuleName,
				Config: appconfig.WrapAny(&epochsmodulev1.Module{}),
			},
			{
				Name:   validatorregistrymoduletypes.ModuleName,
				Config: appconfig.WrapAny(&validatorregistrymoduletypes.Module{}),
			}, {
				Name:   compliancemoduletypes.ModuleName,
				Config: appconfig.WrapAny(&compliancemoduletypes.Module{}),
			}, {
				Name:   participationmoduletypes.ModuleName,
				Config: appconfig.WrapAny(&participationmoduletypes.Module{}),
			}, {
				Name:   rewardsmoduletypes.ModuleName,
				Config: appconfig.WrapAny(&rewardsmoduletypes.Module{}),
			}, {
				Name:   stakeenginemoduletypes.ModuleName,
				Config: appconfig.WrapAny(&stakeenginemoduletypes.Module{}),
			}, {
				Name:   entityregistrymoduletypes.ModuleName,
				Config: appconfig.WrapAny(&entityregistrymoduletypes.Module{}),
			}, {
				Name:   delegationroutermoduletypes.ModuleName,
				Config: appconfig.WrapAny(&delegationroutermoduletypes.Module{}),
			}, {
				Name:   randomnessmoduletypes.ModuleName,
				Config: appconfig.WrapAny(&randomnessmoduletypes.Module{}),
			}},
	})
)
