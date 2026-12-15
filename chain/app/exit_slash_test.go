package app

import (
	"bytes"
	"testing"
	"time"

	"cosmossdk.io/log"
	abci "github.com/cometbft/cometbft/abci/types"
	dbm "github.com/cosmos/cosmos-db"
	"github.com/cosmos/cosmos-sdk/baseapp"
	"github.com/cosmos/cosmos-sdk/client/flags"
	simtestutil "github.com/cosmos/cosmos-sdk/testutil/sims"
	sdk "github.com/cosmos/cosmos-sdk/types"
	stakingtypes "github.com/cosmos/cosmos-sdk/x/staking/types"
	"github.com/stretchr/testify/require"

	vrtypes "github.com/saicon-network/saicon/chain/x/validatorregistry/types"
)

// An exit's undelegation and slashing (review finding W1-F1). x/evidence
// slashes a double-sign at height X with the distribution height X-1, and
// x/staking slashes an unbonding entry only if it was created at or after that
// height; CometBFT applies the validator updates of block H from H+2. The held
// entry therefore bears the own stake's share of a double-sign exactly when it
// was created no earlier than one block before the last block the validator
// signed with that stake's power. These tests record what the app told
// CometBFT, block by block, and prove the rule for every block around T0.

// cometLog is what FinalizeBlock returned to CometBFT, by height.
type cometLog struct {
	updates map[int64][]abci.ValidatorUpdate
	times   map[int64]time.Time
}

func newCometLog() *cometLog {
	return &cometLog{updates: map[int64][]abci.ValidatorUpdate{}, times: map[int64]time.Time{}}
}

func (l *cometLog) record(c *testChain, res *abci.ResponseFinalizeBlock) {
	l.updates[c.height] = res.ValidatorUpdates
	l.times[c.height] = c.time
}

// power is the power CometBFT gave the key at height x: the last update for it
// returned at or before x-2, or initial when the log has none.
func (l *cometLog) power(key []byte, x, initial int64) int64 {
	for h := x - 2; h >= 0; h-- {
		for _, u := range l.updates[h] {
			if bytes.Equal(u.PubKey.GetEd25519(), key) {
				return u.Power
			}
		}
	}
	return initial
}

// stepTo finalizes empty blocks up to height h, recording each.
func (c *testChain) stepTo(l *cometLog, h int64) {
	c.t.Helper()
	for c.height < h {
		l.record(c, c.nextBlock(time.Second))
	}
}

// txLogged delivers one signed transaction in a block of its own, records the
// block and returns the transaction's result.
func (c *testChain) txLogged(l *cometLog, signer acct, msgs ...sdk.Msg) *abci.ExecTxResult {
	c.t.Helper()
	res := c.nextBlock(time.Second, c.signedTx(signer, msgs...))
	l.record(c, res)
	require.Len(c.t, res.TxResults, 1)
	return res.TxResults[0]
}

// exitWithDelegators has a delegator put 50,000 SCN on validator C, C's
// operator (300,000 SCN of own stake) request an exit, and the chain run, one
// logged block at a time, to T0 + 3. It returns T0 and the log.
func exitWithDelegators(t *testing.T, c *testChain) (int64, *cometLog) {
	t.Helper()
	op, d := c.vals[2], c.delegators[0]
	l := newCometLog()
	l.record(c, c.nextBlock(61*24*time.Hour)) // the genesis lock-up has run out
	res := c.txLogged(l, d, msgDelegate(d.addr.String(), op.val.String(), scnInt(50_000)))
	require.Equal(t, uint32(0), res.Code, res.Log)
	c.stepTo(l, c.height+3) // the delegation's power reaches CometBFT
	res = c.txLogged(l, op, &vrtypes.MsgRequestExit{Operator: op.addr.String()})
	require.Equal(t, uint32(0), res.Code, res.Log)

	epochLen, err := c.app.ParticipationKeeper.EpochLengthBlocks(c.ctx())
	require.NoError(t, err)
	t0 := c.height + 1 // epochs off: every block is a boundary, carried out in the next
	if epochLen > 0 {
		boundary := (c.height/int64(epochLen) + 1) * int64(epochLen)
		t0 = boundary + 1 // the first block after the boundary
		c.stepTo(l, boundary)
		require.True(t, c.exitOf(op.val).IsPending(), "decided at the boundary, carried out in the next block")
	}
	c.stepTo(l, t0+3)
	e := c.exitOf(op.val)
	require.True(t, e.IsEffective())
	require.Equal(t, t0, e.EffectiveHeight, "T0")
	require.Equal(t, l.times[t0], e.EffectiveTime)
	return t0, l
}

