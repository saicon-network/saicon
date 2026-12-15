package app

import (
	"cosmossdk.io/depinject"
	"github.com/cosmos/cosmos-sdk/baseapp"

	stakeenginemodulekeeper "github.com/saicon-network/saicon/chain/x/stakeengine/keeper"
)

// commissionRouterConfig gives every keeper that executes messages outside a
// transaction the commission guard around the app's message router (S11,
// v0.12.0): x/gov, x/group and x/authz take a baseapp.MessageRouter from
// depinject, and app/ibc.go hands the same router to the ICA host, the ICA
// controller and the transfer keeper. runtime provides the router as the
// concrete *baseapp.MsgServiceRouter, which baseapp keeps for transactions,
// where the ante handler checks the same messages. depinject would otherwise
// bind the interface to that concrete type; the explicit binding below sends it
// to the guard instead. TestEveryMessageExecutorUsesTheCommissionRouter holds it.
func commissionRouterConfig() depinject.Config {
	return depinject.Configs(
		depinject.Provide(ProvideCommissionRouter),
		depinject.BindInterface(
			"github.com/cosmos/cosmos-sdk/baseapp/baseapp.MessageRouter",
			"github.com/saicon-network/saicon/chain/x/stakeengine/keeper/keeper.CommissionRouter",
		),
	)
}

// ProvideCommissionRouter wraps the app's message router in the commission guard.
func ProvideCommissionRouter(r *baseapp.MsgServiceRouter, k stakeenginemodulekeeper.Keeper) stakeenginemodulekeeper.CommissionRouter {
	return stakeenginemodulekeeper.NewCommissionRouter(r, k)
}
