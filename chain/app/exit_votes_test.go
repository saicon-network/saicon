package app

import (
	"testing"
	"time"

	abci "github.com/cometbft/cometbft/abci/types"
	cmtproto "github.com/cometbft/cometbft/proto/tendermint/types"
	"github.com/stretchr/testify/require"

	vrtypes "github.com/saicon-network/saicon/chain/x/validatorregistry/types"
)

// Regression tests from the W1 fix-round review: the exited validator's commit
// votes reach x/distribution, x/slashing and x/participation for T0 and T0+1,
// and a double-sign is slashed correctly in the earliest block it can be proven.

// votedBlock finalizes one block whose last commit carries a commit vote of
// each listed genesis validator, with the given powers.
func (c *testChain) votedBlock(powers map[int]int64, mb []abci.Misbehavior) *abci.ResponseFinalizeBlock {
	c.t.Helper()
	c.height++
	c.time = c.time.Add(time.Second)
	var votes []abci.VoteInfo
	for i := 0; i < 3; i++ {
		p, ok := powers[i]
		if !ok {
			continue
		}
		votes = append(votes, abci.VoteInfo{
			Validator:   abci.Validator{Address: c.consKeys[i].PubKey().Address(), Power: p},
			BlockIdFlag: cmtproto.BlockIDFlagCommit,
		})
	}
	res, err := c.app.FinalizeBlock(&abci.RequestFinalizeBlock{
		Height:            c.height,
		Time:              c.time,
		Misbehavior:       mb,
		DecidedLastCommit: abci.CommitInfo{Votes: votes},
		ProposerAddress:   c.consKeys[0].PubKey().Address(),
	})
	require.NoError(c.t, err)
	_, err = c.app.Commit()
	require.NoError(c.t, err)
	return res
}

// The last commits of T0 and T0+1 still carry the exited validator's vote
// (CometBFT holds it until T0+2). x/distribution, x/slashing and
// x/participation read those commits in the BeginBlocks of T0+1 and T0+2; the
// chain must keep running, score and pay the boundary epoch, and neither score
// nor pay the next one.
func TestTheExitedValidatorsVotesAroundT0(t *testing.T) {
	for _, withDelegator := range []bool{false, true} {
		c := newTestChain(t, withFastRounds(), withDoubleSignReady())
		op, d := c.vals[2], c.delegators[0]
		v := op.val
		c.nextBlock(61 * 24 * time.Hour)
		own := scnInt(validatorSelfSCN).Quo(c.app.StakingKeeper.PowerReduction(c.ctx())).Int64()
		cPower := own
		if withDelegator {
			res := c.deliverTx(d, msgDelegate(d.addr.String(), v.String(), scnInt(50_000)))
			require.Equal(t, uint32(0), res.Code, res.Log)
			cPower += scnInt(50_000).Quo(c.app.StakingKeeper.PowerReduction(c.ctx())).Int64()
		}
		res := c.deliverTx(op, &vrtypes.MsgRequestExit{Operator: op.addr.String()})
		require.Equal(t, uint32(0), res.Code, res.Log)
		boundary := (c.height/fastEpoch + 1) * fastEpoch
		t0 := boundary + 1
		all := map[int]int64{0: own, 1: own, 2: cPower}
		two := map[int]int64{0: own, 1: own}
		for c.height < boundary+fastEpoch+2 {
			// The block c.height+1 carries the commit of c.height; the exited
			// validator signs up to and including T0+1.
			if c.height <= t0+1 {
				c.votedBlock(all, nil)
			} else {
				c.votedBlock(two, nil)
			}
		}
		e := c.exitOf(v)
		require.True(t, e.IsEffective())
		require.Equal(t, t0, e.EffectiveHeight)
		epoch := uint64(boundary / fastEpoch)
		ps, found, err := c.app.ParticipationKeeper.GetSnapshot(c.ctx(), epoch, v)
		require.NoError(t, err)
		require.True(t, found, "boundary epoch scored")
		require.True(t, ps.ComputedScore.IsPositive())
		snap, found, err := c.app.RewardsKeeper.GetRewardSnapshot(c.ctx(), epoch, v)
		require.NoError(t, err)
		require.True(t, found)
		require.True(t, snap.Eligible, snap.Reason)
		_, found, err = c.app.ParticipationKeeper.GetSnapshot(c.ctx(), epoch+1, v)
		require.NoError(t, err)
		require.False(t, found, "next epoch not scored")
		_, found, err = c.app.RewardsKeeper.GetRewardSnapshot(c.ctx(), epoch+1, v)
		require.NoError(t, err)
		require.False(t, found, "next epoch not paid")
		_, found, err = c.app.ParticipationKeeper.GetSnapshot(c.ctx(), epoch+1, c.vals[0].val)
		require.NoError(t, err)
		require.True(t, found, "the others are scored")
		c.requireInvariants()
		c.requireDistributionInvariants()
		t.Logf("withDelegator=%v boundary=%d T0=%d ps(boundary epoch)=%s", withDelegator, boundary, t0, ps.ComputedScore)
	}
}