// The rule for a double-sign at every block from the boundary to T0 + 3: the
// held entry and the delegators each lose exactly the double-sign fraction of
// their own stake at every height the validator signed with its pre-exit
// power, and nothing at a height it no longer signed. A validator CometBFT no
// longer holds signs nothing, so no evidence against it can exist; it is fed
// here with the power 0 CometBFT had for it, to show the chain takes nothing
// either.
func TestADoubleSignAroundT0SlashesTheHeldEntryForTheOwnStake(t *testing.T) {
	cases := []struct {
		name   string
		epochs bool
		offset int64 // infraction height - T0
		signed bool  // the validator signed that height with its pre-exit power
	}{
		{"the boundary block, T0-1", true, -1, true},
		{"T0", true, 0, true},
		{"T0+1, the last block it signs", true, 1, true},
		{"T0+2", true, 2, false},
		{"T0+3", true, 3, false},
		{"epochs off, T0+1", false, 1, true},
		{"epochs off, T0+2", false, 2, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			mut := withFastRounds()
			if !tc.epochs {
				mut = withoutEpochs()
			}
			c := newTestChain(t, mut, withDoubleSignReady())
			op := c.vals[2]
			v := op.val
			ctx := c.ctx()
			pr := c.app.StakingKeeper.PowerReduction(ctx)
			key := c.consKeys[2].PubKey().Bytes()
			t0, l := exitWithDelegators(t, c)

			own, dels := scnInt(validatorSelfSCN), scnInt(50_000)
			full := own.Add(dels).Quo(pr).Int64()
			initial := own.Quo(pr).Int64()
			// When CometBFT held the validator: with its pre-exit power up to and
			// including T0 + 1, and not from T0 + 2 on.
			for x := t0 - 1; x <= t0+1; x++ {
				require.Equal(t, full, l.power(key, x, initial), "power at T0%+d", x-t0)
			}
			for x := t0 + 2; x <= t0+3; x++ {
				require.Zero(t, l.power(key, x, initial), "power at T0%+d", x-t0)
			}

			x := t0 + tc.offset
			power := l.power(key, x, initial)
			require.Equal(t, tc.signed, power > 0)

			e := c.exitOf(v)
			entry, ok := c.ownEntry(op, v, e.UnbondingId)
			require.True(t, ok)
			require.Equal(t, t0, entry.CreationHeight, "the exit's entry is created at T0")
			require.Equal(t, own, entry.Balance)
			require.Equal(t, dels, c.tokens(c.ctx(), v), "only the delegators' stake is left on the validator")

			c.misbehave(offence{idx: 2, height: x, time: l.times[x], power: power})
			require.True(t, c.app.SlashingKeeper.IsTombstoned(c.ctx(), c.consAddr(2)))

			fraction, err := c.app.SlashingKeeper.SlashFractionDoubleSign(c.ctx())
			require.NoError(t, err)
			wantEntry, wantDels := own, dels
			if tc.signed {
				wantEntry = own.Sub(fraction.MulInt(own).TruncateInt())
				wantDels = dels.Sub(fraction.MulInt(dels).TruncateInt())
			}
			entry, ok = c.ownEntry(op, v, e.UnbondingId)
			require.True(t, ok)
			require.True(t, entry.OnHold())
			require.Equal(t, wantEntry, entry.Balance, "the operator's held own stake")
			require.Equal(t, wantDels, c.tokens(c.ctx(), v), "the delegators' stake")
			c.requireInvariants()
		})
	}
}

