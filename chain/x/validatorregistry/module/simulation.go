package validatorregistry

import (
	"math/rand"

	"github.com/cosmos/cosmos-sdk/baseapp"
	"github.com/cosmos/cosmos-sdk/client"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/cosmos/cosmos-sdk/types/module"
	simtypes "github.com/cosmos/cosmos-sdk/types/simulation"
	"github.com/cosmos/cosmos-sdk/x/simulation"

	"github.com/saicon-network/saicon/chain/x/validatorregistry/keeper"
	"github.com/saicon-network/saicon/chain/x/validatorregistry/types"
)

// weightMsgRequestExit is how often the simulation asks a validator to leave.
const weightMsgRequestExit = 5

// GenerateGenesisState creates a randomized GenState of the module.
func (AppModule) GenerateGenesisState(simState *module.SimulationState) {
	accs := make([]string, len(simState.Accounts))
	for i, acc := range simState.Accounts {
		accs[i] = acc.Address.String()
	}
	validatorregistryGenesis := types.GenesisState{
		Params: types.DefaultParams(),
	}
	simState.GenState[types.ModuleName] = simState.Cdc.MustMarshalJSON(&validatorregistryGenesis)
}

// RegisterStoreDecoder registers a decoder.
func (am AppModule) RegisterStoreDecoder(_ simtypes.StoreDecoderRegistry) {}

// WeightedOperations returns the all the gov module operations with their respective weights.
func (am AppModule) WeightedOperations(simState module.SimulationState) []simtypes.WeightedOperation {
	return []simtypes.WeightedOperation{
		simulation.NewWeightedOperation(weightMsgRequestExit,
			simulateMsgRequestExit(simState.TxConfig, am.keeper, am.authKeeper, am.bankKeeper)),
	}
}

// simulateMsgRequestExit has the operator of a random registered validator ask
// to leave (ADR-0017). The request is first tried against the message server in
// a cache context, so a validator that is locked, already leaving or has nothing
// to exit is a no-op rather than a failed transaction.
func simulateMsgRequestExit(txCfg client.TxConfig, k keeper.Keeper, ak types.AuthKeeper, bk types.BankKeeper) simtypes.Operation {
	return func(r *rand.Rand, app *baseapp.BaseApp, ctx sdk.Context, accs []simtypes.Account, _ string) (simtypes.OperationMsg, []simtypes.FutureOperation, error) {
		msgType := sdk.MsgTypeURL(&types.MsgRequestExit{})
		var ops []simtypes.Account
		err := k.IterateValidatorMetadata(ctx, func(addr sdk.ValAddress, _ types.ValidatorMetadata) bool {
			if acc, ok := simtypes.FindAccount(accs, sdk.AccAddress(addr)); ok {
				ops = append(ops, acc)
			}
			return false
		})
		if err != nil {
			return simtypes.NoOpMsg(types.ModuleName, msgType, "registry not readable"), nil, err
		}
		if len(ops) == 0 {
			return simtypes.NoOpMsg(types.ModuleName, msgType, "no validator operated by a simulation account"), nil, nil
		}
		op := ops[r.Intn(len(ops))]
		msg := &types.MsgRequestExit{Operator: op.Address.String()}
		cache, _ := ctx.CacheContext()
		if _, err := keeper.NewMsgServerImpl(k).RequestExit(cache, msg); err != nil {
			return simtypes.NoOpMsg(types.ModuleName, msgType, err.Error()), nil, nil
		}
		return simulation.GenAndDeliverTxWithRandFees(simulation.OperationInput{
			R:             r,
			App:           app,
			TxGen:         txCfg,
			Msg:           msg,
			Context:       ctx,
			SimAccount:    op,
			AccountKeeper: ak,
			Bankkeeper:    bk,
			ModuleName:    types.ModuleName,
		})
	}
}

// ProposalMsgs returns msgs used for governance proposals for simulations.
func (am AppModule) ProposalMsgs(simState module.SimulationState) []simtypes.WeightedProposalMsg {
	return []simtypes.WeightedProposalMsg{}
}
