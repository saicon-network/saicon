package app

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"math/big"
	"sort"
	"strings"
	"testing"
	"time"

	"cosmossdk.io/collections"
	"cosmossdk.io/log"
	"cosmossdk.io/math"
	upgradetypes "cosmossdk.io/x/upgrade/types"
	abci "github.com/cometbft/cometbft/abci/types"
	cmtproto "github.com/cometbft/cometbft/proto/tendermint/types"
	dbm "github.com/cosmos/cosmos-db"
	"github.com/cosmos/cosmos-sdk/baseapp"
	"github.com/cosmos/cosmos-sdk/client/flags"
	"github.com/cosmos/cosmos-sdk/codec"
	simtestutil "github.com/cosmos/cosmos-sdk/testutil/sims"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/cosmos/cosmos-sdk/types/module"
	authtypes "github.com/cosmos/cosmos-sdk/x/auth/types"
	govtypes "github.com/cosmos/cosmos-sdk/x/gov/types"
	stakingtypes "github.com/cosmos/cosmos-sdk/x/staking/types"
	"github.com/stretchr/testify/require"

	compliancetypes "github.com/saicon-network/saicon/chain/x/compliance/types"
	selectionkeeper "github.com/saicon-network/saicon/chain/x/selection/keeper"
	selectiontypes "github.com/saicon-network/saicon/chain/x/selection/types"
	stakeenginetypes "github.com/saicon-network/saicon/chain/x/stakeengine/types"
)

// S11 W3: selection end to end on the app harness. The chains carry signing
// infos (withDoubleSignReady) so that a harness whose blocks carry a real
// commit scores the seated validators from it. With withFastRounds an
// epoch is 5 blocks and round N rotates at 20N: round 2 is snapshotted at
// EndBlock 29 (its window opens at 30), takes submissions in block 31 and
// rotates at 40; the updates of block 40 are in force from 42.

const stockPower = validatorSelfSCN * scn / 1_000_000 // 3e7, the harness's stock power

// withSelection sets x/selection's seats, min_seats and change cap.
func withSelection(ranking, lottery, minSeats uint32, maxChange string) func(codec.Codec, map[string]json.RawMessage) {
	return func(cdc codec.Codec, gen map[string]json.RawMessage) {
		var g selectiontypes.GenesisState
		cdc.MustUnmarshalJSON(gen[selectiontypes.ModuleName], &g)
		g.Params.RankingSeats, g.Params.LotterySeats, g.Params.MinSeats = ranking, lottery, minSeats
		g.Params.MaxPowerChange = math.LegacyMustNewDecFromStr(maxChange)
		gen[selectiontypes.ModuleName] = cdc.MustMarshalJSON(&g)
	}
}

func (c *testChain) activeSet() *selectiontypes.QueryActiveSetResponse {
	c.t.Helper()
	res, err := selectionkeeper.NewQueryServerImpl(c.app.SelectionKeeper).ActiveSet(c.ctx(), &selectiontypes.QueryActiveSetRequest{})
	require.NoError(c.t, err)
	return res
}

func (c *testChain) selectionState() selectiontypes.State {
	c.t.Helper()
	st, err := c.app.SelectionKeeper.State.Get(c.ctx())
	require.NoError(c.t, err)
	return st
}

func (c *testChain) rotationOf(round uint64) selectiontypes.Rotation {
	c.t.Helper()
	res, err := selectionkeeper.NewQueryServerImpl(c.app.SelectionKeeper).Rotation(c.ctx(), &selectiontypes.QueryRotationRequest{Round: round})
	require.NoError(c.t, err, "rotation %d", round)
	return res.Rotation
}

// setWarp overwrites validator idx's WARP row.
func (c *testChain) setWarp(idx int, value string) {
	c.t.Helper()
	ctx := c.ctx()
	v := c.vals[idx].val
	w, found, err := c.app.ParticipationKeeper.GetWarp(ctx, v)
	require.NoError(c.t, err)
	require.True(c.t, found, "validator %d has no WARP row", idx)
	w.Value = math.LegacyMustNewDecFromStr(value)
	require.NoError(c.t, c.app.ParticipationKeeper.Warp.Set(ctx, v.Bytes(), w))
}

func (c *testChain) warpOf(ctx sdk.Context, idx int) math.LegacyDec {
	c.t.Helper()
	w, found, err := c.app.ParticipationKeeper.GetWarp(ctx, c.vals[idx].val)
	require.NoError(c.t, err)
	if !found {
		wp, err := c.app.ParticipationKeeper.WarpParams(ctx)
		require.NoError(c.t, err)
		return wp.Initial
	}
	return w.Value
}

// vpPower is ADR-0008's VP of validator idx in CometBFT power, computed here
// from the formula rather than through x/selection: floor(min(tokens,
// validator_cap) * WARP / 100), then floor(VP / power_reduction), at least 1.
// The harness's validators are each their own entity, below the entity cap.
func (c *testChain) vpPower(ctx sdk.Context, idx int) int64 {
	c.t.Helper()
	valCap, err := c.app.StakeengineKeeper.ValidatorCap(ctx)
	require.NoError(c.t, err)
	capped := math.MinInt(c.tokens(ctx, c.vals[idx].val), valCap)
	warp := c.warpOf(ctx, idx)
	n := new(big.Int).Mul(capped.BigInt(), warp.BigInt())
	n.Quo(n, new(big.Int).Mul(big.NewInt(100), new(big.Int).Exp(big.NewInt(10), big.NewInt(18), nil)))
	p := new(big.Int).Quo(n, c.app.StakingKeeper.PowerReduction(ctx).BigInt())
	if p.Sign() == 0 && n.Sign() > 0 {
		return 1
	}
	return p.Int64()
}

