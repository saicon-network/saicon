package app

import (
	"context"
	"testing"
	"time"

	upgradetypes "cosmossdk.io/x/upgrade/types"
	cmtproto "github.com/cometbft/cometbft/proto/tendermint/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/cosmos/cosmos-sdk/types/module"
	"github.com/stretchr/testify/require"
)

// upgradeBlock runs the upgrade as a node runs it. A v0.11.x state (no field
// 14), blocks finalized on it with the new code, then a scheduled plan whose
// handler runs RunMigrations and upgradeV0120Commission, and a create-validator
// transaction IN the upgrade block.
func upgradeBlock(t *testing.T, roundTripFirst bool) {
	c := newTestChain(t)
	c.setCommission(c.vals[1].val, pct(30), pct(50), pct(40))
	preV0120Stakeengine(t, c)

	// Blocks on the pre-upgrade state: BeginBlock/EndBlock must not choke on a nil ceiling.
	e := c.delegators[1]
	res := c.deliverTx(e, createValidatorMsg(t, e, "E", pct(10), pct(20), pct(1)))
	t.Logf("pre-upgrade create: code=%d log=%s", res.Code, res.Log)
	require.NotEqual(t, uint32(0), res.Code)
	c.nextBlock(time.Second)

	const name = "v0.12.0-probe"
	c.app.UpgradeKeeper.SetUpgradeHandler(name, func(ctx context.Context, _ upgradetypes.Plan, fromVM module.VersionMap) (module.VersionMap, error) {
		vm, err := c.app.ModuleManager.RunMigrations(ctx, c.app.Configurator(), fromVM)
		if err != nil {
			return nil, err
		}
		sctx := sdk.UnwrapSDKContext(ctx)
		if roundTripFirst {
			// Another step reads and rewrites the stakeengine params first: the nil
			// ceiling is stored as 0.
			p, err := c.app.StakeengineKeeper.Params.Get(sctx)
			if err != nil {
				return nil, err
			}
			if err := c.app.StakeengineKeeper.Params.Set(sctx, p); err != nil {
				return nil, err
			}
		}
		return vm, upgradeV0120Commission(sctx, c.app)
	})
	require.NoError(t, c.app.UpgradeKeeper.ScheduleUpgrade(c.ctx(), upgradetypes.Plan{Name: name, Height: c.height + 1}))

	fb := c.nextBlock(time.Second, c.signedTx(e, createValidatorMsg(t, e, "E", pct(10), pct(20), pct(1))))
	require.Len(t, fb.TxResults, 1)
	t.Logf("create in the upgrade block: code=%d log=%s", fb.TxResults[0].Code, fb.TxResults[0].Log)
	require.Equal(t, uint32(0), fb.TxResults[0].Code)
	evs := clampEventsIn(fb.Events)
	t.Logf("clamp events in the upgrade block: %v", evs)
	require.Len(t, evs, 3) // A and C below the floor (0 -> 5), B above the ceiling

	ctx := c.app.NewUncachedContext(false, cmtproto.Header{Height: c.height})
	floor, ceiling, err := c.app.StakeengineKeeper.CommissionBounds(ctx)
	require.NoError(t, err)
	require.True(t, floor.Equal(pct(5)) && ceiling.Equal(pct(20)), "%s %s", floor, ceiling)
	p, err := c.app.StakeengineKeeper.Params.Get(ctx)
	require.NoError(t, err)
	require.NoError(t, p.Validate())
	requireCommission(t, c.commissionOf(c.vals[1].val), pct(20), pct(20), pct(20))
	msg, broken := c.app.StakeengineKeeper.CommissionInvariant(ctx)
	require.False(t, broken, msg)
	for i := 0; i < 3; i++ {
		c.nextBlock(time.Second)
	}
}

func TestCommissionUpgradeThroughARealBlock(t *testing.T)     { upgradeBlock(t, false) }
func TestCommissionUpgradeAfterAParamsRoundTrip(t *testing.T) { upgradeBlock(t, true) }
