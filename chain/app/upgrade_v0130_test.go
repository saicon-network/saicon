package app

import (
	"testing"
	"time"

	upgradetypes "cosmossdk.io/x/upgrade/types"
	pt "github.com/saicon-network/saicon/chain/x/participation/types"
	"github.com/stretchr/testify/require"
)

func TestUpgradeV0130(t *testing.T) {
	for _, h := range []int64{14, 15, 16} {
		c := newTestChain(t, withFastRounds(), withDoubleSignReady())
		require.True(t, c.app.UpgradeKeeper.HasHandler("v0.13.0"))
		c.runTo(h - 1)
		ctx := c.ctx()
		vm, err := c.app.UpgradeKeeper.GetModuleVersionMap(ctx)
		require.NoError(t, err)
		vm[pt.ModuleName] = 3
		require.NoError(t, c.app.UpgradeKeeper.SetModuleVersionMap(ctx, vm))
		k := c.app.ParticipationKeeper
		require.NoError(t, k.EpochState.Remove(ctx))
		before, ok, err := k.GetSnapshot(ctx, 2, c.vals[0].val)
		require.NoError(t, err)
		require.True(t, ok)
		require.NoError(t, c.app.UpgradeKeeper.ScheduleUpgrade(ctx, upgradetypes.Plan{Name: "v0.13.0", Height: h}))
		c.nextBlock(time.Second)
		vm, err = c.app.UpgradeKeeper.GetModuleVersionMap(c.ctx())
		require.NoError(t, err)
		require.Equal(t, uint64(4), vm[pt.ModuleName])
		s, err := k.EpochState.Get(c.ctx())
		require.NoError(t, err)
		require.Equal(t, h/5*5, s.LastCloseHeight)
		require.Equal(t, uint64(h/5), s.LastClosedEpoch)
		c.runTo(20)
		after, ok, err := k.GetSnapshot(c.ctx(), 2, c.vals[0].val)
		require.NoError(t, err)
		require.True(t, ok)
		require.Equal(t, before, after)
		for id := uint64(3); id <= 4; id++ {
			r, ok, err := c.app.RewardsKeeper.GetRewardSnapshot(c.ctx(), id, c.vals[0].val)
			require.NoError(t, err)
			require.True(t, ok)
			require.True(t, r.Eligible, r.Reason)
			require.NotEmpty(t, r.Amount)
		}
	}
}

func TestExhaustedEpochCaps(t *testing.T) {
	c := newTestChain(t, withFastRounds())
	ctx := c.ctx()
	store := c.app.StakeengineKeeper.CapState
	caps, err := store.Get(ctx)
	require.NoError(t, err)
	caps.Epoch = ^uint64(0)
	require.NoError(t, store.Set(ctx, caps))
	require.ErrorContains(t, c.app.reconcileEpochHistory(ctx, 2), "exhausted")
}
