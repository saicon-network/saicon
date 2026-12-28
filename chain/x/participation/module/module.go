package participation

import (
	"context"
	"encoding/json"
	"fmt"

	"cosmossdk.io/core/appmodule"
	"cosmossdk.io/core/comet"
	"github.com/cosmos/cosmos-sdk/client"
	"github.com/cosmos/cosmos-sdk/codec"
	codectypes "github.com/cosmos/cosmos-sdk/codec/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/cosmos/cosmos-sdk/types/module"
	"github.com/grpc-ecosystem/grpc-gateway/runtime"
	"google.golang.org/grpc"

	"github.com/saicon-network/saicon/chain/x/participation/keeper"
	"github.com/saicon-network/saicon/chain/x/participation/types"
)

var (
	_ module.AppModuleBasic = (*AppModule)(nil)
	_ module.AppModule      = (*AppModule)(nil) //nolint:staticcheck // the legacy interface is what module.Manager still takes in SDK v0.53
	_ module.HasGenesis     = (*AppModule)(nil)

	_ appmodule.AppModule       = (*AppModule)(nil)
	_ appmodule.HasBeginBlocker = (*AppModule)(nil)
	_ appmodule.HasEndBlocker   = (*AppModule)(nil)
)

// AppModule implements the AppModule interface that defines the inter-dependent methods that modules need to implement
type AppModule struct {
	cdc        codec.Codec
	keeper     keeper.Keeper
	authKeeper types.AuthKeeper
	bankKeeper types.BankKeeper
}

func NewAppModule(
	cdc codec.Codec,
	keeper keeper.Keeper,
	authKeeper types.AuthKeeper,
	bankKeeper types.BankKeeper,
) AppModule {
	return AppModule{
		cdc:        cdc,
		keeper:     keeper,
		authKeeper: authKeeper,
		bankKeeper: bankKeeper,
	}
}

// IsAppModule implements the appmodule.AppModule interface.
func (AppModule) IsAppModule() {}

// Name returns the name of the module as a string.
func (AppModule) Name() string {
	return types.ModuleName
}

// RegisterLegacyAminoCodec registers the amino codec
func (AppModule) RegisterLegacyAminoCodec(*codec.LegacyAmino) {}

// RegisterGRPCGatewayRoutes registers the gRPC Gateway routes for the module.
func (AppModule) RegisterGRPCGatewayRoutes(clientCtx client.Context, mux *runtime.ServeMux) {
	if err := types.RegisterQueryHandlerClient(clientCtx.CmdContext, mux, types.NewQueryClient(clientCtx)); err != nil {
		panic(err)
	}
}

// RegisterInterfaces registers a module's interface types and their concrete implementations as proto.Message.
func (AppModule) RegisterInterfaces(registrar codectypes.InterfaceRegistry) {
	types.RegisterInterfaces(registrar)
}

// RegisterServices registers a gRPC query service to respond to the module-specific gRPC queries
func (am AppModule) RegisterServices(registrar grpc.ServiceRegistrar) error {
	types.RegisterMsgServer(registrar, keeper.NewMsgServerImpl(am.keeper))
	types.RegisterQueryServer(registrar, keeper.NewQueryServerImpl(am.keeper))
	// Store migrations ride on the configurator module.Manager passes as the
	// registrar (cosmossdk.io/core v0.11 has no separate migrations interface).
	if cfg, ok := registrar.(module.Configurator); ok {
		if err := cfg.RegisterMigration(types.ModuleName, 1, keeper.NewMigrator(am.keeper).Migrate1to2); err != nil {
			return err
		}
		if err := cfg.RegisterMigration(types.ModuleName, 2, keeper.NewMigrator(am.keeper).Migrate2to3); err != nil {
			return err
		}
		if err := cfg.RegisterMigration(types.ModuleName, 3, keeper.NewMigrator(am.keeper).Migrate3to4); err != nil {
			return err
		}
	}
	return nil
}

// DefaultGenesis returns a default GenesisState for the module, marshalled to json.RawMessage.
// The default GenesisState need to be defined by the module developer and is primarily used for testing.
func (am AppModule) DefaultGenesis(codec.JSONCodec) json.RawMessage {
	return am.cdc.MustMarshalJSON(types.DefaultGenesis())
}

// ValidateGenesis used to validate the GenesisState, given in its json.RawMessage form.
func (am AppModule) ValidateGenesis(_ codec.JSONCodec, _ client.TxEncodingConfig, bz json.RawMessage) error {
	var genState types.GenesisState
	if err := am.cdc.UnmarshalJSON(bz, &genState); err != nil {
		return fmt.Errorf("failed to unmarshal %s genesis state: %w", types.ModuleName, err)
	}

	return genState.Validate()
}

// InitGenesis performs the module's genesis initialization. It returns no validator updates.
func (am AppModule) InitGenesis(ctx sdk.Context, _ codec.JSONCodec, gs json.RawMessage) {
	var genState types.GenesisState
	// Initialize global index to index in genesis state
	if err := am.cdc.UnmarshalJSON(gs, &genState); err != nil {
		panic(fmt.Errorf("failed to unmarshal %s genesis state: %w", types.ModuleName, err))
	}

	if err := am.keeper.InitGenesis(ctx, genState); err != nil {
		panic(fmt.Errorf("failed to initialize %s genesis state: %w", types.ModuleName, err))
	}
}