// updatesByValidator keys a block's validator updates by genesis validator
// index.
func (c *testChain) updatesByValidator(res *abci.ResponseFinalizeBlock) map[int]int64 {
	c.t.Helper()
	out := map[int]int64{}
	for _, u := range res.ValidatorUpdates {
		found := false
		for i, k := range c.consKeys {
			if hex.EncodeToString(k.PubKey().Bytes()) == hex.EncodeToString(u.PubKey.GetEd25519()) {
				_, dup := out[i]
				require.False(c.t, dup, "two updates for validator %d", i)
				out[i] = u.Power
				found = true
			}
		}
		require.True(c.t, found, "an update for an unknown key")
	}
	return out
}

// activeByValidator keys the active-set query by genesis validator index.
func (c *testChain) activeByValidator(res *selectiontypes.QueryActiveSetResponse) map[int]selectiontypes.ActiveSetEntry {
	c.t.Helper()
	out := map[int]selectiontypes.ActiveSetEntry{}
	for _, e := range res.Validators {
		for i, v := range c.vals {
			if v.val.String() == e.OperatorAddress {
				out[i] = e
				require.Equal(c.t, c.consAddr(i).String(), e.ConsensusAddress)
			}
		}
	}
	require.Len(c.t, out, len(res.Validators), "an active validator that is not a genesis validator")
	return out
}

func (c *testChain) indexOf(operator string) int {
	c.t.Helper()
	for i, v := range c.vals {
		if v.val.String() == operator {
			return i
		}
	}
	c.t.Fatalf("operator %s is not a genesis validator", operator)
	return -1
}

func (c *testChain) requireSelectionInvariant() {
	c.t.Helper()
	msg, broken := c.app.SelectionKeeper.SelectionInvariant(c.ctx())
	require.False(c.t, broken, msg)
}

// selectAtForty runs the chain to the round-2 rotation with every genesis
// validator submitting, and returns block 40's result. C's WARP is set to 70
// before the snapshot, so its VP differs from A's and B's.
func (c *testChain) selectAtForty() *abci.ResponseFinalizeBlock {
	c.t.Helper()
	c.runTo(28)
	c.setWarp(2, "70")
	c.runTo(30)
	c.submitGenesis(0, 1, 2) // block 31
	return c.runTo(40)
}

// The rotation writes VP into consensus: block 40's updates are each seat's VP
// power, the query shows the same set, the lottery is recomputed from the
// published inputs, and blocks follow.
func TestS11RotationWritesVotingPowerIntoConsensus(t *testing.T) {
	c := newTestChain(t, withDoubleSignReady(), withFastRounds(), withSelection(2, 1, 1, "0.33"))
	c.runTo(28)
	c.setWarp(2, "70")
	c.runTo(29)
	snap, err := c.app.SelectionKeeper.Snapshot.Get(c.ctx())
	require.NoError(t, err)
	require.Equal(t, uint64(2), snap.Round, "round 2 is snapshotted when its window opens")
	require.Equal(t, int64(29), snap.Height)

	c.runTo(30)
	c.submitGenesis(0, 1, 2)
	res := c.runTo(40)
	ctx := c.ctx()

	rec := c.rotationOf(2)
	require.Equal(t, selectiontypes.RotationOutcome_ROTATION_OUTCOME_APPLIED, rec.Outcome, rec.Reason)
	require.True(t, rec.CapMet)
	require.Equal(t, int64(40), rec.Height)

	// Recomputed from the published inputs: x/randomness's seed of round 2 and
	// the snapshot's tickets.
	d2 := c.draw(2)
	require.Equal(t, d2.Seed, rec.Seed)
	seed, err := hex.DecodeString(rec.Seed)
	require.NoError(t, err)
	require.NotNil(t, rec.Snapshot)
	var drawn []string
	for _, tk := range selectiontypes.Draw(seed, rec.Snapshot.Tickets, rec.Snapshot.LotterySeats) {
		drawn = append(drawn, tk.Holder)
	}
	require.Equal(t, drawn, rec.Drawn)
	// A and B hold the ranking seats (WARP above C's), C the lottery seat: its
	// entity holds the one ticket outside the ranking.
	require.ElementsMatch(t, []string{c.vals[0].val.String(), c.vals[1].val.String()}, rec.Snapshot.Ranking)
	require.Equal(t, []string{c.vals[2].val.String()}, rec.Drawn)
	kinds := map[int]selectiontypes.SeatKind{}
	for _, s := range rec.Seats {
		kinds[c.indexOf(s.OperatorAddress)] = s.Kind
	}
	require.Equal(t, map[int]selectiontypes.SeatKind{
		0: selectiontypes.SeatKind_SEAT_KIND_RANKING,
		1: selectiontypes.SeatKind_SEAT_KIND_RANKING,
		2: selectiontypes.SeatKind_SEAT_KIND_LOTTERY,
	}, kinds)

	// Block 40 hands CometBFT every seat at its VP power.
	updates := c.updatesByValidator(res)
	require.Len(t, updates, 3)
	for i := 0; i < 3; i++ {
		want := c.vpPower(ctx, i)
		require.Equal(t, want, updates[i], "validator %d", i)
		require.NotEqual(t, int64(stockPower), updates[i], "validator %d: VP must differ from the stock power here", i)
	}
	require.Less(t, updates[2], updates[0], "C's lower WARP gives it less power")

	// The query is the same set.
	as := c.activeSet()
	require.Equal(t, selectiontypes.Mode_MODE_SELECTED, as.Mode)
	require.Equal(t, int64(40), as.LastRotationHeight)
	require.Equal(t, uint64(2), as.LastRotationRound)
	var total int64
	for i, e := range c.activeByValidator(as) {
		require.Equal(t, updates[i], e.Power, "validator %d", i)
		require.Equal(t, kinds[i], e.Kind)
		total += e.Power
	}
	require.Equal(t, total, as.TotalPower)

	// The chain goes on; VP follows WARP at each epoch close.
	res = c.runTo(45)
	ctx = c.ctx()
	as = c.activeSet()
	for i, e := range c.activeByValidator(as) {
		require.Equal(t, c.vpPower(ctx, i), e.Power, "validator %d after the epoch at 45", i)
	}
	c.runTo(47)
	c.requireSelectionInvariant()
	c.requireAllInvariants()
}

