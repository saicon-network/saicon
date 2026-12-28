package app

import (
	"testing"

	"cosmossdk.io/math"
	govv1 "github.com/cosmos/cosmos-sdk/x/gov/types/v1"
	pk "github.com/saicon-network/saicon/chain/x/participation/keeper"
	pt "github.com/saicon-network/saicon/chain/x/participation/types"
	"github.com/stretchr/testify/require"
)

func (c *testChain) setEpochGrid(length uint64) {
	k := c.app.ParticipationKeeper
	ctx := c.ctx()
	p, err := k.Params.Get(ctx)
	require.NoError(c.t, err)
	p.EpochLengthBlocks = length
	require.NoError(c.t, k.Params.Set(ctx, p))
}

func TestEpochSequence(t *testing.T) {
	for _, tc := range []struct {
		name    string
		restart bool
	}{{"raise", false}, {"restart", true}} {
		t.Run(tc.name, func(t *testing.T) {
			c := newTestChain(t, withFastRounds(), withDoubleSignReady())
			c.runTo(20)
			for id := uint64(1); id <= 4; id++ {
				_, found, err := c.app.ParticipationKeeper.GetSnapshot(c.ctx(), id, c.vals[2].val)
				require.NoError(t, err)
				require.True(t, found)
			}
			c.doubleSign(2)
			c.runTo(25)
			if tc.restart {
				c = c.restart()
				c.runTo(15)
			} else {
				c.setEpochGrid(10)
				c.runTo(50)
			}
			for id := uint64(6); id <= 8; id++ {
				_, found, err := c.app.ParticipationKeeper.GetSnapshot(c.ctx(), id, c.vals[0].val)
				require.NoError(t, err)
				require.True(t, found)
			}
		})
	}
}

func TestEpochGridChanges(t *testing.T) {
	c := newTestChain(t, withFastRounds(), withDoubleSignReady())
	c.fundGov()
	c.runTo(27)
	k := c.app.ParticipationKeeper
	p, err := k.Params.Get(c.ctx())
	require.NoError(t, err)
	p.EpochLengthBlocks = 10
	p.EpDecay = math.LegacyMustNewDecFromStr("0.1")
	status, reason, _ := c.runGovProposal(&pt.MsgUpdateParams{Authority: c.govAddr().String(), Params: p})
	require.Equal(t, govv1.StatusPassed, status, reason)
	require.Equal(t, int64(30), c.height)
	check := func(id uint64, h int64) {
		t.Helper()
		s, err := k.EpochState.Get(c.ctx())
		require.NoError(t, err)
		require.Equal(t, pt.EpochState{LastClosedEpoch: id, LastCloseHeight: h}, s)
	}
	check(6, 30)
	c.runTo(31)
	c.setEpochGrid(20)
	c.runTo(32)
	c.setEpochGrid(12)
	c.runTo(36)
	check(7, 36)
	before, found, err := k.GetEP(c.ctx(), c.vals[0].val)
	require.NoError(t, err)
	require.True(t, found)
	c.setEpochGrid(5)
	c.runTo(40)
	check(8, 40)
	after, found, err := k.GetEP(c.ctx(), c.vals[0].val)
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, before.AccumulatedEp.AddRaw(1), after.AccumulatedEp)
}

func TestLegacyRewardOnlyEpoch(t *testing.T) {
	c := newTestChain(t, withFastRounds(), withDoubleSignReady())
	c.runTo(20)
	k := c.app.ParticipationKeeper
	ctx := c.ctx()
	// A failed scoring pass can leave a reward decision without a score.
	row, ok, err := c.app.RewardsKeeper.GetRewardSnapshot(ctx, 4, c.vals[0].val)
	require.NoError(t, err)
	require.True(t, ok)
	row.EpochId = 5
	require.NoError(t, c.app.RewardsKeeper.SetRewardSnapshot(ctx, 5, c.vals[0].val, row))
	require.NoError(t, k.EpochState.Remove(ctx))
	f := c.restart()
	id, err := f.app.ParticipationKeeper.LastClosedEpoch(f.ctx())
	require.NoError(t, err)
	require.Equal(t, uint64(5), id)
}

func TestHistoricalQueriesAndExport(t *testing.T) {
	c := newTestChain(t, withFastRounds())
	c.runTo(12)
	k := c.app.ParticipationKeeper
	ctx := c.ctx()
	require.NoError(t, k.EpochState.Remove(ctx))
	res, err := pk.NewQueryServerImpl(k).Params(ctx, &pt.QueryParamsRequest{})
	require.NoError(t, err)
	require.Equal(t, uint64(2), res.LastClosedEpoch)
	_, err = c.app.RewardsKeeper.VotingPowerPreview(ctx)
	require.NoError(t, err)
	_, err = c.app.ExportAppStateAndValidators(false, nil, nil)
	require.NoError(t, err)
}
