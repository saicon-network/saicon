package app

import (
	"strconv"
	"testing"
	"time"

	"cosmossdk.io/math"
	"github.com/stretchr/testify/require"

	participationtypes "github.com/saicon-network/saicon/chain/x/participation/types"
	randomnessmoduletypes "github.com/saicon-network/saicon/chain/x/randomness/types"
	selectiontypes "github.com/saicon-network/saicon/chain/x/selection/types"
)

// WARP recovery outside the consensus set (ADR-0009 Implementation (S11),
// "Recovery outside the consensus set"), end to end on the real app: the real
// x/participation scores and recovers, the real x/selection snapshots, rotates
// and seats. With withFastRounds an epoch is 5 blocks and round N is
// snapshotted at EndBlock 20N − 11 and rotates at 20N.

// poolReasonOf is the reason validator idx is out of the current snapshot's
// pool, "" when it is in the pool, and requires the snapshot to be round's.
func (c *testChain) poolReasonOf(round uint64, idx int) string {
	c.t.Helper()
	snap, err := c.app.SelectionKeeper.Snapshot.Get(c.ctx())
	require.NoError(c.t, err)
	require.Equal(c.t, round, snap.Round, "the snapshot is round %d's", round)
	for _, cand := range snap.Candidates {
		if cand.OperatorAddress == c.vals[idx].val.String() {
			return cand.Excluded
		}
	}
	c.t.Fatalf("validator %d is not a candidate of round %d", idx, round)
	return ""
}

// seatKinds is a rotation's seats by genesis validator index.
func (c *testChain) seatKinds(rec selectiontypes.Rotation) map[int]selectiontypes.SeatKind {
	c.t.Helper()
	out := map[int]selectiontypes.SeatKind{}
	for _, s := range rec.Seats {
		out[c.indexOf(s.OperatorAddress)] = s.Kind
	}
	return out
}