// A bonded validator that loses its seat gets power 0 in CometBFT, is not
// scored (its WARP, at or above the threshold, is frozen) and earns no PoP
// reward.
func TestS11UnseatedValidatorIsNotScoredOrPaid(t *testing.T) {
	c := newTestChain(t, withDoubleSignReady(), withFastRounds(), withSelection(1, 1, 1, "0.33"))
	res := c.selectAtForty()

	rec := c.rotationOf(2)
	require.Equal(t, selectiontypes.RotationOutcome_ROTATION_OUTCOME_APPLIED, rec.Outcome)
	// Two seats for three validators of equal stock power: the one that leaves
	// holds 1/3 of the power, above the 0.33 cap, and no seat is free to hold
	// it over. The rotation applies and says so.
	require.False(t, rec.CapMet)
	require.True(t, strings.HasPrefix(rec.Reason, "change cap not met"), rec.Reason)
	require.Len(t, rec.Seats, 2)
	seated := map[int]bool{}
	for _, s := range rec.Seats {
		seated[c.indexOf(s.OperatorAddress)] = true
	}
	out := -1
	for i := 0; i < 3; i++ {
		if !seated[i] {
			out = i
		}
	}
	require.GreaterOrEqual(t, out, 0)
	require.Equal(t, int64(0), c.updatesByValidator(res)[out], "the unseated validator is removed from CometBFT")

	ctx := c.ctx()
	in, err := c.app.SelectionLedger.InConsensusSet(ctx, c.vals[out].val)
	require.NoError(t, err)
	require.False(t, in)
	bonded, err := c.app.StakingKeeper.GetValidator(ctx, c.vals[out].val)
	require.NoError(t, err)
	require.True(t, bonded.IsBonded(), "it stays bonded in x/staking")
	warpAt40 := c.warpOf(ctx, out)

	c.runTo(51) // epochs 9 (block 45) and 10 (block 50) close
	ctx = c.ctx()
	for _, epoch := range []uint64{9, 10} {
		for i := 0; i < 3; i++ {
			_, found, err := c.app.ParticipationKeeper.GetSnapshot(ctx, epoch, c.vals[i].val)
			require.NoError(t, err)
			require.Equal(t, seated[i], found, "epoch %d, validator %d: only seated validators are scored", epoch, i)
		}
		rs, found, err := c.app.RewardsKeeper.GetRewardSnapshot(ctx, epoch, c.vals[out].val)
		require.NoError(t, err)
		require.True(t, found, "epoch %d", epoch)
		require.False(t, rs.Eligible)
		require.Equal(t, "not in the consensus set", rs.Reason, "epoch %d", epoch)
	}
	require.Equal(t, warpAt40.String(), c.warpOf(ctx, out).String(), "the unseated validator's WARP is frozen")
	c.requireSelectionInvariant()
	c.requireAllInvariants()
}

// A round that is not drawn keeps the set: round 1 (never drawn on the
// harness) keeps the stock set, round 3 with no submission keeps the selected
// one.
func TestS11FailedRoundKeepsTheSet(t *testing.T) {
	c := newTestChain(t, withDoubleSignReady(), withFastRounds(), withSelection(2, 1, 1, "0.33"))
	c.runTo(20)
	r1 := c.rotationOf(1)
	require.Equal(t, selectiontypes.RotationOutcome_ROTATION_OUTCOME_SKIPPED, r1.Outcome)
	require.Equal(t, "the round was not drawn", r1.Reason)
	require.Equal(t, selectiontypes.Mode_MODE_STOCK, c.selectionState().Mode)
	for i, e := range c.activeByValidator(c.activeSet()) {
		require.Equal(t, int64(stockPower), e.Power, "validator %d keeps its stock power", i)
	}

	c.runTo(30)
	c.submitGenesis(0, 1, 2)
	c.runTo(40)
	before, err := c.app.SelectionKeeper.Rotations.Get(c.ctx(), 2)
	require.NoError(t, err)
	require.Equal(t, selectiontypes.RotationOutcome_ROTATION_OUTCOME_APPLIED, before.Outcome)

	res := c.runTo(60) // round 3: no submission
	require.Equal(t, randomnessSkipped(), c.draw(3).Outcome.String())
	r3 := c.rotationOf(3)
	require.Equal(t, selectiontypes.RotationOutcome_ROTATION_OUTCOME_SKIPPED, r3.Outcome)
	require.Equal(t, "the round was not drawn", r3.Reason)
	require.Len(t, eventsOf(res, selectiontypes.EventTypeRotationSkipped), 1)

	st := c.selectionState()
	require.Equal(t, selectiontypes.Mode_MODE_SELECTED, st.Mode)
	require.Equal(t, uint64(2), st.LastRotationRound, "the set is still round 2's")
	require.Equal(t, uint64(3), st.LastRound)
	var seats []string
	require.NoError(t, c.app.SelectionKeeper.Seats.Walk(c.ctx(), nil, func(_ []byte, s selectiontypes.Seat) (bool, error) {
		seats = append(seats, s.OperatorAddress+"/"+s.Kind.String())
		return false, nil
	}))
	var want []string
	for _, s := range before.Seats {
		want = append(want, s.OperatorAddress+"/"+s.Kind.String())
	}
	require.ElementsMatch(t, want, seats)
	c.requireSelectionInvariant()
}

