package app

import (
	sdk "github.com/cosmos/cosmos-sdk/types"

	selectiontypes "github.com/saicon-network/saicon/chain/x/selection/types"
)

// storeUpgradesV0120Selection lists the store x/selection adds at v0.12.0.
// The v0.12.0 store loader must add it with the other S11 stores.
func storeUpgradesV0120Selection() []string {
	return []string{selectiontypes.StoreKey}
}

// upgradeV0120Selection is x/selection's part of the v0.12.0 upgrade (S11
// design R5, R6). The v0.12.0 handler calls it after the module migrations,
// which give the new store its default genesis: it writes the upgrade params
// (the defaults, with min_seats 1 because the DevNet's bonded set is one
// validator), starts in stock mode with the mirror equal to the set CometBFT
// holds, seeds the stock-power history with it, and marks every round
// x/randomness already closed as processed. The first selected set is the
// first round that closes after the upgrade with a snapshot taken after it.
//
// It does not touch x/staking or any other module, so the set CometBFT holds
// is unchanged at the upgrade block: the chain keeps signing with the stock
// set until that rotation.
func upgradeV0120Selection(ctx sdk.Context, app *App) error {
	params := selectiontypes.DefaultParams()
	params.MinSeats = selectiontypes.UpgradeMinSeats
	if err := app.SelectionKeeper.InitAtUpgrade(ctx, params); err != nil {
		return err
	}
	state, err := app.SelectionKeeper.State.Get(ctx)
	if err != nil {
		return err
	}
	n := 0
	if err := app.SelectionLedger.Mirror.Walk(ctx, nil, func([]byte, selectiontypes.ConsensusValidator) (bool, error) {
		n++
		return false, nil
	}); err != nil {
		return err
	}
	ctx.Logger().Info("v0.12.0: x/selection in stock mode",
		"consensus_validators", n, "last_round", state.LastRound,
		"ranking_seats", params.RankingSeats, "lottery_seats", params.LotterySeats,
		"min_seats", params.MinSeats, "max_power_change", params.MaxPowerChange.String())
	return nil
}