// ExportGenesis returns the module's exported genesis state as raw JSON bytes.
func (am AppModule) ExportGenesis(ctx sdk.Context, _ codec.JSONCodec) json.RawMessage {
	genState, err := am.keeper.ExportGenesis(ctx)
	if err != nil {
		panic(fmt.Errorf("failed to export %s genesis state: %w", types.ModuleName, err))
	}

	bz, err := am.cdc.MarshalJSON(genState)
	if err != nil {
		panic(fmt.Errorf("failed to marshal %s genesis state: %w", types.ModuleName, err))
	}

	return bz
}

// ConsensusVersion is a sequence number for state-breaking changes.
//
//   - 1: through v0.10 (the participation store before WARP).
//   - 2: S10, the WARP engine. Migrate1to2 gives the four WARP parameters their
//     defaults; it writes no WARP rows (ruling R9).
//   - 3: S11, Participation Score v2. Migrate2to3 gives the three PS v2
//     parameters their defaults; the new collections start empty.
//   - 4: S12, persistent epoch sequence.
func (AppModule) ConsensusVersion() uint64 { return 4 }

// BeginBlock tallies the previous block's precommit votes into per-validator
// epoch counters by forwarding them to keeper.RecordEpochVotes, which also adds
// each voter's share of the commit's power to its expected proposer turns, and
// counts the block for the proposer its header names (keeper.RecordProposer,
// PS v2 block quality). It reads the last-commit info and the proposer from
// CometInfo (injected by the runtime). A block with no commit (the first) is
// not counted at all, so proposed blocks and expected turns cover the same
// blocks. Errors are logged and swallowed so that an accounting glitch can
// never halt block production.
func (am AppModule) BeginBlock(ctx context.Context) error {
	sdkCtx := sdk.UnwrapSDKContext(ctx)
	ci := sdkCtx.CometInfo()
	if ci == nil {
		return nil
	}
	votes := ci.GetLastCommit().Votes()
	n := votes.Len()
	if n == 0 {
		// genesis / first block: no previous commit to tally.
		return nil
	}
	vs := make([]comet.VoteInfo, 0, n)
	for i := 0; i < n; i++ {
		vs = append(vs, votes.Get(i))
	}
	if err := am.keeper.RecordEpochVotes(ctx, vs); err != nil {
		// Never halt the chain on accounting; log and continue.
		sdkCtx.Logger().Error("participation: RecordEpochVotes failed (swallowed)",
			"height", sdkCtx.BlockHeight(), "err", err)
	}
	if err := am.keeper.RecordProposer(ctx, ci.GetProposerAddress()); err != nil {
		sdkCtx.Logger().Error("participation: RecordProposer failed (swallowed)",
			"height", sdkCtx.BlockHeight(), "err", err)
	}
	return nil
}

// EndBlock contains the logic that is automatically triggered at the end of each block.
//
// It implements the block-based epoch tick (Decision D1 — no time-based
// x/epochs): when the current height is an exact multiple of
// Params.EpochLengthBlocks, it computes the per-validator Participation Score
// snapshot and accumulates Empirical Points for the just-closed epoch.
//
// Error handling (v0.1): a compute error is LOGGED and SWALLOWED (return nil)
// rather than returned, because returning an error from EndBlock halts the
// chain, and a transient participation accounting glitch must not be able to
// stop block production. This deliberately stays soft: the hard fail-loud
// invariant (V-2: EP=0 -> reward=0) is enforced downstream in x/rewards'
// EndBlock, where RewardGateInvariant panics on any breach (WI-016).
func (am AppModule) EndBlock(ctx context.Context) error {
	sdkCtx := sdk.UnwrapSDKContext(ctx)
	h := sdkCtx.BlockHeight()

	p, err := am.keeper.Params.Get(ctx)
	if err != nil {
		sdkCtx.Logger().Error("participation: failed to read params in EndBlock", "height", h, "err", err)
		return nil
	}

	if p.EpochLengthBlocks == 0 || h <= 1 || h%int64(p.EpochLengthBlocks) != 0 {
		return nil
	}

	epochID, err := am.keeper.AdvanceEpoch(ctx, h)
	if err != nil {
		sdkCtx.Logger().Error("participation: failed to advance epoch", "height", h, "err", err)
		return nil
	}
	if err := am.keeper.ComputeEpoch(ctx, epochID); err != nil {
		sdkCtx.Logger().Error("participation: ComputeEpoch failed (swallowed to avoid halt)",
			"height", h, "epoch_id", epochID, "err", err)
		return nil
	}

	// V-7 fail-loud backstop: no PS snapshot may exist for a non-active validator.
	// A breach is a correctness violation (not a transient error) and halts.
	if msg, broken := am.keeper.PSActiveOnlyInvariant(ctx, epochID); broken {
		panic(msg)
	}

	// V-16: every WARP row is well-formed. Checked, not halted, as built: since
	// v0.12.0 x/selection reads WARP, so a breach can distort a block
	// (DEVELOPMENT.md §1.3, V-16); it is logged for the operator.
	if msg, broken := am.keeper.WarpInvariant(ctx); broken {
		sdkCtx.Logger().Error(msg, "height", h, "epoch_id", epochID)
	}
	// V-16b: the epoch's PS v2 snapshots are consistent. Checked, logged, never
	// halted, like V-16.
	if msg, broken := am.keeper.PSv2Invariant(ctx, epochID); broken {
		sdkCtx.Logger().Error(msg, "height", h, "epoch_id", epochID)
	}

	sdkCtx.Logger().Info("participation: epoch computed", "height", h, "epoch_id", epochID)
	return nil
}