func randomnessSkipped() string { return "DRAW_OUTCOME_SKIPPED" }

// Fewer seats than min_seats after an ejection: the module moves to the
// stock set. C = 0 makes C's power 0, which ejects its seat in the block the
// flag is set.
func TestS11FallbackBelowMinSeatsByEjection(t *testing.T) {
	c := newTestChain(t, withDoubleSignReady(), withFastRounds(), withSelection(2, 1, 3, "0.33"))
	c.selectAtForty()
	require.Equal(t, selectiontypes.Mode_MODE_SELECTED, c.selectionState().Mode)

	require.NoError(t, c.app.ComplianceKeeper.SetCompliance(c.ctx(), c.vals[2].val, false,
		compliancetypes.ComplianceEventType_COMPLIANCE_EVENT_TYPE_EXTERNAL_FLAG, "test"))
	res := c.nextBlock(time.Second) // 41

	ej := requireOnlyOne(t, res, selectiontypes.EventTypeSeatEjected)
	require.Equal(t, selectiontypes.ReasonNonCompliant, attrOf(ej, selectiontypes.AttributeKeyReason))
	fb := requireOnlyOne(t, res, selectiontypes.EventTypeFallback)
	require.Equal(t, "seats below min_seats", attrOf(fb, selectiontypes.AttributeKeyReason))

	st := c.selectionState()
	require.Equal(t, selectiontypes.Mode_MODE_STOCK, st.Mode)
	require.Equal(t, "seats below min_seats", st.ModeReason)
	// The stock set is what x/staking bonds: all three, C = 0 is not a
	// staking fact, at their stock power. All three are in the set CometBFT
	// holds already, so the stock step moves no power through the cap.
	updates := c.updatesByValidator(res)
	require.Equal(t, map[int]int64{0: stockPower, 1: stockPower, 2: stockPower}, updates)
	for i, e := range c.activeByValidator(c.activeSet()) {
		require.Equal(t, int64(stockPower), e.Power, "validator %d", i)
		require.Equal(t, selectiontypes.SeatKind_SEAT_KIND_STOCK, e.Kind)
	}
	c.nextBlock(time.Second)
	c.requireSelectionInvariant()
}

// belowThresholdAtSnapshot runs to the round-2 snapshot with C's WARP under
// the threshold: the pool is A and B, both ranked, and there is no ticket.
func (c *testChain) belowThresholdAtSnapshot() {
	c.t.Helper()
	c.runTo(26)
	c.setWarp(2, "60")
	c.runTo(29)
	snap, err := c.app.SelectionKeeper.Snapshot.Get(c.ctx())
	require.NoError(c.t, err)
	var cReason string
	for _, cand := range snap.Candidates {
		if cand.OperatorAddress == c.vals[2].val.String() {
			cReason = cand.Excluded
		}
	}
	require.Equal(c.t, "warp below threshold", cReason)
	require.Empty(c.t, snap.Tickets, "C's entity is the only one outside the ranking, and it is not in the pool")
}

// The WARP threshold is the pool's condition, not the seat's: C, out of the
// pool, still holds 1/3 of the power CometBFT has, so the change cap holds it
// over into the free third seat.
func TestS11LeaverBelowTheThresholdIsHeldOver(t *testing.T) {
	c := newTestChain(t, withDoubleSignReady(), withFastRounds(), withSelection(2, 1, 3, "0.33"))
	c.belowThresholdAtSnapshot()
	c.runTo(30)
	c.submitGenesis(0, 1, 2)
	c.runTo(40)
	rec := c.rotationOf(2)
	require.Equal(t, selectiontypes.RotationOutcome_ROTATION_OUTCOME_APPLIED, rec.Outcome, rec.Reason)
	require.True(t, rec.CapMet)
	require.Equal(t, []string{c.vals[2].val.String()}, rec.HeldOver)
	kinds := map[int]selectiontypes.SeatKind{}
	for _, s := range rec.Seats {
		kinds[c.indexOf(s.OperatorAddress)] = s.Kind
	}
	require.Equal(t, selectiontypes.SeatKind_SEAT_KIND_HELD_OVER, kinds[2])
	require.Equal(t, "0.000000000000000000", rec.OutShare.String())
	c.requireSelectionInvariant()
}

// A rotation that yields fewer seats than min_seats falls back to the stock
// set: C is out of the pool and, with C = 0 after the snapshot, cannot be
// held over either.
func TestS11FallbackBelowMinSeatsAtRotation(t *testing.T) {
	c := newTestChain(t, withDoubleSignReady(), withFastRounds(), withSelection(2, 1, 3, "0.33"))
	c.belowThresholdAtSnapshot()
	c.runTo(30)
	c.submitGenesis(0, 1, 2)
	c.runTo(35)
	require.NoError(t, c.app.ComplianceKeeper.SetCompliance(c.ctx(), c.vals[2].val, false,
		compliancetypes.ComplianceEventType_COMPLIANCE_EVENT_TYPE_EXTERNAL_FLAG, "test"))
	res := c.runTo(40)
	rec := c.rotationOf(2)
	require.Equal(t, selectiontypes.RotationOutcome_ROTATION_OUTCOME_FALLBACK, rec.Outcome)
	// C's third leaves with the power it had: the cap is not met either.
	require.Equal(t, "below min_seats; change cap not met", rec.Reason)
	require.False(t, rec.CapMet)
	require.Equal(t, "0.333333333333333333", rec.OutShare.String())
	st := c.selectionState()
	require.Equal(t, selectiontypes.Mode_MODE_STOCK, st.Mode)
	require.Equal(t, "rotation below min_seats", st.ModeReason)
	require.Empty(t, res.ValidatorUpdates, "the stock set was already in CometBFT")
	c.requireSelectionInvariant()
}

