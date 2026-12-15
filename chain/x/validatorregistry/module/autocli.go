package validatorregistry

import (
	autocliv1 "cosmossdk.io/api/cosmos/autocli/v1"

	"github.com/saicon-network/saicon/chain/x/validatorregistry/types"
)

// AutoCLIOptions implements the autocli.HasAutoCLIConfig interface.
func (am AppModule) AutoCLIOptions() *autocliv1.ModuleOptions {
	return &autocliv1.ModuleOptions{
		Query: &autocliv1.ServiceCommandDescriptor{
			Service: types.Query_serviceDesc.ServiceName,
			RpcCommandOptions: []*autocliv1.RpcCommandOptions{
				{
					RpcMethod: "Params",
					Use:       "params",
					Short:     "Shows the parameters of the module",
				},
				{
					RpcMethod:      "Validator",
					Use:            "validator [validator-address]",
					Short:          "Query SAICON metadata for a single validator",
					PositionalArgs: []*autocliv1.PositionalArgDescriptor{{ProtoField: "validator_address"}},
				},
				{
					RpcMethod: "Validators",
					Use:       "list-validators",
					Short:     "List validators, optionally filtered by --status-filter (e.g. active)",
				},
				{
					RpcMethod: "PendingExits",
					Use:       "pending-exits",
					Short:     "List the validators leaving at the next epoch boundary, in processing order",
				},
				{
					RpcMethod: "HeldExits",
					Use:       "held-exits",
					Short:     "List the exited validators whose own stake is held, with the time it comes back (T0 + 50 days)",
				},
			},
		},
		Tx: &autocliv1.ServiceCommandDescriptor{
			Service:              types.Msg_serviceDesc.ServiceName,
			EnhanceCustomCommand: true, // only required if you want to use the custom command
			RpcCommandOptions: []*autocliv1.RpcCommandOptions{
				{
					RpcMethod: "UpdateParams",
					Skip:      true, // skipped because authority gated
				},
				{
					RpcMethod: "RegisterValidator",
					Use:       "register-validator",
					Short:     "Register the signer as an SAICON validator (enters bonding)",
				},
				{
					RpcMethod: "RequestExit",
					Use:       "request-exit",
					Short:     "Ask to leave the validator set at the next epoch boundary",
					Long:      "Ask for the signer's validator to leave the set. The exit takes effect in the first block after the next safe participation epoch boundary (T0), where the chain undelegates all of the operator's own stake; it cannot be withdrawn. The operator address is taken from --from.",
				},
			},
		},
	}
}