// A seated validator degrades below the threshold, the next snapshot leaves it
// out of the pool with "warp below threshold", the rotation unseats it, its
// WARP recovers while it is unseated (one warp_recovered per close, last_epoch
// kept, no snapshot), and the first rotation whose snapshot follows its
// crossing seats it again: with three validators bonded and three seats every
// ticket wins.
//
//   - blocks 41-45: C is absent from every commit, and epoch 9 takes its WARP
//     from 78.13 to 27.3455; three validators of similar power, so C's share
//     stays under a third and the epoch is no outage;
//   - block 49: round 3's snapshot leaves C out (warp below threshold);
//   - blocks 50-60: C signs again and is scored while still seated, but stays
//     below 65;
//   - block 60: round 3 rotates and C leaves the set, unseated at 47.03;
//   - epochs 13-20 (blocks 65-100): C recovers, crossing 65 at epoch 20;
//   - blocks 69 and 89: rounds 4 and 5 leave it out again;
//   - block 109: round 6's snapshot has it back in the pool;
//   - block 120: round 6 seats it, by the lottery.
func TestS11ValidatorUnseatedForLowWarpRecoversAndReturns(t *testing.T) {
	c := newTestChain(t, withDoubleSignReady(), withFastRounds(), withSelection(2, 1, 1, "0.33"))
	c.selectAtForty()
	rec := c.rotationOf(2)
	require.Equal(t, selectiontypes.RotationOutcome_ROTATION_OUTCOME_APPLIED, rec.Outcome, rec.Reason)
	require.Equal(t, map[int]selectiontypes.SeatKind{
		0: selectiontypes.SeatKind_SEAT_KIND_RANKING,
		1: selectiontypes.SeatKind_SEAT_KIND_RANKING,
		2: selectiontypes.SeatKind_SEAT_KIND_LOTTERY,
	}, c.seatKinds(rec), "round 2 seats all three")
	const (
		cIdx      = 2
		crossing  = uint64(20) // the epoch whose close takes C to 65 or above
		backRound = uint64(6)  // the first round snapshotted after that close
	)
	pk := c.app.ParticipationKeeper
	threshold := participationtypes.DefaultWarpThreshold()

	// Epoch 9: C is down while seated.
	c.shapeVotes(map[int]voteShape{cIdx: voteAbsent})
	res := c.runTo(45)
	c.shapeVotes(nil)
	require.Empty(t, eventsOf(res, participationtypes.EventTypeOutage), "C holds less than a third")
	snap9, found, err := pk.GetSnapshot(c.ctx(), 9, c.vals[cIdx].val)
	require.NoError(t, err)
	require.True(t, found, "C is scored while seated")
	require.NotNil(t, snap9.Ps)
	require.True(t, snap9.Ps.IsZero(), "signed none of the epoch's blocks: PS 0")
	// 70 at block 28, then PS 100 at 30, 35 and 40 (73, 75.7, 78.13) and PS 0
	// at 45: 78.13 − 0.65 × 78.13, computed by script.
	require.Equal(t, "27.345500000000000000", c.warpOf(c.ctx(), cIdx).String(), "C degraded below the threshold")

	// Round 3: out of the pool, still seated until the rotation.
	c.runTo(49)
	require.Equal(t, selectiontypes.ReasonWarpBelowThreshold, c.poolReasonOf(3, cIdx))
	require.Equal(t, "", c.poolReasonOf(3, 0))
	require.Equal(t, "", c.poolReasonOf(3, 1))
	c.runTo(50)
	c.submitGenesis(0, 1, 2) // block 51
	c.runTo(60)
	rec = c.rotationOf(3)
	require.Equal(t, selectiontypes.RotationOutcome_ROTATION_OUTCOME_APPLIED, rec.Outcome, rec.Reason)
	require.True(t, rec.CapMet, "C's share leaves within the cap")
	require.Empty(t, rec.HeldOver)
	require.Equal(t, map[int]selectiontypes.SeatKind{
		0: selectiontypes.SeatKind_SEAT_KIND_RANKING,
		1: selectiontypes.SeatKind_SEAT_KIND_RANKING,
	}, c.seatKinds(rec), "round 3 unseats C")

	ctx := c.ctx()
	in, err := c.app.SelectionLedger.InConsensusSet(ctx, c.vals[cIdx].val)
	require.NoError(t, err)
	require.False(t, in)
	row, found, err := pk.GetWarp(ctx, c.vals[cIdx].val)
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, uint64(12), row.LastEpoch, "scored at the close of block 60, before the rotation in the same block")
	// PS 100 at 50, 55 and 60 while still seated: 34.61095, 41.149855,
	// 47.0348695, computed by script; still below the threshold.
	require.Equal(t, "47.034869500000000000", row.Value.String(), "unseated below the threshold")
	epBefore, found, err := pk.GetEP(ctx, c.vals[cIdx].val)
	require.NoError(t, err)
	require.True(t, found)

	// Unseated: one recovery step per close until it crosses, then frozen.
	wp, err := pk.WarpParams(ctx)
	require.NoError(t, err)
	prev := row.Value
	var crossed uint64
	for c.height < 120 {
		h := c.height + 1
		if h == 71 || h == 91 || h == 111 {
			c.submitGenesis(0, 1, 2)
			continue
		}
		res := c.nextBlock(time.Second)
		ctx := c.ctx()
		if h%5 == 0 {
			epoch := uint64(h / 5)
			var mine []string
			for _, ev := range eventsOf(res, participationtypes.EventTypeWarpRecovered) {
				require.Equal(t, c.vals[cIdx].val.String(), attrOf(ev, participationtypes.AttributeKeyValidator),
					"epoch %d: only C recovers", epoch)
				mine = append(mine, attrOf(ev, participationtypes.AttributeKeyWarpAfter))
				require.Equal(t, strconv.FormatUint(epoch, 10), attrOf(ev, participationtypes.AttributeKeyEpochID))
				require.Equal(t, prev.String(), attrOf(ev, participationtypes.AttributeKeyWarpBefore))
			}
			w, found, err := pk.GetWarp(ctx, c.vals[cIdx].val)
			require.NoError(t, err)
			require.True(t, found)
			require.Equal(t, uint64(12), w.LastEpoch, "epoch %d: last_epoch kept", epoch)
			// At 120 too: the close runs before the rotation in that block.
			_, scored, err := pk.GetSnapshot(ctx, epoch, c.vals[cIdx].val)
			require.NoError(t, err)
			require.False(t, scored, "epoch %d: no snapshot while unseated", epoch)
			if prev.LT(threshold) {
				want := participationtypes.RecoverWarp(prev, wp.Initial, wp.Rise)
				require.Equal(t, []string{want.String()}, mine, "epoch %d: one step", epoch)
				require.Equal(t, want.String(), w.Value.String(), "epoch %d", epoch)
				if crossed == 0 && w.Value.GTE(threshold) {
					crossed = epoch
				}
			} else {
				require.Empty(t, mine, "epoch %d: frozen at or above the threshold", epoch)
				require.Equal(t, prev.String(), w.Value.String(), "epoch %d", epoch)
			}
			t.Logf("epoch %d (block %d): C's WARP %s", epoch, h, w.Value)
			prev = w.Value
			ep, _, err := pk.GetEP(ctx, c.vals[cIdx].val)
			require.NoError(t, err)
			require.Equal(t, epBefore, ep, "epoch %d: EP untouched while unseated", epoch)
			msg, broken := pk.WarpInvariant(ctx)
			require.False(t, broken, msg)
		}
		switch h {
		case 69, 89:
			round := uint64((h + 11) / 20)
			require.Equal(t, selectiontypes.ReasonWarpBelowThreshold, c.poolReasonOf(round, cIdx), "round %d", round)
		case 109:
			require.Equal(t, "", c.poolReasonOf(backRound, cIdx), "round %d: back in the pool", backRound)
		case 80, 100:
			round := uint64(h / 20)
			r := c.rotationOf(round)
			require.Equal(t, selectiontypes.RotationOutcome_ROTATION_OUTCOME_APPLIED, r.Outcome, r.Reason)
			_, seated := c.seatKinds(r)[cIdx]
			require.False(t, seated, "round %d does not seat C", round)
		}
	}
	require.Equal(t, crossing, crossed, "C crosses the threshold at the close of epoch %d", crossing)

	rec = c.rotationOf(backRound)
	require.Equal(t, selectiontypes.RotationOutcome_ROTATION_OUTCOME_APPLIED, rec.Outcome, rec.Reason)
	require.Equal(t, int64(120), rec.Height)
	require.Len(t, rec.Snapshot.Tickets, 1, "C's entity holds the one ticket outside the ranking")
	require.Equal(t, []string{c.vals[cIdx].val.String()}, rec.Drawn, "every ticket wins")
	require.Equal(t, map[int]selectiontypes.SeatKind{
		0: selectiontypes.SeatKind_SEAT_KIND_RANKING,
		1: selectiontypes.SeatKind_SEAT_KIND_RANKING,
		2: selectiontypes.SeatKind_SEAT_KIND_LOTTERY,
	}, c.seatKinds(rec), "round %d seats C again", backRound)

	// Seated again, C is scored from the next close on.
	c.runTo(125)
	ctx = c.ctx()
	in, err = c.app.SelectionLedger.InConsensusSet(ctx, c.vals[cIdx].val)
	require.NoError(t, err)
	require.True(t, in)
	_, found, err = pk.GetSnapshot(ctx, 25, c.vals[cIdx].val)
	require.NoError(t, err)
	require.True(t, found, "scored at the close of epoch 25")
	w, _, err := pk.GetWarp(ctx, c.vals[cIdx].val)
	require.NoError(t, err)
	require.Equal(t, uint64(25), w.LastEpoch)
	require.True(t, w.Value.GT(math.LegacyZeroDec()))
	msg, broken := pk.WarpInvariant(ctx)
	require.False(t, broken, msg)
	c.requireSelectionInvariant()
	c.requireAllInvariants()
}