// Switching selection off moves to the stock set from the next block; here in
// one step, since CometBFT holds every bonded validator and the step only
// gives them their stock powers back (an entrant would come in under the
// cap: TestS11SwitchOffMovesTowardTheStockSetUnderTheCap). Rounds that close
// while it is off are passed over; switching it on again selects at the next
// round.
func TestS11SwitchOffGivesTheStockSet(t *testing.T) {
	c := newTestChain(t, withDoubleSignReady(), withFastRounds(), withSelection(2, 1, 1, "0.33"))
	c.selectAtForty()
	c.nextBlock(time.Second) // 41

	gov := authtypes.NewModuleAddress(govtypes.ModuleName).String()
	params, err := c.app.SelectionKeeper.Params.Get(c.ctx())
	require.NoError(t, err)
	off := params
	off.Enabled = false
	require.Error(t, c.deliverViaRouter(c.ctx(), &selectiontypes.MsgUpdateParams{Authority: c.vals[0].addr.String(), Params: off}),
		"only x/gov changes the params")
	require.NoError(t, c.deliverViaRouter(c.ctx(), &selectiontypes.MsgUpdateParams{Authority: gov, Params: off}))

	res := c.nextBlock(time.Second) // 42
	require.Equal(t, map[int]int64{0: stockPower, 1: stockPower, 2: stockPower}, c.updatesByValidator(res))
	st := c.selectionState()
	require.Equal(t, selectiontypes.Mode_MODE_STOCK, st.Mode)
	require.Equal(t, "selection disabled", st.ModeReason)
	n := 0
	require.NoError(t, c.app.SelectionKeeper.Seats.Walk(c.ctx(), nil, func([]byte, selectiontypes.Seat) (bool, error) {
		n++
		return false, nil
	}))
	require.Zero(t, n, "no seats while off")

	// Round 3 is drawn while off: passed over, no rotation recorded.
	c.runTo(50)
	c.submitGenesis(0, 1, 2)
	res = c.runTo(60)
	require.Equal(t, "DRAW_OUTCOME_DRAWN", c.draw(3).Outcome.String())
	require.Empty(t, res.ValidatorUpdates)
	_, err = c.app.SelectionKeeper.Rotations.Get(c.ctx(), 3)
	require.Error(t, err, "no rotation while off")
	require.Equal(t, uint64(3), c.selectionState().LastRound)

	// On again: round 4 selects.
	params.Enabled = true
	require.NoError(t, c.deliverViaRouter(c.ctx(), &selectiontypes.MsgUpdateParams{Authority: gov, Params: params}))
	c.runTo(70)
	c.submitGenesis(0, 1, 2)
	res = c.runTo(80)
	require.Equal(t, selectiontypes.RotationOutcome_ROTATION_OUTCOME_APPLIED, c.rotationOf(4).Outcome)
	require.Equal(t, selectiontypes.Mode_MODE_SELECTED, c.selectionState().Mode)
	ctx := c.ctx()
	for i, p := range c.updatesByValidator(res) {
		require.Equal(t, c.vpPower(ctx, i), p, "validator %d", i)
	}
	c.requireSelectionInvariant()
}

// A seated validator double-signs: CometBFT reports its VP power, the burn is
// 10% of its stake at the infraction (the stock power), and x/compliance
// records the stock power. It is ejected at the same block.
func TestS11DoubleSignBySeatedValidatorBurnsTenPercentOfStake(t *testing.T) {
	c := newTestChain(t, withDoubleSignReady(), withFastRounds(), withSelection(2, 1, 1, "0.33"))
	c.selectAtForty()
	c.runTo(43)
	ctx := c.ctx()

	as := c.activeByValidator(c.activeSet())
	vp := as[2].Power
	require.NotEqual(t, int64(stockPower), vp)
	o := offence{idx: 2, height: c.height, time: c.time, power: vp} // what CometBFT reports

	stock, err := c.app.SelectionLedger.StockPowerAt(ctx, c.consAddr(2), o.height, vp)
	require.NoError(t, err)
	require.Equal(t, int64(stockPower), stock)
	want := c.expectSlash(ctx, c.consAddr(2), o.height-sdk.ValidatorUpdateDelay, stockPower, dec010)
	require.Equal(t, scnInt(validatorSelfSCN/10).String(), want.String(), "10% of 300,000 SCN")
	atVP := c.expectSlash(ctx, c.consAddr(2), o.height-sdk.ValidatorUpdateDelay, vp, dec010)
	require.NotEqual(t, want.String(), atVP.String(), "the VP power would burn a different amount")

	before := c.supply()
	tokens := c.tokens(ctx, c.vals[2].val)
	res := c.misbehave(o) // 44
	require.Equal(t, want.String(), before.Sub(c.supply()).String(), "exactly 10% of the stake was burned")
	require.Equal(t, tokens.Sub(want).String(), c.tokens(c.ctx(), c.vals[2].val).String())

	offs := c.allOffences()
	require.Len(t, offs, 1)
	require.Equal(t, int64(stockPower), offs[0].Power, "x/compliance records the stock power")

	// Jailed: ejected in the same block, the others keep their seats.
	require.Equal(t, "jailed", attrOf(requireOnlyOne(t, res, selectiontypes.EventTypeSeatEjected), selectiontypes.AttributeKeyReason))
	require.Equal(t, int64(0), c.updatesByValidator(res)[2])
	in, err := c.app.SelectionLedger.InConsensusSet(c.ctx(), c.vals[2].val)
	require.NoError(t, err)
	require.False(t, in)
	require.Equal(t, selectiontypes.Mode_MODE_SELECTED, c.selectionState().Mode)
	c.requireAlive()
	c.requireSelectionInvariant()
}

