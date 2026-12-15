package app

import (
	"fmt"

	sdk "github.com/cosmos/cosmos-sdk/types"

	stakeenginetypes "github.com/saicon-network/saicon/chain/x/stakeengine/types"
)

// upgradeV0120Commission is the commission part of the v0.12.0 upgrade (S11):
// validator commission within governed bounds. It writes the DevNet's bounds
// and clamps every validator into them:
//
//   - the ceiling, x/stakeengine's new max_commission_rate, is set to 20%
//     (DefaultMaxCommissionRate); params stored before v0.12.0 carry no value;
//   - the floor, x/staking's own min_commission_rate, is raised to 5%
//     (PolicyMinCommissionRate) when it is lower, and a floor above its limit
//     (15%) is brought down to the limit; a floor already inside [5%, 15%] is a
//     governance decision and is kept;
//   - every validator outside [floor, ceiling] is clamped into it by
//     Keeper.ClampCommissions: the rate into the range, the max rate down to the
//     ceiling (or up to the floor), the max change rate down to the max rate, the
//     update time kept. A commission_clamped event, reason "upgrade", records
//     each validator it changes.
//
// It runs in the upgrade block's PreBlock, before or after the module
// migrations, and writes through a cache context, so it is all or nothing; an
// error halts the upgrade. Until it runs, the stored params carry no ceiling and
// every commission check fails closed, so a step that validates the whole
// stakeengine params must run after it. It then checks
// the bounds invariant on the result. Run twice, it changes nothing the second
// time. It writes x/staking's validators directly, so no staking hook can refuse
// it.
func upgradeV0120Commission(ctx sdk.Context, app *App) error {
	cache, write := ctx.CacheContext()
	se := app.StakeengineKeeper

	params, err := se.Params.Get(cache)
	if err != nil {
		return fmt.Errorf("v0.12.0: reading the stakeengine params: %w", err)
	}
	params.MaxCommissionRate = stakeenginetypes.DefaultMaxCommissionRate()
	// Only the field written here is validated: another v0.12.0 step may add
	// stakeengine params of its own, and this function must not depend on
	// whether it ran first.
	if err := stakeenginetypes.ValidateCommissionCeiling(params.MaxCommissionRate); err != nil {
		return fmt.Errorf("v0.12.0: the commission ceiling is invalid: %w", err)
	}
	if err := se.Params.Set(cache, params); err != nil {
		return fmt.Errorf("v0.12.0: writing the stakeengine params: %w", err)
	}

	sp, err := app.StakingKeeper.GetParams(cache)
	if err != nil {
		return fmt.Errorf("v0.12.0: reading the staking params: %w", err)
	}
	from := sp.MinCommissionRate
	if policy := stakeenginetypes.PolicyMinCommissionRate(); from.IsNil() || from.LT(policy) {
		sp.MinCommissionRate = policy
	}
	if limit := stakeenginetypes.CommissionFloorLimit(); sp.MinCommissionRate.GT(limit) {
		sp.MinCommissionRate = limit
	}
	// SetParams does not validate.
	if err := sp.Validate(); err != nil {
		return fmt.Errorf("v0.12.0: the staking params are invalid: %w", err)
	}
	if err := app.StakingKeeper.SetParams(cache, sp); err != nil {
		return fmt.Errorf("v0.12.0: writing the staking params: %w", err)
	}

	n, err := se.ClampCommissions(cache, stakeenginetypes.ClampReasonUpgrade)
	if err != nil {
		return fmt.Errorf("v0.12.0: clamping the validators' commissions: %w", err)
	}
	if msg, broken := se.CommissionInvariant(cache); broken {
		return fmt.Errorf("v0.12.0: %s", msg)
	}
	write()
	ctx.Logger().Info("v0.12.0: commission bounds in force",
		"floor", sp.MinCommissionRate.String(), "floor_before", from.String(),
		"ceiling", params.MaxCommissionRate.String(), "validators_clamped", fmt.Sprint(n))
	return nil
}
