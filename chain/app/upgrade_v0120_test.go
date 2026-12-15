package app

import (
	"testing"
	"time"

	upgradetypes "cosmossdk.io/x/upgrade/types"
	"github.com/stretchr/testify/require"

	vrtypes "github.com/saicon-network/saicon/chain/x/validatorregistry/types"
)

// v0.12.0 (ADR-0017): the registry moves to consensus version 2 through a no-op
// migration, and the upgrade changes no record — a legacy lock-up keeps its
// recorded expiry byte for byte.
func TestUpgradeV0120LeavesEveryRecordAsItWas(t *testing.T) {
	c := newTestChain(t)
	require.True(t, c.app.UpgradeKeeper.HasHandler(UpgradeV0120))
	require.Equal(t, uint64(2), c.app.ModuleManager.GetVersionMap()[vrtypes.ModuleName])

	ctx := c.ctx()
	vm, err := c.app.UpgradeKeeper.GetModuleVersionMap(ctx)
	require.NoError(t, err)
	vm[vrtypes.ModuleName] = 1 // as v0.11.x left it
	require.NoError(t, c.app.UpgradeKeeper.SetModuleVersionMap(ctx, vm))

	store := ctx.KVStore(c.app.GetKey(vrtypes.StoreKey))
	before := map[string][]byte{}
	it := store.Iterator(nil, nil)
	for ; it.Valid(); it.Next() {
		before[string(it.Key())] = append([]byte(nil), it.Value()...)
	}
	require.NoError(t, it.Close())
	require.NotEmpty(t, before)

	plan := upgradetypes.Plan{Name: UpgradeV0120, Height: c.height + 1}
	require.NoError(t, c.app.UpgradeKeeper.ScheduleUpgrade(ctx, plan))
	c.nextBlock(time.Second)

	ctx = c.ctx()
	_, err = c.app.UpgradeKeeper.GetUpgradePlan(ctx)
	require.Error(t, err, "the plan must be cleared once applied")
	vm, err = c.app.UpgradeKeeper.GetModuleVersionMap(ctx)
	require.NoError(t, err)
	require.Equal(t, uint64(2), vm[vrtypes.ModuleName])

	for _, v := range c.vals {
		md, found, err := c.app.ValidatorregistryKeeper.GetValidatorMetadata(ctx, v.val)
		require.NoError(t, err)
		require.True(t, found)
		require.Nil(t, md.Exit)
		require.Equal(t, int64(lockupSeconds), md.LockupDurationSeconds, "the legacy lock-up is kept")
	}
	after := map[string][]byte{}
	it = ctx.KVStore(c.app.GetKey(vrtypes.StoreKey)).Iterator(nil, nil)
	for ; it.Valid(); it.Next() {
		after[string(it.Key())] = append([]byte(nil), it.Value()...)
	}
	require.NoError(t, it.Close())
	require.Equal(t, before, after, "the registry store is byte-identical")
}