// Fees are split by x/distribution in proportion to the commit's powers, which
// are the VP powers once the set is selected.
func TestS11FeesAreSplitByVotingPower(t *testing.T) {
	c := newTestChain(t, withDoubleSignReady(), withFastRounds(), withSelection(2, 1, 1, "0.33"))
	c.selectAtForty()
	c.runTo(42)
	ctx := c.ctx()

	as := c.activeByValidator(c.activeSet())
	var votes []abci.VoteInfo
	var total int64
	for i := 0; i < 3; i++ {
		votes = append(votes, abci.VoteInfo{
			Validator:   abci.Validator{Address: c.consAddr(i), Power: as[i].Power},
			BlockIdFlag: cmtproto.BlockIDFlagCommit,
		})
		total += as[i].Power
	}
	require.NotEqual(t, as[0].Power, as[2].Power)

	fee := math.NewInt(1_000_000_007)
	require.NoError(t, c.app.BankKeeper.SendCoinsFromAccountToModule(ctx, c.delegators[0].addr, authtypes.FeeCollectorName,
		sdk.NewCoins(sdk.NewCoin(stakeenginetypes.BondDenom, fee))))
	tax, err := c.app.DistrKeeper.GetCommunityTax(ctx)
	require.NoError(t, err)
	before := make([]math.LegacyDec, 3)
	for i := 0; i < 3; i++ {
		before[i] = c.outstanding(ctx, i)
	}

	c.height++
	c.time = c.time.Add(time.Second)
	_, err = c.app.FinalizeBlock(&abci.RequestFinalizeBlock{
		Height:            c.height,
		Time:              c.time,
		DecidedLastCommit: abci.CommitInfo{Votes: votes},
		ProposerAddress:   c.consKeys[0].PubKey().Address(),
	})
	require.NoError(t, err)
	_, err = c.app.Commit()
	require.NoError(t, err)
	require.NotZero(t, c.height%5, "no epoch closes in this block")

	// x/distribution's AllocateTokens, step by step.
	multiplier := math.LegacyNewDecFromInt(fee).MulTruncate(math.LegacyOneDec().Sub(tax))
	got := make([]math.LegacyDec, 3)
	for i := 0; i < 3; i++ {
		fraction := math.LegacyNewDec(as[i].Power).QuoTruncate(math.LegacyNewDec(total))
		want := multiplier.MulTruncate(fraction)
		got[i] = c.outstanding(c.ctx(), i).Sub(before[i])
		require.Equal(t, want.String(), got[i].String(), "validator %d", i)
	}
	require.True(t, got[2].LT(got[0]), "the split follows the commit's powers, and C's is the smallest")
}

func (c *testChain) outstanding(ctx sdk.Context, idx int) math.LegacyDec {
	c.t.Helper()
	r, err := c.app.DistrKeeper.GetValidatorOutstandingRewards(ctx, c.vals[idx].val)
	require.NoError(c.t, err)
	return r.Rewards.AmountOf(stakeenginetypes.BondDenom)
}

// clearSelection puts the app in the state a v0.11.1 node leaves: no
// x/selection state and no entry in the module version map.
func clearSelection(t *testing.T, c *testChain, ctx sdk.Context) {
	t.Helper()
	k, l := c.app.SelectionKeeper, c.app.SelectionLedger
	require.NoError(t, k.Params.Remove(ctx))
	require.NoError(t, k.State.Remove(ctx))
	require.NoError(t, k.Seats.Clear(ctx, nil))
	require.NoError(t, k.Snapshot.Remove(ctx))
	require.NoError(t, k.Rotations.Clear(ctx, nil))
	require.NoError(t, l.Mirror.Clear(ctx, nil))
	require.NoError(t, l.Stock.Clear(ctx, nil))
	require.NoError(t, l.Pending.Remove(ctx))
	require.NoError(t, l.Unwatched.Clear(ctx, nil))
	store := ctx.KVStore(c.app.GetKey(upgradetypes.StoreKey))
	store.Delete(append([]byte{upgradetypes.VersionMapByte}, selectiontypes.ModuleName...))
	vm, err := c.app.UpgradeKeeper.GetModuleVersionMap(ctx)
	require.NoError(t, err)
	require.NotContains(t, vm, selectiontypes.ModuleName)
}

const testUpgradeSelection = "s11-selection-test"

