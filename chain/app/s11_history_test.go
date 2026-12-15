package app

import (
	"testing"
	"time"

	"cosmossdk.io/collections"
	"cosmossdk.io/math"
	storetypes "cosmossdk.io/store/types"
	abci "github.com/cometbft/cometbft/abci/types"
	cryptocodec "github.com/cosmos/cosmos-sdk/crypto/codec"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"

	selectiontypes "github.com/saicon-network/saicon/chain/x/selection/types"
)

// downtimeSlash runs a selected chain in which C's node goes off at block 44,
// until x/slashing slashes C for downtime through its real BeginBlocker, and
// returns the height of that block, the tokens C lost in it and C's power in
// CometBFT. delegateAt > 0 puts a 1,000 SCN delegation to C into that block.
func downtimeSlash(t *testing.T, delegateAt int64) (int64, math.Int, int64) {
	t.Helper()
	c := newTestChain(t, withDoubleSignReady(), withFastRounds(), withSelection(2, 1, 1, "0.33"))
	c.comet.signing = true
	c.selectAtForty()
	c.runTo(43)
	ctx := c.ctx()
	sp, err := c.app.SlashingKeeper.GetParams(ctx)
	require.NoError(t, err)
	sp.SignedBlocksWindow = 8
	sp.MinSignedPerWindow = math.LegacyMustNewDecFromStr("0.5")
	sp.SlashFractionDowntime = math.LegacyMustNewDecFromStr("0.01")
	require.NoError(t, c.app.SlashingKeeper.SetParams(ctx, sp))
	power := c.comet.power("C")
	require.NotEqual(t, int64(stockPower), power, "C's CometBFT power is its VP power, not its stock power")
	c.comet.setOffline("C", true)

	delegated := delegateAt == 0
	for n := 0; n < 30; n++ {
		var txs [][]byte
		if c.height+1 == delegateAt {
			d := c.delegators[0]
			delegated = true
			txs = append(txs, c.signedTx(d, msgDelegate(d.addr.String(), c.vals[2].val.String(), scnInt(1_000))))
		}
		before := c.tokens(c.ctx(), c.vals[2].val)
		res := c.nextBlock(time.Second, txs...)
		for _, r := range res.TxResults {
			require.Equal(t, uint32(0), r.Code, r.Log)
		}
		after := c.tokens(c.ctx(), c.vals[2].val)
		for _, ev := range res.Events {
			if ev.Type == "slash" {
				require.True(t, delegated, "the delegation block was never reached")
				// The tokens moved in this block only by the slash: the
				// delegation, if any, was earlier.
				return c.height, before.Sub(after), power
			}
		}
	}
	t.Fatal("no downtime slash in 30 blocks")
	return 0, math.Int{}, 0
}

// A downtime slash burns its fraction of the stock power the validator had
// in the set that signed the block before the infraction, as x/staking's
// own set would, not of the VP power CometBFT reported: x/slashing passes
// the commit's power with distribution height H-2, and the ledger converts
// it. A delegation in block H-2 takes effect in CometBFT at H, so the set that
// signed H-1 still had the old power; one in H-3 takes effect at H-1.
func TestS11DowntimeSlashUsesTheStockPowerOfTheSigningSet(t *testing.T) {
	h, lost, vp := downtimeSlash(t, 0)
	t.Logf("trigger height %d, VP power %d, stock power %d, lost %s", h, vp, int64(stockPower), lost)
	require.Equal(t, scnInt(3_000).String(), lost.String(), "1% of 300,000 SCN, not 1% of the VP power")

	h2, lost2, _ := downtimeSlash(t, h-2)
	require.Equal(t, h, h2)
	require.Equal(t, scnInt(3_000).String(), lost2.String())

	h3, lost3, _ := downtimeSlash(t, h-3)
	require.Equal(t, h, h3)
	require.Equal(t, scnInt(3_010).String(), lost3.String(), "1% of 301,000 SCN")
}