// restart exports the chain at zero height and starts a fresh app on the
// export, one block in.
func (c *testChain) restart() *testChain {
	c.t.Helper()
	exported, err := c.app.ExportAppStateAndValidators(true, nil, nil)
	require.NoError(c.t, err)
	fresh := New(log.NewNopLogger(), dbm.NewMemDB(), nil, true,
		simtestutil.AppOptionsMap{flags.FlagHome: c.t.TempDir()}, baseapp.SetChainID(testChainID))
	_, err = fresh.InitChain(&abci.RequestInitChain{
		ChainId:         testChainID,
		Time:            c.time,
		InitialHeight:   1,
		ConsensusParams: &exported.ConsensusParams,
		AppStateBytes:   exported.AppState,
	})
	require.NoError(c.t, err)
	f := &testChain{
		t: c.t, app: fresh, vals: c.vals, fourth: c.fourth, delegators: c.delegators, consKeys: c.consKeys,
		height: 0, time: c.time,
	}
	f.nextBlock(time.Second)
	return f
}

// deferredReasons lists the validator_exit_deferred reasons of a block.
func deferredReasons(res *abci.ResponseFinalizeBlock) []string {
	var out []string
	for _, e := range res.Events {
		if e.Type != vrtypes.EventTypeExitDeferred {
			continue
		}
		for _, a := range e.Attributes {
			if a.Key == vrtypes.AttributeKeyReason {
				out = append(out, a.Value)
			}
		}
	}
	return out
}

// Review finding W1-F2. Before a zero-height restart the operator unbonded
// part of its own stake twice, in two blocks; x/staking's genesis keeps those
// entries' ids, but its id counter starts again, so the exit's new entry first
// draws an id an older own entry already carries (and then the next one). The
// exit still takes effect at the first boundary: the new entry is held under an
// id of its own, the older entries are left alone and paid at their own
// maturity, and the exit's stake comes back at T0 + 50 days.
func TestAnExitAfterAZeroHeightRestartHoldsOnlyItsOwnEntry(t *testing.T) {
	c := newTestChain(t, withFastRounds())
	op := c.vals[2]
	v := op.val
	c.nextBlock(61 * 24 * time.Hour)
	for _, n := range []int64{1_000, 2_000} {
		res := c.deliverTx(op, stakingtypes.NewMsgUndelegate(op.addr.String(), v.String(), scnCoin(n)))
		require.Equal(t, uint32(0), res.Code, res.Log)
	}
	c.nextBlock(24 * time.Hour)
	f := c.restart()

	ubd, err := f.app.StakingKeeper.GetUnbondingDelegation(f.ctx(), op.addr, v)
	require.NoError(t, err)
	require.Len(t, ubd.Entries, 2)
	older := map[uint64]stakingtypes.UnbondingDelegationEntry{}
	for _, en := range ubd.Entries {
		require.False(t, en.OnHold())
		older[en.UnbondingId] = en
	}
	// The collision is real: the next id x/staking hands out is an older entry's.
	peek, _ := f.ctx().CacheContext()
	next, err := f.app.StakingKeeper.IncrementUnbondingID(peek)
	require.NoError(t, err)
	require.Contains(t, older, next, "after the restart the id counter reaches the older entries' ids again")

	res := f.deliverTx(op, &vrtypes.MsgRequestExit{Operator: op.addr.String()})
	require.Equal(t, uint32(0), res.Code, res.Log)
	t0 := (f.height/fastEpoch+1)*fastEpoch + 1
	blk := f.runTo(t0)
	require.Empty(t, deferredReasons(blk), "nothing deferred at the first boundary after the restart")
	e := f.exitOf(v)
	require.True(t, e.IsEffective(), "the exit takes effect at the first boundary after the restart")
	require.Equal(t, t0, e.EffectiveHeight)
	require.NotContains(t, older, e.UnbondingId, "the exit's entry holds an id of its own")
	ownStake := scnInt(validatorSelfSCN - 3_000)
	f.requireHeld(op, v, ownStake, "T0")

	ubd, err = f.app.StakingKeeper.GetUnbondingDelegation(f.ctx(), op.addr, v)
	require.NoError(t, err)
	require.Len(t, ubd.Entries, 3)
	var lastOlder time.Time
	for _, en := range ubd.Entries {
		if en.UnbondingId == e.UnbondingId {
			continue
		}
		was, ok := older[en.UnbondingId]
		require.True(t, ok, "an older entry keeps its id")
		require.False(t, en.OnHold(), "an older entry is not held")
		require.Equal(t, was.Balance, en.Balance)
		if en.CompletionTime.After(lastOlder) {
			lastOlder = en.CompletionTime
		}
	}
	msg, broken := f.app.ValidatorregistryKeeper.ExitStakeHoldInvariant(f.ctx())
	require.False(t, broken, msg)
	f.requireInvariants()

	// The older entries are paid at their maturity, the exit's stake at T0 + 50 days.
	bal := f.balance(op.addr)
	f.to(lastOlder)
	require.Equal(t, bal.Add(scnInt(3_000)), f.balance(op.addr), "the older entries, at their maturity")
	f.requireHeld(op, v, ownStake, "the exit's entry stays held")
	f.to(e.StakeReturnTime)
	require.True(t, f.exitOf(v).StakeReturned)
	require.Equal(t, bal.Add(scnInt(3_000)).Add(ownStake), f.balance(op.addr), "exactly the exit's own stake, at T0 + 50 days")
	f.requireInvariants()
}