// A close and a rotation snapshot can fall in the same block: the snapshot is
// taken at EndBlock R − window − 1, and with window + 1 a multiple of the epoch
// length that block is an epoch close. x/participation's EndBlock runs before
// x/selection's (app_config.go), so the snapshot reads the WARP the close has
// just raised: a validator that crosses the threshold at that close is in that
// snapshot's pool.
//
// Same opening as above up to block 60, where round 3 unseats C. Just before
// it the window becomes 14 blocks, so round 4, scheduled at block 60, rotates
// at 80 and is snapshotted at EndBlock 65, the close of epoch 13. C is set to
// 64.5 at block 63; the close at 65 raises it to 66.05.
func TestS11WarpCrossingAtTheSnapshotBlockIsInThatSnapshotsPool(t *testing.T) {
	c := newTestChain(t, withDoubleSignReady(), withFastRounds(), withSelection(2, 1, 1, "0.33"))
	c.selectAtForty()
	const cIdx = 2
	pk := c.app.ParticipationKeeper
	threshold := participationtypes.DefaultWarpThreshold()

	c.shapeVotes(map[int]voteShape{cIdx: voteAbsent})
	c.runTo(45)
	c.shapeVotes(nil)
	c.runTo(49)
	require.Equal(t, selectiontypes.ReasonWarpBelowThreshold, c.poolReasonOf(3, cIdx))
	c.runTo(50)
	c.submitGenesis(0, 1, 2) // block 51
	c.runTo(59)
	require.NoError(t, c.app.RandomnessKeeper.Params.Set(c.ctx(),
		randomnessmoduletypes.Params{RotationEpochs: 2, WindowBlocks: 14}))
	c.runTo(60)
	rec := c.rotationOf(3)
	require.Equal(t, selectiontypes.RotationOutcome_ROTATION_OUTCOME_APPLIED, rec.Outcome, rec.Reason)
	_, seated := c.seatKinds(rec)[cIdx]
	require.False(t, seated, "round 3 unseats C")
	round, err := c.app.RandomnessKeeper.CurrentRound.Get(c.ctx())
	require.NoError(t, err)
	require.Equal(t, uint64(4), round.Number)
	require.Equal(t, int64(80), round.RotationHeight)
	require.Equal(t, int64(66), round.WindowOpenHeight, "snapshotted at EndBlock 65, an epoch close")

	c.runTo(62)
	c.setWarp(cIdx, "64.5") // block 63; last_epoch 12 kept
	c.runTo(64)
	ctx := c.ctx()
	require.Equal(t, "64.500000000000000000", c.warpOf(ctx, cIdx).String(), "below the threshold before block 65")
	snap, err := c.app.SelectionKeeper.Snapshot.Get(ctx)
	if err == nil {
		require.NotEqual(t, uint64(4), snap.Round, "round 4 is not snapshotted before block 65")
	}

	res := c.nextBlock(time.Second) // block 65: epoch 13 closes, then round 4 is snapshotted
	require.Equal(t, int64(65), c.height)
	ctx = c.ctx()
	evs := eventsOf(res, participationtypes.EventTypeWarpRecovered)
	require.Len(t, evs, 1)
	require.Equal(t, c.vals[cIdx].val.String(), attrOf(evs[0], participationtypes.AttributeKeyValidator))
	require.Equal(t, "13", attrOf(evs[0], participationtypes.AttributeKeyEpochID))
	require.Equal(t, "64.500000000000000000", attrOf(evs[0], participationtypes.AttributeKeyWarpBefore))
	// 64.5 + max(0.10 × 15.5, 1) = 66.05.
	require.Equal(t, "66.050000000000000000", attrOf(evs[0], participationtypes.AttributeKeyWarpAfter))
	require.Equal(t, "true", attrOf(evs[0], participationtypes.AttributeKeyEligible))
	require.True(t, c.warpOf(ctx, cIdx).GTE(threshold))

	snap, err = c.app.SelectionKeeper.Snapshot.Get(ctx)
	require.NoError(t, err)
	require.Equal(t, uint64(4), snap.Round)
	require.Equal(t, int64(65), snap.Height, "taken in the block of the close")
	require.Equal(t, "", c.poolReasonOf(4, cIdx), "the snapshot reads the WARP the close raised")
	msg, broken := pk.WarpInvariant(ctx)
	require.False(t, broken, msg)
	c.requireAllInvariants()
}