// W3-F4: the cost of recording one validator's update does not grow with its
// history. With a record for every block of a 302,400-block evidence window
// (anyone can force one per block with small delegations) the update reads
// and writes exactly what it does with 1,000, measured in gas; a backlog that
// can be pruned goes at most MaxPrunePerUpdate records per update; and an
// update that does not change the power writes no record.
func TestS11StockHistoryCostIsFlat(t *testing.T) {
	c := newTestChain(t)
	c.runTo(3)
	pk, err := cryptocodec.ToCmtProtoPublicKey(c.consKeys[0].PubKey())
	require.NoError(t, err)
	cons := c.consAddr(0)
	const now = int64(400_000)

	// window writes n records ending at now into the store and commits them
	// with an empty block, so that they are in the state a block reads, and
	// returns a block's cache context over that state at height now; with old
	// set, the records are older than the evidence limits and all but the
	// newest can be pruned.
	window := func(n int64, old bool) sdk.Context {
		ctx := c.ctx()
		require.NoError(t, c.app.SelectionLedger.Stock.Clear(ctx, nil))
		first, stamp := now-n, c.time.Add(30*24*time.Hour)
		if old {
			first, stamp = 1_000, c.time
		}
		for h := first; h < first+n; h++ {
			require.NoError(t, c.app.SelectionLedger.Stock.Set(ctx, collections.Join(cons.Bytes(), h+2), selectiontypes.StockRecord{
				ConsensusAddress: cons.String(), EffectiveHeight: h + 2, Power: 30_000_000 + h, Stamped: true,
				TimeBeforeEffective: stamp,
			}))
		}
		c.nextBlock(time.Second)
		base := c.ctx().WithBlockHeight(now).WithBlockTime(c.time.Add(30 * 24 * time.Hour))
		cp := consensusParams(t, c, base)
		cp.Evidence.MaxAgeNumBlocks, cp.Evidence.MaxAgeDuration = 302_400, 21*24*time.Hour
		cached, _ := base.WithConsensusParams(cp).CacheContext()
		return cached
	}
	count := func(ctx sdk.Context) int {
		n := 0
		require.NoError(t, c.app.SelectionLedger.Stock.Walk(ctx, nil, func(collections.Pair[[]byte, int64], selectiontypes.StockRecord) (bool, error) {
			n++
			return false, nil
		}))
		return n
	}
	gasOf := func(ctx sdk.Context, power int64) uint64 {
		meter := storetypes.NewInfiniteGasMeter()
		start := time.Now()
		require.NoError(t, c.app.SelectionLedger.RecordStockUpdates(ctx.WithGasMeter(meter),
			[]abci.ValidatorUpdate{{PubKey: pk, Power: power}}))
		t.Logf("one update: %d gas, %s", meter.GasConsumed(), time.Since(start))
		return meter.GasConsumed()
	}

	// None can be pruned: the walk stops at the first record. The gas differs
	// by the size of the newest record's effective height (2 or 3 bytes, at 3
	// gas a byte), nothing else.
	small := gasOf(window(1_000, false), 31_000_000)
	large := window(302_400, false)
	require.InDelta(t, small, gasOf(large, 31_000_000), 3, "the cost does not grow with the history")
	require.Equal(t, 302_401, count(large))

	// A backlog of old records goes MaxPrunePerUpdate at a time.
	small = gasOf(window(1_000, true), 31_000_000)
	large = window(302_400, true)
	require.InDelta(t, small, gasOf(large, 31_000_000), 3)
	require.Equal(t, 302_400+1-selectiontypes.MaxPrunePerUpdate, count(large))

	// The newest record already has the power: nothing is written.
	ctx := window(10, false)
	newest := int64(30_000_000 + now - 1)
	gasOf(ctx, newest)
	require.Equal(t, 10, count(ctx))
}