// The upgrade function on a one-validator chain shaped as v0.11.1 leaves it
// (the DevNet): the upgrade block changes nothing in CometBFT, the chain keeps
// signing, and the first round after it seats the validator by ranking at its
// VP power. A newcomer with A's stake, bonded in stock mode, is the stock
// step's exempt entrant (W3-F2: in a set of one an equal entrant is half the
// power, above every cap), limited to a quarter of the power until it signs;
// A alone commits every block meanwhile. Every block carries a commit.
func TestS11UpgradeOnAOneValidatorChain(t *testing.T) {
	c := newTestChain(t, withFastRounds(), withDoubleSignReady(), withOnlyValidatorA(testCapFloorSCN))
	c.comet.signing = true
	c.runTo(3)
	ctx := c.ctx()
	clearSelection(t, c, ctx)
	c.app.UpgradeKeeper.SetUpgradeHandler(testUpgradeSelection,
		func(goCtx context.Context, _ upgradetypes.Plan, fromVM module.VersionMap) (module.VersionMap, error) {
			vm, err := c.app.ModuleManager.RunMigrations(goCtx, c.app.Configurator(), fromVM)
			if err != nil {
				return nil, err
			}
			return vm, upgradeV0120Selection(sdk.UnwrapSDKContext(goCtx), c.app)
		})
	require.NoError(t, c.app.UpgradeKeeper.ScheduleUpgrade(ctx, upgradetypes.Plan{Name: testUpgradeSelection, Height: c.height + 1}))

	logs := captureBlockLogs(t, c.app)
	res := c.nextBlock(time.Second) // 4: the upgrade block
	require.Contains(t, logs.String(), "v0.12.0: x/selection in stock mode")
	require.Empty(t, res.ValidatorUpdates, "the upgrade block changes nothing in CometBFT")
	require.Equal(t, []string{selectiontypes.StoreKey}, storeUpgradesV0120Selection())

	ctx = c.ctx()
	vm, err := c.app.UpgradeKeeper.GetModuleVersionMap(ctx)
	require.NoError(t, err)
	require.Equal(t, uint64(1), vm[selectiontypes.ModuleName])
	params, err := c.app.SelectionKeeper.Params.Get(ctx)
	require.NoError(t, err)
	want := selectiontypes.DefaultParams()
	want.MinSeats = 1
	require.Equal(t, want, params, "the defaults with min_seats 1, not the default genesis's 4")
	st := c.selectionState()
	require.Equal(t, selectiontypes.Mode_MODE_STOCK, st.Mode)
	require.Equal(t, "upgrade v0.12.0", st.ModeReason)
	as := c.activeByValidator(c.activeSet())
	require.Len(t, as, 1)
	require.Equal(t, int64(stockPower), as[0].Power)
	p, err := c.app.SelectionLedger.StockPowerAt(ctx, c.consAddr(0), c.height+2, 0)
	require.NoError(t, err)
	require.Equal(t, int64(stockPower), p, "the stock-power history is seeded")

	// Block 5: D is created and a delegator brings it to A's stake.
	create, err := stakingtypes.NewMsgCreateValidator(c.fourth.val.String(), newConsKey("fourth").PubKey(),
		scnCoin(20_000), stakingtypes.Description{Moniker: "fourth"},
		stakingtypes.NewCommissionRates(math.LegacyZeroDec(), testMaxCommission(), testMaxChangeCommission()), math.OneInt())
	require.NoError(t, err)
	d := c.delegators[0]
	res = c.nextBlock(time.Second, c.signedTx(c.fourth, create),
		c.signedTx(d, msgDelegate(d.addr.String(), c.fourth.val.String(), scnInt(validatorSelfSCN-20_000))))
	for _, r := range res.TxResults {
		require.Equal(t, uint32(0), r.Code, r.Log)
	}
	ev := requireOnlyOne(t, res, selectiontypes.EventTypeStockStep)
	require.Equal(t, c.fourth.val.String(), attrOf(ev, selectiontypes.AttributeKeyExempt))
	require.Equal(t, "false", attrOf(ev, selectiontypes.AttributeKeyCapMet))
	c.comet.requireNames("A", "fourth")
	require.Equal(t, int64(stockPower/3), c.comet.power("fourth"), "a quarter of the power until it signs")
	c.runTo(8) // D signs block 7; block 8 carries that commit
	require.Equal(t, int64(stockPower), c.comet.power("fourth"))

	c.runTo(30)
	c.submitGenesis(0)
	res = c.runTo(40)
	rec := c.rotationOf(2)
	require.Equal(t, selectiontypes.RotationOutcome_ROTATION_OUTCOME_APPLIED, rec.Outcome, rec.Reason)
	// D has no entity yet, so it is not in the pool: it is a leaver, and at
	// half of the power the cap holds it over.
	require.Len(t, rec.Seats, 2)
	require.Equal(t, c.vals[0].val.String(), rec.Seats[0].OperatorAddress)
	require.Equal(t, selectiontypes.SeatKind_SEAT_KIND_RANKING, rec.Seats[0].Kind)
	require.Equal(t, []string{c.fourth.val.String()}, rec.HeldOver)
	ctx = c.ctx()
	require.Equal(t, c.vpPower(ctx, 0), c.comet.power("A"))
	require.NotEqual(t, int64(stockPower), c.vpPower(ctx, 0))
	c.runTo(43)
	require.Equal(t, int64(43), c.app.LastBlockHeight())
	c.requireSelectionInvariant()
	c.requireAllInvariants()
}