// Evidence that arrives in the earliest block it can: for an infraction at the
// boundary it is in T0's own block (x/evidence slashes and jails before the
// exit of the same BeginBlock); for one at T0 it is in T0+1; for one at T0+1
// in T0+2. Each party must lose exactly the fraction of its own stake, once.
func TestADoubleSignAroundT0ProvenInTheEarliestBlock(t *testing.T) {
	for _, off := range []int64{-1, 0, 1} {
		c := newTestChain(t, withFastRounds(), withDoubleSignReady())
		op, d := c.vals[2], c.delegators[0]
		v := op.val
		c.nextBlock(61 * 24 * time.Hour)
		res := c.deliverTx(d, msgDelegate(d.addr.String(), v.String(), scnInt(50_000)))
		require.Equal(t, uint32(0), res.Code, res.Log)
		res = c.deliverTx(op, &vrtypes.MsgRequestExit{Operator: op.addr.String()})
		require.Equal(t, uint32(0), res.Code, res.Log)
		boundary := (c.height/fastEpoch + 1) * fastEpoch
		t0 := boundary + 1
		x := t0 + off
		c.runTo(x)
		xt := c.time
		supplyBefore := c.supply()
		c.misbehave(offence{idx: 2, height: x, time: xt, power: scnInt(350_000).Quo(c.app.StakingKeeper.PowerReduction(c.ctx())).Int64()}) // block x+1
		c.runTo(t0 + 3)

		e := c.exitOf(v)
		require.True(t, e.IsEffective(), "offset %d", off)
		require.Equal(t, t0, e.EffectiveHeight)
		entry, ok := c.ownEntry(op, v, e.UnbondingId)
		require.True(t, ok)
		require.True(t, entry.OnHold())
		t.Logf("offset %+d: evidence in block %d (T0%+d): held=%s delegators=%s burned=%s",
			off, x+1, x+1-t0, entry.Balance, c.tokens(c.ctx(), v), supplyBefore.Sub(c.supply()))
		fr, err := c.app.SlashingKeeper.SlashFractionDoubleSign(c.ctx())
		require.NoError(t, err)
		ownS, delS := scnInt(300_000), scnInt(50_000)
		require.Equal(t, ownS.Sub(fr.MulInt(ownS).TruncateInt()), entry.Balance, "offset %d held", off)
		require.Equal(t, delS.Sub(fr.MulInt(delS).TruncateInt()), c.tokens(c.ctx(), v), "offset %d delegators", off)
		require.Equal(t, fr.MulInt(ownS.Add(delS)).TruncateInt(), supplyBefore.Sub(c.supply()), "offset %d burned once", off)
		c.requireInvariants()
	}
}