// After a zero-height restart in the middle of the hold, a delegator's new
// unbonding draws the held entry's id. The release at T0 + 50 days pays the
// operator exactly its own stake and leaves the delegator's entry and its index
// alone; the delegator is paid at its own maturity.
func TestAfterARestartAnotherDelegatorsEntryMayReuseTheHeldID(t *testing.T) {
	c := newTestChain(t, withFastRounds())
	d := c.delegators[0]
	a := c.vals[0].val
	res := c.deliverTx(d, msgDelegate(d.addr.String(), a.String(), scnInt(1_000)))
	require.Equal(t, uint32(0), res.Code, res.Log)
	v, _ := exitAtBoundary(t, c)
	op := c.vals[2]
	e := c.exitOf(v)
	t0 := e.EffectiveTime
	c.to(t0.Add(30 * 24 * time.Hour))
	opBal := c.balance(op.addr)
	f := c.restart()

	res = f.deliverTx(d, stakingtypes.NewMsgUndelegate(d.addr.String(), a.String(), scnCoin(1_000)))
	require.Equal(t, uint32(0), res.Code, res.Log)
	dUbd, err := f.app.StakingKeeper.GetUnbondingDelegation(f.ctx(), d.addr, a)
	require.NoError(t, err)
	require.Equal(t, e.UnbondingId, dUbd.Entries[0].UnbondingId, "the id is reused after the restart")
	dBal := f.balance(d.addr)

	f.to(t0.Add(50 * 24 * time.Hour))
	require.True(t, f.exitOf(v).StakeReturned)
	require.Equal(t, opBal.Add(scnInt(validatorSelfSCN)), f.balance(op.addr), "exactly the own stake")
	require.Equal(t, dBal, f.balance(d.addr), "the delegator is not paid early")
	dUbd, err = f.app.StakingKeeper.GetUnbondingDelegation(f.ctx(), d.addr, a)
	require.NoError(t, err)
	require.Len(t, dUbd.Entries, 1)
	got, err := f.app.StakingKeeper.GetUnbondingDelegationByUnbondingID(f.ctx(), dUbd.Entries[0].UnbondingId)
	require.NoError(t, err, "the delegator's index is intact")
	require.Equal(t, d.addr.String(), got.DelegatorAddress)
	f.to(dUbd.Entries[0].CompletionTime)
	require.Equal(t, dBal.Add(scnInt(1_000)), f.balance(d.addr))
	f.requireInvariants()
}