// An exported chain in selected mode restarts in stock mode at the stock set,
// with the stock-power history and the rotation records kept.
func TestS11ExportRestartsInStockMode(t *testing.T) {
	c := newTestChain(t, withDoubleSignReady(), withFastRounds(), withSelection(2, 1, 1, "0.33"))
	c.selectAtForty()
	c.runTo(42)
	want, err := c.app.SelectionKeeper.ExportGenesis(c.ctx())
	require.NoError(t, err)
	require.Equal(t, selectiontypes.Mode_MODE_SELECTED, want.State.Mode)
	require.NotEmpty(t, want.StockHistory)

	fresh := c.reimport(t)
	ictx := fresh.GetContextForFinalizeBlock(nil)
	got, err := fresh.SelectionKeeper.ExportGenesis(ictx)
	require.NoError(t, err)
	require.Equal(t, selectiontypes.Mode_MODE_STOCK, got.State.Mode)
	require.Equal(t, "genesis", got.State.ModeReason)
	require.Equal(t, want.Rotations, got.Rotations)
	require.Equal(t, want.StockHistory, got.StockHistory)
	require.Equal(t, want.Params, got.Params)

	var powers []int64
	require.NoError(t, fresh.SelectionLedger.Mirror.Walk(ictx, nil, func(_ []byte, v selectiontypes.ConsensusValidator) (bool, error) {
		powers = append(powers, v.Power)
		return false, nil
	}))
	sort.Slice(powers, func(i, j int) bool { return powers[i] < powers[j] })
	require.Equal(t, []int64{stockPower, stockPower, stockPower}, powers)
}

// reimport exports the chain and initialises a fresh app from it; the state
// InitChain wrote is in the fresh app's finalize-block context.
func (c *testChain) reimport(t *testing.T) *App {
	t.Helper()
	exported, err := c.app.ExportAppStateAndValidators(false, nil, nil)
	require.NoError(t, err)
	fresh := New(log.NewNopLogger(), dbm.NewMemDB(), nil, true,
		simtestutil.AppOptionsMap{flags.FlagHome: t.TempDir()}, baseapp.SetChainID(testChainID))
	_, err = fresh.InitChain(&abci.RequestInitChain{
		ChainId:         testChainID,
		Time:            c.time,
		InitialHeight:   exported.Height,
		ConsensusParams: &exported.ConsensusParams,
		AppStateBytes:   exported.AppState,
	})
	require.NoError(t, err)
	return fresh
}

func (c *testChain) stockRecords(idx int) []selectiontypes.StockRecord {
	c.t.Helper()
	it, err := c.app.SelectionLedger.Stock.Iterate(c.ctx(), collections.NewPrefixedPairRange[[]byte, int64](c.consAddr(idx).Bytes()))
	require.NoError(c.t, err)
	defer func() { _ = it.Close() }()
	var out []selectiontypes.StockRecord
	for ; it.Valid(); it.Next() {
		v, err := it.Value()
		require.NoError(c.t, err)
		out = append(out, v)
	}
	return out
}

func (c *testChain) setEvidenceWindow(blocks int64, age time.Duration) {
	c.t.Helper()
	ctx := c.ctx()
	p := consensusParams(c.t, c, ctx)
	p.Evidence.MaxAgeNumBlocks, p.Evidence.MaxAgeDuration = blocks, age
	setConsensusParams(c.t, c, ctx, p)
}

// The stock-power history follows x/staking's updates, effective two blocks
// after the block that made them, stamped by the block before that; a record
// is pruned only once its successor is older than the evidence window in
// blocks and in time.
func TestS11StockHistoryFollowsStakeAndIsPruned(t *testing.T) {
	c := newTestChain(t)
	c.runTo(3)
	recs := c.stockRecords(0)
	require.Len(t, recs, 1, "the genesis seed")
	require.Equal(t, int64(stockPower), recs[0].Power)
	require.True(t, recs[0].Stamped)
	c.setEvidenceWindow(3, time.Hour)

	d := c.delegators[0]
	c.deliverOK(d, msgDelegate(d.addr.String(), c.vals[0].val.String(), scnInt(1_000)))
	h1 := c.height
	recs = c.stockRecords(0)
	require.Len(t, recs, 2)
	require.Equal(t, h1+2, recs[1].EffectiveHeight)
	require.Equal(t, int64(stockPower+100_000), recs[1].Power)
	require.False(t, recs[1].Stamped)

	c.nextBlock(time.Second) // h1+1 stamps it with its own time
	recs = c.stockRecords(0)
	require.True(t, recs[1].Stamped)
	require.True(t, c.time.Equal(recs[1].TimeBeforeEffective), "stamped %s, block time %s", recs[1].TimeBeforeEffective, c.time)
	ctx := c.ctx()
	for h, want := range map[int64]int64{h1: stockPower, h1 + 1: stockPower, h1 + 2: stockPower + 100_000, h1 + 9: stockPower + 100_000} {
		got, err := c.app.SelectionLedger.StockPowerAt(ctx, c.consAddr(0), h, -1)
		require.NoError(t, err)
		require.Equal(t, want, got, "height %d", h)
	}

	// Older than the window in blocks, not in time: kept.
	for i := 0; i < 4; i++ {
		c.nextBlock(time.Second)
	}
	c.deliverOK(d, msgDelegate(d.addr.String(), c.vals[0].val.String(), scnInt(1_000)))
	h2 := c.height
	require.Len(t, c.stockRecords(0), 3)

	// Older in both: the genesis record goes; h1's stays, its successor is new.
	c.setEvidenceWindow(3, 2*time.Second)
	c.deliverOK(d, msgDelegate(d.addr.String(), c.vals[0].val.String(), scnInt(1_000)))
	recs = c.stockRecords(0)
	require.Len(t, recs, 3)
	require.Equal(t, []int64{h1 + 2, h2 + 2, c.height + 2},
		[]int64{recs[0].EffectiveHeight, recs[1].EffectiveHeight, recs[2].EffectiveHeight})
	got, err := c.app.SelectionLedger.StockPowerAt(c.ctx(), c.consAddr(0), h1, -1)
	require.NoError(t, err)
	require.Equal(t, int64(-1), got, "before the oldest record the reported power is returned")
	c.requireSelectionInvariant()
}
