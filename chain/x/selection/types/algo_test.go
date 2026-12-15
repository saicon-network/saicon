package types_test

import (
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"math/big"
	"testing"

	"cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"

	"github.com/saicon-network/saicon/chain/x/selection/types"
)

func dec(s string) math.LegacyDec { return math.LegacyMustNewDecFromStr(s) }

// opAddr is a deterministic operator address: 20 bytes, the last two the index.
func opAddr(i int) sdk.ValAddress {
	b := make([]byte, 20)
	binary.BigEndian.PutUint16(b[18:], uint16(i))
	b[0] = 0x5a
	return sdk.ValAddress(b)
}

// profile is a compliant validator in its own attested entity "e<i>" with
// stake 1000 + i and the given WARP.
func profile(i int, warp string) types.Profile {
	stake := math.NewInt(int64(1_000_000_000 + i))
	return types.Profile{
		Operator:  opAddr(i),
		Group:     fmt.Sprintf("e%03d", i),
		Verified:  true,
		Warp:      dec(warp),
		Bonded:    stake,
		Capped:    stake,
		Compliant: true,
	}
}

var bigCap = math.NewInt(1_000_000_000_000_000)

func seedOf(s string) []byte {
	h := sha256.Sum256([]byte(s))
	return h[:]
}

// select runs the whole selection on entries: pool, ranking, tickets, draw.
func selectSeats(entries []types.Entry, ranking, lottery uint32, seed []byte) (pool []types.Candidate, rank []string, drawn []types.Ticket) {
	cands := types.BuildPool(entries, 2, bigCap)
	pool = types.Pool(cands)
	rank, tickets := types.BuildTickets(pool, ranking)
	drawn = types.Draw(seed, tickets, lottery)
	return pool, rank, drawn
}

func TestSelectionWithCandidateCounts(t *testing.T) {
	for _, n := range []int{0, 1, 2, 60, 80, 120} {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			var entries []types.Entry
			for i := 0; i < n; i++ {
				// WARP from 99.xx down, distinct per validator.
				entries = append(entries, types.Entry{Profile: profile(i, fmt.Sprintf("%d.5", 99-i%30))})
			}
			pool, rank, drawn := selectSeats(entries, 53, 22, seedOf("round"))
			require.Len(t, pool, n, "every candidate passes")
			wantRank := min(n, 53)
			wantDrawn := min(max(n-53, 0), 22)
			require.Len(t, rank, wantRank)
			require.Len(t, drawn, wantDrawn)
			require.LessOrEqual(t, len(rank)+len(drawn), int(types.MaxSeats))

			seated := map[string]bool{}
			for _, r := range rank {
				require.False(t, seated[r])
				seated[r] = true
			}
			for _, d := range drawn {
				require.False(t, seated[d.Holder], "a ranked validator holds no ticket")
				seated[d.Holder] = true
			}
			// The ranking is the pool's head: WARP descending.
			for i := 1; i < len(rank); i++ {
				require.Equal(t, pool[i].OperatorAddress, rank[i])
				require.False(t, pool[i].Warp.GT(pool[i-1].Warp), "rank %d", i)
			}
		})
	}
}

func TestPoolExcludesAndKeepsReasons(t *testing.T) {
	a := types.Entry{Profile: profile(1, "90")}
	b := types.Entry{Profile: profile(2, "70"), Excluded: types.ReasonWarpBelowThreshold}
	c := types.Entry{Profile: profile(3, "80"), Excluded: types.ReasonNonCompliant}
	cands := types.BuildPool([]types.Entry{b, c, a}, 2, bigCap)
	require.Len(t, cands, 3)
	require.Equal(t, a.Operator.String(), cands[0].OperatorAddress)
	require.Equal(t, uint32(1), cands[0].Rank)
	require.Equal(t, types.ReasonNonCompliant, cands[1].Excluded, "the excluded follow in comparator order")
	require.Equal(t, types.ReasonWarpBelowThreshold, cands[2].Excluded)
	require.True(t, cands[1].Vp.IsZero())
}

// R1: an entity keeps its first two by WARP, then pre-cap VP, then operator
// bytes; the third leaves with "entity seat cap".
func TestEntitySeatCapAndTieBreak(t *testing.T) {
	mk := func(i int, warp string, stake int64) types.Entry {
		p := profile(i, warp)
		p.Group = "acme"
		p.Bonded, p.Capped = math.NewInt(stake), math.NewInt(stake)
		return types.Entry{Profile: p}
	}
	// Same WARP: the larger stake (pre-cap VP) wins; equal both: lower bytes.
	x := mk(7, "80", 5_000)
	y := mk(3, "80", 4_000)
	z := mk(2, "80", 4_000)
	cands := types.BuildPool([]types.Entry{x, y, z}, 2, bigCap)
	require.Equal(t, x.Operator.String(), cands[0].OperatorAddress)
	require.Equal(t, z.Operator.String(), cands[1].OperatorAddress, "equal WARP and VP: the lower operator bytes")
	require.Equal(t, y.Operator.String(), cands[2].OperatorAddress)
	require.Equal(t, types.ReasonEntitySeatCap, cands[2].Excluded)

	// A higher WARP beats a larger stake.
	w := mk(9, "81", 1_000)
	cands = types.BuildPool([]types.Entry{x, y, z, w}, 2, bigCap)
	require.Equal(t, w.Operator.String(), cands[0].OperatorAddress)
	require.Equal(t, x.Operator.String(), cands[1].OperatorAddress)
	require.Equal(t, types.ReasonEntitySeatCap, cands[2].Excluded)
	require.Equal(t, types.ReasonEntitySeatCap, cands[3].Excluded)

	// Another group is not affected.
	other := types.Entry{Profile: profile(11, "70")}
	cands = types.BuildPool([]types.Entry{x, y, z, other}, 2, bigCap)
	require.Len(t, types.Pool(cands), 3)
}

// R1: the kept members share the entity cap in comparator order; the last
// absorbs the truncation, and one left with 0 leaves the pool.
func TestEntityStakeCap(t *testing.T) {
	mk := func(i int, warp string) types.Entry {
		p := profile(i, warp)
		p.Group = "acme"
		p.Bonded, p.Capped = math.NewInt(1_000), math.NewInt(1_000)
		return types.Entry{Profile: p}
	}
	a, b, c := mk(1, "90"), mk(2, "80"), mk(3, "70")
	cands := types.BuildPool([]types.Entry{a, b, c}, 3, math.NewInt(2_500))
	require.Len(t, types.Pool(cands), 3)
	require.Equal(t, "1000", cands[0].Effective.String())
	require.Equal(t, "1000", cands[1].Effective.String())
	require.Equal(t, "500", cands[2].Effective.String())
	require.Equal(t, "350", cands[2].Vp.String(), "floor(500 * 70 / 100)")

	cands = types.BuildPool([]types.Entry{a, b, c}, 3, math.NewInt(2_000))
	require.Len(t, types.Pool(cands), 2)
	require.Equal(t, types.ReasonEntityStakeCap, cands[2].Excluded)
}

// R2: one ticket per attested entity with a member outside the ranking, held
// by its first member there; frozen and ungrouped validators hold none.
func TestTicketsOnePerVerifiedEntity(t *testing.T) {
	mk := func(i int, warp, group string, verified bool) types.Entry {
		p := profile(i, warp)
		p.Group, p.Verified = group, verified
		return types.Entry{Profile: p}
	}
	entries := []types.Entry{
		mk(1, "99", "acme", true),  // ranking
		mk(2, "90", "acme", true),  // acme's ticket holder
		mk(3, "95", "beta", true),  // ranking
		mk(4, "85", "gamma", true), // gamma's ticket
		mk(5, "84", "gamma", true), // seat cap is 2: kept, but gamma has its ticket
		mk(6, "88", "former", false),
		mk(7, "87", opAddr(7).String(), false),
	}
	cands := types.BuildPool(entries, 2, bigCap)
	pool := types.Pool(cands)
	rank, tickets := types.BuildTickets(pool, 2)
	require.Equal(t, []string{opAddr(1).String(), opAddr(3).String()}, rank)
	require.Len(t, tickets, 2)
	require.Equal(t, "acme", tickets[0].EntityId)
	require.Equal(t, opAddr(2).String(), tickets[0].Holder)
	require.Equal(t, types.TicketWeight(dec("90")), tickets[0].Weight)
	require.Equal(t, "gamma", tickets[1].EntityId)
	require.Equal(t, opAddr(4).String(), tickets[1].Holder)
}

func TestQualityAndWeight(t *testing.T) {
	require.Equal(t, uint64(65_123_456), types.Quality(dec("65.123456789")))
	require.Equal(t, uint64(65_123_456)*uint64(65_123_456), types.TicketWeight(dec("65.123456789")))
	require.Equal(t, uint64(100_000_000), types.Quality(dec("100")))
	require.Equal(t, uint64(100_000_000), types.Quality(dec("250")), "bounded")
	require.Zero(t, types.Quality(math.LegacyZeroDec()))
	require.Equal(t, "666666", types.VotingPower(math.NewInt(1_000_000), dec("66.6666669")).String())
}

func TestConsensusPower(t *testing.T) {
	pr := math.NewInt(1_000_000)
	p, err := types.ConsensusPower(math.NewInt(2_999_999), pr)
	require.NoError(t, err)
	require.Equal(t, int64(2), p)
	p, err = types.ConsensusPower(math.NewInt(5), pr)
	require.NoError(t, err)
	require.Equal(t, int64(1), p, "a seat with VP > 0 has power 1 at least")
	p, err = types.ConsensusPower(math.ZeroInt(), pr)
	require.NoError(t, err)
	require.Zero(t, p)
}

// The draw is a function of the seed and the published tickets: the same
// inputs give the same seats, and recomputing it from the formula gives the
// same winners.
func TestLotteryIsDeterministicAndRecomputable(t *testing.T) {
	var tickets []types.Ticket
	for i := 0; i < 40; i++ {
		tickets = append(tickets, types.Ticket{
			EntityId: fmt.Sprintf("e%03d", i),
			Holder:   opAddr(i).String(),
			Weight:   types.TicketWeight(dec(fmt.Sprintf("%d.25", 60+i%40))),
		})
	}
	seed := seedOf("round-7")
	a := types.Draw(seed, tickets, 22)
	b := types.Draw(seed, tickets, 22)
	require.Equal(t, a, b)
	require.Len(t, a, 22)
	require.NotEqual(t, a, types.Draw(seedOf("round-8"), tickets, 22))

	// Recompute from the published inputs with the formula of R2.
	remaining := append([]types.Ticket(nil), tickets...)
	for i := 0; i < 22; i++ {
		total := new(big.Int)
		for _, t := range remaining {
			total.Add(total, new(big.Int).SetUint64(t.Weight))
		}
		h := sha256.New()
		h.Write([]byte("saicon/selection/lottery/v1"))
		h.Write(seed)
		var ib [4]byte
		binary.BigEndian.PutUint32(ib[:], uint32(i))
		h.Write(ib[:])
		r := new(big.Int).Mod(new(big.Int).SetBytes(h.Sum(nil)), total)
		cum := new(big.Int)
		for j, tk := range remaining {
			cum.Add(cum, new(big.Int).SetUint64(tk.Weight))
			if cum.Cmp(r) > 0 {
				require.Equal(t, tk, a[i], "draw %d", i)
				remaining = append(remaining[:j], remaining[j+1:]...)
				break
			}
		}
	}

	// The input order of the draw is the tickets' order: callers pass them in
	// entity id order, so the same set always draws the same way.
	require.Len(t, types.Draw(seed, tickets[:3], 22), 3, "no more draws than tickets")
}

func TestDrawSkipsWeightlessTickets(t *testing.T) {
	tickets := []types.Ticket{
		{EntityId: "a", Holder: opAddr(1).String(), Weight: 0},
		{EntityId: "b", Holder: opAddr(2).String(), Weight: 5},
		{EntityId: "c", Holder: opAddr(3).String(), Weight: 0},
	}
	won := types.Draw(seedOf("x"), tickets, 3)
	require.Len(t, won, 1, "the draw stops when only weightless tickets remain")
	require.Equal(t, "b", won[0].EntityId)
}

// R4: seats of one group share the entity cap; VP is 0 for a non-compliant
// validator.
func TestSeatPowers(t *testing.T) {
	pr := math.NewInt(1_000)
	a, b := profile(1, "80"), profile(2, "60")
	a.Group, b.Group = "acme", "acme"
	a.Capped, b.Capped = math.NewInt(10_000), math.NewInt(10_000)
	c := profile(3, "100")
	c.Capped = math.NewInt(7_000)
	c.Compliant = false
	powers, err := types.SeatPowers([]types.Profile{b, c, a}, math.NewInt(15_000), pr)
	require.NoError(t, err)
	require.Equal(t, "3000", powers[0].VP.String(), "b is second in acme: 5,000 left, at WARP 60")
	require.Equal(t, int64(3), powers[0].Power)
	require.True(t, powers[1].VP.IsZero(), "non-compliant")
	require.Zero(t, powers[1].Power)
	require.Equal(t, "8000", powers[2].VP.String())
	require.Equal(t, int64(8), powers[2].Power)
}

// held is what CometBFT holds: the given validators at power 1,000 each, all
// watched (they have signed since they entered).
func held(ops ...int) []types.Held {
	var out []types.Held
	for _, o := range ops {
		out = append(out, types.Held{Operator: opAddr(o), Power: 1_000, Watched: true})
	}
	return out
}

// equalTargets are compliant validators of their own groups, power 1,000 each
// at power reduction 1,000.
func equalTargets(kind types.SeatKind, ops ...int) []types.Target {
	var out []types.Target
	for _, o := range ops {
		p := profile(o, "100")
		p.Capped = math.NewInt(1_000_000)
		out = append(out, types.Target{Profile: p, Kind: kind})
	}
	return out
}

func leaversOf(ops ...int) map[string]types.Profile {
	out := map[string]types.Profile{}
	for _, t := range equalTargets(types.SeatKind_SEAT_KIND_HELD_OVER, ops...) {
		out[string(t.Profile.Operator)] = t.Profile
	}
	return out
}

func capRun(t *testing.T, current []types.Held, targets []types.Target, leavers map[string]types.Profile, cap string, seats uint32) types.CapResult {
	t.Helper()
	res, err := types.ApplyChangeCap(types.CapInput{
		Current: current, Targets: targets, Leavers: leavers,
		Cap: dec(cap), Seats: seats, EntityCap: bigCap, PowerReduction: math.NewInt(1_000),
	})
	require.NoError(t, err)
	return res
}

func seatOps(res types.CapResult) []sdk.ValAddress {
	var out []sdk.ValAddress
	for _, s := range res.Seats {
		out = append(out, s.Profile.Operator)
	}
	return out
}

func TestChangeCapNoChange(t *testing.T) {
	res := capRun(t, held(1, 2, 3, 4), equalTargets(types.SeatKind_SEAT_KIND_RANKING, 1, 2, 3, 4), nil, "0.25", 4)
	require.True(t, res.Met)
	require.True(t, res.InShare.IsZero())
	require.True(t, res.OutShare.IsZero())
	require.Len(t, res.Seats, 4)
}

func TestChangeCapOneSwapOfFourFits(t *testing.T) {
	res := capRun(t, held(1, 2, 3, 4), equalTargets(types.SeatKind_SEAT_KIND_RANKING, 1, 2, 3, 5), leaversOf(4), "0.25", 4)
	require.True(t, res.Met)
	require.Equal(t, "0.250000000000000000", res.InShare.String())
	require.Equal(t, "0.250000000000000000", res.OutShare.String())
	require.Empty(t, res.Deferred)
	require.Empty(t, res.HeldOver)
}

// Two swaps of four: one entrant waits, the largest leaver is held over, and
// the set moves by one seat.
func TestChangeCapDefersAndHoldsOver(t *testing.T) {
	targets := append(equalTargets(types.SeatKind_SEAT_KIND_RANKING, 1, 2, 5), equalTargets(types.SeatKind_SEAT_KIND_LOTTERY, 6)...)
	res := capRun(t, held(1, 2, 3, 4), targets, leaversOf(3, 4), "0.25", 4)
	require.True(t, res.Met, "in %s out %s", res.InShare, res.OutShare)
	require.Equal(t, []sdk.ValAddress{opAddr(6)}, res.Deferred, "the last lottery draw waits")
	require.Equal(t, []sdk.ValAddress{opAddr(3)}, res.HeldOver, "equal power: the lower operator bytes")
	require.Equal(t, []sdk.ValAddress{opAddr(1), opAddr(2), opAddr(5), opAddr(3)}, seatOps(res))
	require.Equal(t, types.SeatKind_SEAT_KIND_HELD_OVER, res.Seats[3].Kind)
}

// A three-seat set cannot change at all under a cap below 1/3: any newcomer
// holds a third of the power. The set stays as it is.
func TestChangeCapSmallSetStays(t *testing.T) {
	res := capRun(t, held(1, 2, 3), equalTargets(types.SeatKind_SEAT_KIND_RANKING, 1, 2, 4), leaversOf(3), "0.33", 3)
	require.True(t, res.Met)
	require.Equal(t, []sdk.ValAddress{opAddr(4)}, res.Deferred)
	require.Equal(t, []sdk.ValAddress{opAddr(3)}, res.HeldOver)
	require.Equal(t, []sdk.ValAddress{opAddr(1), opAddr(2), opAddr(3)}, seatOps(res))
}

// A stock set larger than the seats shrinking: no entrant to defer and no
// seat to hold into, so the rotation applies what it has, unmet.
func TestChangeCapUnmeetable(t *testing.T) {
	res := capRun(t, held(1, 2, 3, 4, 5), equalTargets(types.SeatKind_SEAT_KIND_RANKING, 1, 2, 3), leaversOf(4, 5), "0.25", 3)
	require.False(t, res.Met)
	require.Equal(t, "0.400000000000000000", res.OutShare.String())
	require.Len(t, res.Seats, 3)
	require.Empty(t, res.HeldOver)
}

// A leaver that cannot hold a seat (not in Leavers) is never held over.
func TestChangeCapHoldsOnlyEligibleLeavers(t *testing.T) {
	res := capRun(t, held(1, 2, 3, 4), equalTargets(types.SeatKind_SEAT_KIND_RANKING, 1, 2), nil, "0.25", 4)
	require.False(t, res.Met)
	require.Empty(t, res.HeldOver)
	require.Equal(t, "0.500000000000000000", res.OutShare.String())
}

// An entrant of equal power in a set of one or two is a half or a third of the
// power: above every allowed cap. Nothing fits, every validator held is
// watched, so exactly one entrant is admitted, the first in priority order,
// with the cap reported not met (S11 F2). A set of three admits an equal
// entrant normally at 0.25.
func TestChangeCapExemptsOneEntrantInASmallSet(t *testing.T) {
	for _, c := range []string{"0.25", "0.33"} {
		// One incumbent, two equal newcomers.
		res := capRun(t, held(1), equalTargets(types.SeatKind_SEAT_KIND_RANKING, 1, 2, 3), nil, c, 75)
		require.False(t, res.Met, "cap %s", c)
		require.Equal(t, opAddr(2), res.Exempt, "the highest-priority entrant")
		require.Equal(t, []sdk.ValAddress{opAddr(1), opAddr(2)}, seatOps(res))
		require.Equal(t, []sdk.ValAddress{opAddr(3)}, res.Deferred)
		require.Equal(t, "0.500000000000000000", res.InShare.String())

		// Two incumbents, one newcomer: a third.
		res = capRun(t, held(1, 2), equalTargets(types.SeatKind_SEAT_KIND_RANKING, 1, 2, 3), nil, c, 75)
		require.False(t, res.Met)
		require.Equal(t, opAddr(3), res.Exempt)
		require.Len(t, res.Seats, 3)
	}
	// Three incumbents: the newcomer fits under 0.25 and is no exemption.
	res := capRun(t, held(1, 2, 3), equalTargets(types.SeatKind_SEAT_KIND_RANKING, 1, 2, 3, 4), nil, "0.25", 75)
	require.True(t, res.Met)
	require.Nil(t, res.Exempt)
	require.Len(t, res.Seats, 4)

	// The DevNet: one validator at power 100,039,999; a newcomer of 42,000
	// SCN at WARP 80 no longer waits for ever (F2's reproduction).
	inc := profile(1, "99.999999999999999995")
	inc.Capped = math.NewInt(100_040_000_000_000)
	nc := profile(2, "80")
	nc.Capped = math.NewInt(42_000_000_000_000)
	res, err := types.ApplyChangeCap(types.CapInput{
		Current: []types.Held{{Operator: inc.Operator, Power: 100_039_999, Watched: true}},
		Targets: []types.Target{{Profile: inc, Kind: types.SeatKind_SEAT_KIND_RANKING}, {Profile: nc, Kind: types.SeatKind_SEAT_KIND_RANKING}},
		Cap:     dec("0.25"), Seats: 75, EntityCap: bigCap, PowerReduction: math.NewInt(1_000_000),
	})
	require.NoError(t, err)
	require.Equal(t, nc.Operator, res.Exempt)
	require.Len(t, res.Seats, 2)
}

// The exemption never stacks a second validator that has not signed: while
// one held validator is unwatched, a newcomer that does not fit waits.
func TestChangeCapExemptionWaitsForTheLastEntrantToSign(t *testing.T) {
	cur := held(1, 2)
	cur[1].Watched = false
	res := capRun(t, cur, equalTargets(types.SeatKind_SEAT_KIND_RANKING, 1, 2, 3), nil, "0.25", 75)
	require.Nil(t, res.Exempt)
	require.Equal(t, []sdk.ValAddress{opAddr(3)}, res.Deferred)
	require.Equal(t, []sdk.ValAddress{opAddr(1), opAddr(2)}, seatOps(res))
	require.Equal(t, "0.500000000000000000", res.InShare.String(), "the held validator that has not signed counts")
	require.False(t, res.Met)
}

// The exempt entrant is the highest-priority deferred one, whatever its size
// (S11 F2); a second deferred entrant waits. LimitUnwatched, not the
// exemption, keeps its CometBFT power within the cap until it signs.
func TestChangeCapExemptsTheHighestPriorityEntrant(t *testing.T) {
	big := func(o int, power int64) types.Target {
		p := profile(o, "100")
		p.Capped = math.NewInt(power * 1_000)
		return types.Target{Profile: p, Kind: types.SeatKind_SEAT_KIND_STOCK}
	}
	targets := append(equalTargets(types.SeatKind_SEAT_KIND_STOCK, 1, 2, 3), big(4, 1_600), big(5, 1_200))
	// 4 alone is 1600/4600 = 0.35, 5 alone 1200/4200 = 0.29: neither fits
	// under 0.25, and 4 comes first.
	res := capRun(t, held(1, 2, 3), targets, nil, "0.25", 75)
	require.Equal(t, opAddr(4), res.Exempt)
	require.Equal(t, []sdk.ValAddress{opAddr(5)}, res.Deferred)
	require.Equal(t, "0.347826086956521739", res.InShare.String())
	require.False(t, res.Met)

	// No seat free: no exemption.
	res = capRun(t, held(1, 2, 3), targets, nil, "0.25", 3)
	require.Nil(t, res.Exempt)
	require.Len(t, res.Seats, 3)
}

// LimitUnwatched scales the unwatched powers by one factor so that they hold
// at most the limit; it leaves a set within the limit, or one with no
// watched or no unwatched power, as it is.
func TestLimitUnwatched(t *testing.T) {
	share := func(powers []int64, unwatched []bool) math.LegacyDec {
		var u, all int64
		for i, p := range powers {
			all += p
			if unwatched[i] {
				u += p
			}
		}
		return math.LegacyNewDec(u).QuoInt64(all)
	}
	for _, c := range []struct {
		name      string
		powers    []int64
		unwatched []bool
		limit     string
		want      []int64
	}{
		// One watched validator and an equal entrant: 1/2 down to 1/4.
		{"one and one", []int64{1_000, 1_000}, []bool{false, true}, "0.25", []int64{1_000, 333}},
		{"one and one at 0.33", []int64{1_000, 1_000}, []bool{false, true}, "0.33", []int64{1_000, 492}},
		// Two watched and an equal entrant: 1/3 down to 1/4.
		{"two and one", []int64{1_000, 1_000, 1_000}, []bool{false, false, true}, "0.25", []int64{1_000, 1_000, 666}},
		// Two unwatched of unequal power keep their ratio.
		{"two unwatched", []int64{3_000, 1_000, 3_000}, []bool{false, true, true}, "0.25", []int64{3_000, 250, 750}},
		// Within the limit: unchanged.
		{"within", []int64{1_000, 1_000, 1_000, 1_000}, []bool{false, false, false, true}, "0.25", []int64{1_000, 1_000, 1_000, 1_000}},
		// Nobody to compare with: unchanged.
		{"all unwatched", []int64{1_000, 1_000}, []bool{true, true}, "0.25", []int64{1_000, 1_000}},
		{"all watched", []int64{1_000, 1_000}, []bool{false, false}, "0.25", []int64{1_000, 1_000}},
		// Never 0: a member's power cannot be 0.
		{"at least one", []int64{3, 1_000}, []bool{false, true}, "0.05", []int64{3, 1}},
		// The DevNet's one validator and a 42,000 SCN newcomer at WARP 80.
		{"devnet", []int64{100_039_999, 33_600_000}, []bool{false, true}, "0.25", []int64{100_039_999, 33_346_666}},
	} {
		got := types.LimitUnwatched(c.powers, c.unwatched, dec(c.limit))
		require.Equal(t, c.want, got, c.name)
		if c.name != "all unwatched" && c.name != "at least one" {
			require.False(t, share(got, c.unwatched).GT(dec(c.limit)), c.name)
		}
	}
	// The input is not changed.
	in := []int64{1_000, 1_000}
	types.LimitUnwatched(in, []bool{false, true}, dec("0.25"))
	require.Equal(t, []int64{1_000, 1_000}, in)
}

// The floor of 1 per unwatched validator is LimitUnwatched's one exception
// (S11 W3b-F5, the reviewer's probe): it adds less than one unit per
// unwatched validator, so the watched validators keep more than 2/3 whenever
// their power W satisfies W·(1-3·limit) > 2n·(1-limit), n the number of
// unwatched validators: W > 6n at 0.25, W > 134n at 0.33. This pins the
// condition: it holds at and above it for every n up to 75 and three shapes
// of the unwatched powers, and the floor does break the bound some way below
// it, so the condition is not idle.
func TestLimitUnwatchedFloorBound(t *testing.T) {
	watchedKeepsTwoThirds := func(w int64, unwatched []int64, limit math.LegacyDec) bool {
		powers := append([]int64{w}, unwatched...)
		marks := make([]bool, len(powers))
		for i := 1; i < len(marks); i++ {
			marks[i] = true
		}
		var u int64
		for _, p := range types.LimitUnwatched(powers, marks, limit)[1:] {
			u += p
		}
		return 3*w > 2*(w+u)
	}
	for _, c := range []struct {
		limit         string
		num, den      int64 // the threshold: W > 2n·num/den
		lowestFailure int64 // a W/n below the threshold at which the floor breaks it
	}{
		{"0.25", 3, 1, 5},    // (1-0.25)/(1-0.75) = 3
		{"0.33", 67, 1, 130}, // (1-0.33)/(1-0.99) = 67
		{"0.05", 19, 17, 2},  // (1-0.05)/(1-0.15) = 19/17
	} {
		limit := dec(c.limit)
		brokeBelow := false
		for n := int64(1); n <= 75; n++ {
			shapes := map[string][]int64{"equal": {}, "one large": {1_000_000_000}, "one large, rest small": {1_000_000_000}}
			for i := int64(0); i < n; i++ {
				shapes["equal"] = append(shapes["equal"], 1_000_000)
				if i > 0 {
					shapes["one large"] = append(shapes["one large"], 1)
					shapes["one large, rest small"] = append(shapes["one large, rest small"], 1_000)
				}
			}
			wMin := 2*n*c.num/c.den + 1
			for name, unw := range shapes {
				for w := wMin; w < wMin+60; w++ {
					require.True(t, watchedKeepsTwoThirds(w, unw, limit), "limit %s, n %d, %s: W %d", c.limit, n, name, w)
				}
				require.True(t, watchedKeepsTwoThirds(200_000, unw, limit), "one watched validator at the entry floor")
				if !watchedKeepsTwoThirds(c.lowestFailure*n, unw, limit) {
					brokeBelow = true
				}
			}
		}
		require.True(t, brokeBelow, "limit %s: below the condition the floor breaks the bound", c.limit)
	}
}

// When no validator CometBFT holds stays (none is a target, none can be held
// over), there is no signed power to bound a share against: the step seats
// the targets in full, cut to the seat count by priority, as a stock chain
// would, and reports it (S11 W3b-F3). Before, the exemption's "every held
// validator is watched" held vacuously, and the whole set became the one
// smallest validator.
func TestChangeCapSeatsTheTargetsInFullWhenNoSignedValidatorStays(t *testing.T) {
	// The reviewer's W3b probe: the one validator held leaves on a staking
	// fact while x/staking bonds three others that never sat (the stock
	// step's targets, smallest first).
	stock := map[string]int64{string(opAddr(2)): 10, string(opAddr(3)): 500, string(opAddr(4)): 900}
	given := func(ps []types.Profile) ([]types.SeatPower, error) {
		out := make([]types.SeatPower, len(ps))
		for i, p := range ps {
			out[i] = types.SeatPower{Power: stock[string(p.Operator)]}
		}
		return out, nil
	}
	run := func(seats uint32) types.CapResult {
		res, err := types.ApplyChangeCap(types.CapInput{
			Current: []types.Held{{Operator: opAddr(1), Power: 1_000, Watched: true}},
			Targets: equalTargets(types.SeatKind_SEAT_KIND_STOCK, 2, 3, 4),
			Cap:     dec("0.25"), Seats: seats, Powers: given,
		})
		require.NoError(t, err)
		return res
	}
	res := run(3)
	require.True(t, res.Replaced)
	require.Equal(t, []sdk.ValAddress{opAddr(2), opAddr(3), opAddr(4)}, seatOps(res))
	require.Equal(t, []int64{10, 500, 900}, []int64{res.Powers[0].Power, res.Powers[1].Power, res.Powers[2].Power})
	require.Nil(t, res.Exempt)
	require.Empty(t, res.Deferred)
	require.False(t, res.Met)
	require.Equal(t, "1.000000000000000000", res.InShare.String(), "none of the new set has signed")
	require.Equal(t, "1.000000000000000000", res.OutShare.String())

	// Cut to the seat count, lowest priority first.
	res = run(2)
	require.True(t, res.Replaced)
	require.Equal(t, []sdk.ValAddress{opAddr(2), opAddr(3)}, seatOps(res))
	require.Equal(t, []sdk.ValAddress{opAddr(4)}, res.Cut)

	// Nothing held at all: the same.
	res = capRun(t, nil, equalTargets(types.SeatKind_SEAT_KIND_STOCK, 1, 2, 3), nil, "0.25", 75)
	require.True(t, res.Replaced)
	require.Nil(t, res.Exempt)
	require.Equal(t, []sdk.ValAddress{opAddr(1), opAddr(2), opAddr(3)}, seatOps(res))

	// A validator that has signed and is held over stays: the cap applies as
	// always, and the set is not replaced.
	res = capRun(t, held(1), equalTargets(types.SeatKind_SEAT_KIND_RANKING, 2, 3), leaversOf(1), "0.25", 75)
	require.False(t, res.Replaced)
	require.Equal(t, []sdk.ValAddress{opAddr(1)}, res.HeldOver)
	require.Equal(t, opAddr(2), res.Exempt)

	// So does one that is a target.
	res = capRun(t, held(1), equalTargets(types.SeatKind_SEAT_KIND_RANKING, 1, 2, 3), nil, "0.25", 75)
	require.False(t, res.Replaced)
	require.Equal(t, opAddr(2), res.Exempt)

	// The reviewer's W3c2 probe: A, which has signed, leaves; C is held but
	// has never signed, and D (three quarters of the stock set) waits behind
	// it. C does not count as staying: C and D are seated in full, as a
	// stock chain seats them, not C alone.
	w3c2 := map[string]int64{string(opAddr(3)): 300, string(opAddr(4)): 900}
	res, err := types.ApplyChangeCap(types.CapInput{
		Current: []types.Held{{Operator: opAddr(1), Power: 1_000, Watched: true}, {Operator: opAddr(3), Power: 300}},
		Targets: equalTargets(types.SeatKind_SEAT_KIND_STOCK, 3, 4),
		Cap:     dec("0.25"), Seats: 2,
		Powers: func(ps []types.Profile) ([]types.SeatPower, error) {
			out := make([]types.SeatPower, len(ps))
			for i, p := range ps {
				out[i] = types.SeatPower{Power: w3c2[string(p.Operator)]}
			}
			return out, nil
		},
	})
	require.NoError(t, err)
	require.True(t, res.Replaced)
	require.Equal(t, []sdk.ValAddress{opAddr(3), opAddr(4)}, seatOps(res))
	require.Empty(t, res.Deferred)
	require.Nil(t, res.Exempt)

	// A validator that has signed and can keep signing, whose share is within
	// the cap so that no phase holds it over, is held over into the free seat
	// before the set would be replaced (S11 W3d-F2): the cap applies as usual.
	small := map[string]int64{string(opAddr(1)): 10, string(opAddr(2)): 1_000, string(opAddr(3)): 1_000}
	res, err = types.ApplyChangeCap(types.CapInput{
		Current: []types.Held{{Operator: opAddr(1), Power: 10, Watched: true}, {Operator: opAddr(2), Power: 1_000}},
		Targets: equalTargets(types.SeatKind_SEAT_KIND_RANKING, 2, 3),
		Leavers: leaversOf(1),
		Cap:     dec("0.25"), Seats: 3,
		Powers: func(ps []types.Profile) ([]types.SeatPower, error) {
			out := make([]types.SeatPower, len(ps))
			for i, p := range ps {
				out[i] = types.SeatPower{Power: small[string(p.Operator)]}
			}
			return out, nil
		},
	})
	require.NoError(t, err)
	require.False(t, res.Replaced)
	require.Equal(t, []sdk.ValAddress{opAddr(1)}, res.HeldOver)
	require.Equal(t, []sdk.ValAddress{opAddr(2), opAddr(1)}, seatOps(res))
	require.Equal(t, []sdk.ValAddress{opAddr(3)}, res.Deferred)
	require.False(t, res.Met)

	// No validator held has signed yet (the steps right after a replacement):
	// the targets in full again.
	res = capRun(t, []types.Held{{Operator: opAddr(2), Power: 1}}, equalTargets(types.SeatKind_SEAT_KIND_STOCK, 2, 3), nil, "0.25", 75)
	require.True(t, res.Replaced)
	require.Equal(t, []sdk.ValAddress{opAddr(2), opAddr(3)}, seatOps(res))
}

// S11 W3d-F2, the reviewer's probe: a rotation with 2 seats. CometBFT holds
// A (signed, 900, not a target, able to keep signing) and E1, E2 (held, never
// signed, 50 each), the rotation's two targets. The seats are full and no
// entrant can give way, so no phase holds A over; A is then held over in
// place of E2, the lowest-priority seat, and the set is not replaced.
func TestChangeCapHoldsASignedLeaverOverWhenTheSeatsAreFullOfUnsigned(t *testing.T) {
	pw := map[string]int64{string(opAddr(1)): 900, string(opAddr(2)): 50, string(opAddr(3)): 50, string(opAddr(4)): 1_000}
	given := func(ps []types.Profile) ([]types.SeatPower, error) {
		out := make([]types.SeatPower, len(ps))
		for i, p := range ps {
			out[i] = types.SeatPower{Power: pw[string(p.Operator)]}
		}
		return out, nil
	}
	res, err := types.ApplyChangeCap(types.CapInput{
		Current: []types.Held{
			{Operator: opAddr(1), Power: 900, Watched: true},
			{Operator: opAddr(2), Power: 50},
			{Operator: opAddr(3), Power: 50},
		},
		Targets: equalTargets(types.SeatKind_SEAT_KIND_RANKING, 2, 3),
		Leavers: leaversOf(1),
		Cap:     dec("0.25"), Seats: 2, Powers: given,
	})
	require.NoError(t, err)
	require.False(t, res.Replaced)
	require.Equal(t, []sdk.ValAddress{opAddr(2), opAddr(1)}, seatOps(res))
	require.Equal(t, types.SeatKind_SEAT_KIND_HELD_OVER, res.Seats[1].Kind)
	require.Equal(t, []sdk.ValAddress{opAddr(1)}, res.HeldOver)
	require.Equal(t, []sdk.ValAddress{opAddr(3)}, res.Deferred, "E2 gives its seat and waits")
	require.Nil(t, res.Exempt)
	require.True(t, res.Met, "E1 holds 50 of 950, E2's 50 of 1,000 leaves")
	require.Equal(t, []int64{50, 900}, []int64{res.Powers[0].Power, res.Powers[1].Power})

	// The lowest-priority seat is a leaver held over that has not signed (U,
	// 1,000, held first as the largest): it gives its seat to A and leaves.
	res, err = types.ApplyChangeCap(types.CapInput{
		Current: []types.Held{
			{Operator: opAddr(1), Power: 900, Watched: true},
			{Operator: opAddr(4), Power: 1_000},
			{Operator: opAddr(2), Power: 50},
		},
		Targets: equalTargets(types.SeatKind_SEAT_KIND_RANKING, 2),
		Leavers: leaversOf(1, 4),
		Cap:     dec("0.25"), Seats: 2, Powers: given,
	})
	require.NoError(t, err)
	require.False(t, res.Replaced)
	require.Equal(t, []sdk.ValAddress{opAddr(2), opAddr(1)}, seatOps(res))
	require.Equal(t, []sdk.ValAddress{opAddr(1)}, res.HeldOver)
	require.Empty(t, res.Deferred)

	// A leaver that has signed but cannot keep signing is no leaver: with
	// none, the targets are seated in full, as before.
	res, err = types.ApplyChangeCap(types.CapInput{
		Current: []types.Held{
			{Operator: opAddr(1), Power: 900, Watched: true},
			{Operator: opAddr(2), Power: 50},
			{Operator: opAddr(3), Power: 50},
		},
		Targets: equalTargets(types.SeatKind_SEAT_KIND_RANKING, 2, 3),
		Cap:     dec("0.25"), Seats: 2, Powers: given,
	})
	require.NoError(t, err)
	require.True(t, res.Replaced)
	require.Equal(t, []sdk.ValAddress{opAddr(2), opAddr(3)}, seatOps(res))
}

// S11 W3e-F2: a leaver that has signed and would sit at power 0 in the new
// set (its entity's stake cap taken) cannot sign either: the next one by
// current power is held over. With none above 0, the targets are seated in
// full.
func TestChangeCapSkipsASignedLeaverAtPowerZeroInTheNewSet(t *testing.T) {
	pw := map[string]int64{string(opAddr(1)): 0, string(opAddr(2)): 50, string(opAddr(3)): 50, string(opAddr(4)): 40}
	given := func(ps []types.Profile) ([]types.SeatPower, error) {
		out := make([]types.SeatPower, len(ps))
		for i, p := range ps {
			out[i] = types.SeatPower{Power: pw[string(p.Operator)]}
		}
		return out, nil
	}
	current := []types.Held{
		{Operator: opAddr(1), Power: 900, Watched: true},
		{Operator: opAddr(2), Power: 50},
		{Operator: opAddr(3), Power: 50},
		{Operator: opAddr(4), Power: 40, Watched: true},
	}
	res, err := types.ApplyChangeCap(types.CapInput{
		Current: current,
		Targets: equalTargets(types.SeatKind_SEAT_KIND_RANKING, 2, 3),
		Leavers: leaversOf(1, 4),
		Cap:     dec("0.25"), Seats: 2, Powers: given,
	})
	require.NoError(t, err)
	require.False(t, res.Replaced)
	require.Equal(t, []sdk.ValAddress{opAddr(2), opAddr(4)}, seatOps(res), "B (40) is held over, not A (900, power 0)")
	require.Equal(t, types.SeatKind_SEAT_KIND_HELD_OVER, res.Seats[1].Kind)
	require.Equal(t, []sdk.ValAddress{opAddr(4)}, res.HeldOver)
	require.Equal(t, []sdk.ValAddress{opAddr(3)}, res.Deferred)
	require.Equal(t, []int64{50, 40}, []int64{res.Powers[0].Power, res.Powers[1].Power})

	// A alone: no leaver that has signed can stay above power 0.
	res, err = types.ApplyChangeCap(types.CapInput{
		Current: current[:3],
		Targets: equalTargets(types.SeatKind_SEAT_KIND_RANKING, 2, 3),
		Leavers: leaversOf(1),
		Cap:     dec("0.25"), Seats: 2, Powers: given,
	})
	require.NoError(t, err)
	require.True(t, res.Replaced)
	require.Equal(t, []sdk.ValAddress{opAddr(2), opAddr(3)}, seatOps(res))
	require.Empty(t, res.HeldOver)
}

// S11 W3f-1: a validator that has signed counts as staying only at a power
// above 0 in the new set. A (signed, 900) would sit at power 0 (its entity's
// stake cap taken); B (signed, 40) would not; E1 is held and has not signed.
func TestChangeCapCountsASignedValidatorOnlyAtAPowerAboveZero(t *testing.T) {
	pw := map[string]int64{string(opAddr(1)): 0, string(opAddr(2)): 40, string(opAddr(3)): 50}
	given := func(ps []types.Profile) ([]types.SeatPower, error) {
		out := make([]types.SeatPower, len(ps))
		for i, p := range ps {
			out[i] = types.SeatPower{Power: pw[string(p.Operator)]}
		}
		return out, nil
	}
	current := []types.Held{
		{Operator: opAddr(1), Power: 900, Watched: true},
		{Operator: opAddr(2), Power: 40, Watched: true},
		{Operator: opAddr(3), Power: 50},
	}

	// Phase 2 holds B over, not A: A at power 0 would keep the share of the
	// power that leaves within the cap and sign nothing.
	res, err := types.ApplyChangeCap(types.CapInput{
		Current: current,
		Targets: equalTargets(types.SeatKind_SEAT_KIND_RANKING, 3),
		Leavers: leaversOf(1, 2),
		Cap:     dec("0.25"), Seats: 3, Powers: given,
	})
	require.NoError(t, err)
	require.False(t, res.Replaced)
	require.Equal(t, []sdk.ValAddress{opAddr(3), opAddr(2)}, seatOps(res))
	require.Equal(t, []sdk.ValAddress{opAddr(2)}, res.HeldOver)
	require.Equal(t, []int64{50, 40}, []int64{res.Powers[0].Power, res.Powers[1].Power})
	require.False(t, res.Met, "A's 900 of 990 leaves")

	// A alone: no validator that has signed can stay above power 0, and the
	// targets are seated in full.
	res, err = types.ApplyChangeCap(types.CapInput{
		Current: []types.Held{current[0], current[2]},
		Targets: equalTargets(types.SeatKind_SEAT_KIND_RANKING, 3),
		Leavers: leaversOf(1),
		Cap:     dec("0.25"), Seats: 3, Powers: given,
	})
	require.NoError(t, err)
	require.True(t, res.Replaced)
	require.Equal(t, []sdk.ValAddress{opAddr(3)}, seatOps(res))
	require.Empty(t, res.HeldOver)

	// T (signed, a target) sits at power 0 next to L, a leaver of its entity
	// that has not signed, and above 0 without it. L is not held over, since
	// T would sit at 0 (S11 W3g-1): T stays, and E is the exempt entrant.
	shared := func(ps []types.Profile) ([]types.SeatPower, error) {
		withL := false
		for _, p := range ps {
			withL = withL || p.Operator.Equals(opAddr(2))
		}
		out := make([]types.SeatPower, len(ps))
		for i, p := range ps {
			switch {
			case p.Operator.Equals(opAddr(1)) && withL:
				out[i] = types.SeatPower{Power: 0}
			case p.Operator.Equals(opAddr(2)):
				out[i] = types.SeatPower{Power: 100}
			default:
				out[i] = types.SeatPower{Power: 50}
			}
		}
		return out, nil
	}
	res, err = types.ApplyChangeCap(types.CapInput{
		Current: []types.Held{{Operator: opAddr(1), Power: 10, Watched: true}, {Operator: opAddr(2), Power: 900}},
		Targets: equalTargets(types.SeatKind_SEAT_KIND_RANKING, 1, 3),
		Leavers: leaversOf(2),
		Cap:     dec("0.25"), Seats: 3, Powers: shared,
	})
	require.NoError(t, err)
	require.False(t, res.Replaced, "T has signed and holds power")
	require.Equal(t, []sdk.ValAddress{opAddr(1), opAddr(3)}, seatOps(res))
	require.Equal(t, []int64{50, 50}, []int64{res.Powers[0].Power, res.Powers[1].Power})
	require.Empty(t, res.HeldOver)
	require.Empty(t, res.Deferred)
	require.Equal(t, opAddr(3), res.Exempt)
	require.False(t, res.Met)

	// A (signed, a target) would sit at 0: it waits with the deferred, and
	// out counts it as leaving (S11 W3g-1). B (signed, 17) is held over into
	// a free seat; every seat is then watched, so E is the exempt entrant.
	ex := map[string]int64{string(opAddr(1)): 0, string(opAddr(2)): 27, string(opAddr(3)): 17}
	res, err = types.ApplyChangeCap(types.CapInput{
		Current: []types.Held{{Operator: opAddr(1), Power: 61, Watched: true}, {Operator: opAddr(3), Power: 11, Watched: true}},
		Targets: equalTargets(types.SeatKind_SEAT_KIND_RANKING, 1, 2),
		Leavers: leaversOf(3),
		Cap:     dec("0.25"), Seats: 2,
		Powers: func(ps []types.Profile) ([]types.SeatPower, error) {
			out := make([]types.SeatPower, len(ps))
			for i, p := range ps {
				out[i] = types.SeatPower{Power: ex[string(p.Operator)]}
			}
			return out, nil
		},
	})
	require.NoError(t, err)
	require.Equal(t, opAddr(2), res.Exempt)
	require.False(t, res.Replaced)
	require.Equal(t, []sdk.ValAddress{opAddr(2), opAddr(3)}, seatOps(res))
	require.Equal(t, []int64{27, 17}, []int64{res.Powers[0].Power, res.Powers[1].Power})
	require.Equal(t, []sdk.ValAddress{opAddr(3)}, res.HeldOver)
	require.Equal(t, []sdk.ValAddress{opAddr(1)}, res.Deferred)
	require.True(t, res.OutShare.Equal(math.LegacyNewDec(61).QuoInt64(72)), "A's 61 of 72 leaves: %s", res.OutShare)
	require.False(t, res.Met)
}

// S11 W3g-1: a hold-over that would leave a seat at power 0 is not made. A
// (signed, 900) holds power only without B (signed, 500), a leaver of its
// entity: with A held over, holding B as well would leave A at 0 while out
// counted A as staying. B leaves, and out stays above the cap.
func TestChangeCapNoHoldLeavesASeatAtPowerZero(t *testing.T) {
	a, b, c := opAddr(1), opAddr(2), opAddr(3)
	res, err := types.ApplyChangeCap(types.CapInput{
		Current: []types.Held{{Operator: a, Power: 900, Watched: true}, {Operator: b, Power: 500, Watched: true}, {Operator: c, Power: 100, Watched: true}},
		Targets: equalTargets(types.SeatKind_SEAT_KIND_RANKING, 3),
		Leavers: leaversOf(1, 2),
		Cap:     dec("0.25"), Seats: 3,
		Powers: func(ps []types.Profile) ([]types.SeatPower, error) {
			withB := false
			for _, p := range ps {
				withB = withB || p.Operator.Equals(b)
			}
			out := make([]types.SeatPower, len(ps))
			for i, p := range ps {
				switch {
				case p.Operator.Equals(a) && withB:
					out[i] = types.SeatPower{Power: 0}
				case p.Operator.Equals(a):
					out[i] = types.SeatPower{Power: 900}
				default:
					out[i] = types.SeatPower{Power: 100}
				}
			}
			return out, nil
		},
	})
	require.NoError(t, err)
	require.False(t, res.Replaced)
	require.Equal(t, []sdk.ValAddress{c, a}, seatOps(res))
	require.Equal(t, []sdk.ValAddress{a}, res.HeldOver)
	require.Equal(t, []int64{100, 900}, []int64{res.Powers[0].Power, res.Powers[1].Power})
	require.True(t, res.OutShare.Equal(math.LegacyNewDec(500).QuoInt64(1_500)), "B's 500 of 1,500 leaves: %s", res.OutShare)
	require.False(t, res.Met)
}

// S11 W3g-F3: a leaver is held over only if out falls. L has signed and holds
// power in the set, but CometBFT holds it at power 0: holding it over lowers
// no share of the power that leaves, so it is not held.
func TestChangeCapHoldsALeaverOverOnlyIfOutFalls(t *testing.T) {
	current := []types.Held{
		{Operator: opAddr(1), Power: 100, Watched: true},
		{Operator: opAddr(2), Power: 0, Watched: true},
		{Operator: opAddr(3), Power: 100, Watched: true},
	}
	res := capRun(t, current, equalTargets(types.SeatKind_SEAT_KIND_RANKING, 3), leaversOf(2), "0.25", 3)
	require.Equal(t, []sdk.ValAddress{opAddr(3)}, seatOps(res))
	require.Empty(t, res.HeldOver)
	require.True(t, res.OutShare.Equal(dec("0.5")), "1's 100 of 200 leaves: %s", res.OutShare)
	require.False(t, res.Met)
	require.False(t, res.Replaced)
}

// member is a compliant validator of group g with the given WARP and stake.
func member(i int, g string, warp, stake int64) types.Profile {
	return types.Profile{
		Operator: opAddr(i), Group: g, Warp: math.LegacyNewDec(warp),
		Bonded: math.NewInt(stake), Capped: math.NewInt(stake), Compliant: true,
	}
}

// S11 W3g-1: a re-admission or an exempt entrant that would leave a seat at
// power 0 is not made. Under an entity cap of 100, D (entering, WARP 50,
// stake 200) comes before L1 (signed, WARP 50, stake 100) in entity e and
// takes its whole share: L1, held over, holds 50 without D and 0 with it.
func TestChangeCapNoAdmissionLeavesASeatAtPowerZero(t *testing.T) {
	w, d, l1 := member(1, "w", 100, 100), member(2, "e", 50, 200), member(3, "e", 50, 100)
	current := []types.Held{
		{Operator: w.Operator, Power: 100, Watched: true},
		{Operator: l1.Operator, Power: 400, Watched: true},
		{Operator: opAddr(4), Power: 300, Watched: true},
	}
	// L2's WARP: at 100, D's share of the new power (50 of 250) is within
	// the cap, so phase 3 would admit it; at 20 (50 of 170) only phase 4
	// would, as the exempt entrant.
	for _, warp := range []int64{100, 20} {
		l2 := member(4, "x", warp, 100)
		res, err := types.ApplyChangeCap(types.CapInput{
			Current: current,
			Targets: []types.Target{{Profile: w, Kind: types.SeatKind_SEAT_KIND_RANKING}, {Profile: d, Kind: types.SeatKind_SEAT_KIND_RANKING}},
			Leavers: map[string]types.Profile{string(l1.Operator): l1, string(l2.Operator): l2},
			Cap:     dec("0.25"), Seats: 4, EntityCap: math.NewInt(100), PowerReduction: math.NewInt(1),
		})
		require.NoError(t, err)
		require.Equal(t, []sdk.ValAddress{w.Operator, l1.Operator, l2.Operator}, seatOps(res), "L2 WARP %d", warp)
		require.Equal(t, []sdk.ValAddress{l1.Operator, l2.Operator}, res.HeldOver)
		require.Equal(t, []sdk.ValAddress{d.Operator}, res.Deferred)
		require.Nil(t, res.Exempt)
		require.Equal(t, []int64{100, 50, warp}, []int64{res.Powers[0].Power, res.Powers[1].Power, res.Powers[2].Power})
		require.True(t, res.Met)
	}
}

// S11 W3g-1: when no validator that has signed stays, the one kept is the
// first that holds power alone, and a seat that would leave a seat at power
// 0 next to it waits. Under an entity cap of 100, U1 and U2 are targets that
// CometBFT holds and that have not signed; L is a leaver that has signed.
func TestChangeCapKeepsASignedValidatorThatHoldsPowerAlone(t *testing.T) {
	current := []types.Held{{Operator: opAddr(1), Power: 50}, {Operator: opAddr(2), Power: 50}, {Operator: opAddr(3), Power: 100, Watched: true}}
	u2 := member(2, "u", 100, 100)
	for _, c := range []struct {
		name  string
		u1, l types.Profile
	}{
		{"U1 comes first in e: L sits at 0 next to it, at 80 alone", member(1, "e", 100, 100), member(3, "e", 80, 100)},
		{"L comes first in e: U1 sits at 0 next to it", member(1, "e", 80, 100), member(3, "e", 100, 100)},
	} {
		res, err := types.ApplyChangeCap(types.CapInput{
			Current: current,
			Targets: []types.Target{{Profile: c.u1, Kind: types.SeatKind_SEAT_KIND_RANKING}, {Profile: u2, Kind: types.SeatKind_SEAT_KIND_RANKING}},
			Leavers: map[string]types.Profile{string(c.l.Operator): c.l},
			Cap:     dec("0.25"), Seats: 2, EntityCap: math.NewInt(100), PowerReduction: math.NewInt(1),
		})
		require.NoError(t, err, c.name)
		require.False(t, res.Replaced, c.name)
		require.Equal(t, []sdk.ValAddress{opAddr(2), opAddr(3)}, seatOps(res), c.name)
		require.Equal(t, []sdk.ValAddress{opAddr(3)}, res.HeldOver, c.name)
		require.Equal(t, []sdk.ValAddress{opAddr(1)}, res.Deferred, c.name)
		require.Equal(t, int64(100), res.Powers[0].Power, c.name)
		require.Equal(t, c.l.Warp.TruncateInt64(), res.Powers[1].Power, c.name)
		require.False(t, res.Met, c.name)
	}

	// T, a target that has signed, sits at 0 next to U, a target of its
	// entity that comes first and has not signed: T is kept, at 80, and U
	// waits.
	res, err := types.ApplyChangeCap(types.CapInput{
		Current: []types.Held{{Operator: opAddr(1), Power: 100, Watched: true}, {Operator: opAddr(2), Power: 50}},
		Targets: []types.Target{{Profile: member(2, "e", 100, 100), Kind: types.SeatKind_SEAT_KIND_RANKING}, {Profile: member(1, "e", 80, 100), Kind: types.SeatKind_SEAT_KIND_RANKING}},
		Cap:     dec("0.25"), Seats: 2, EntityCap: math.NewInt(100), PowerReduction: math.NewInt(1),
	})
	require.NoError(t, err)
	require.False(t, res.Replaced)
	require.Equal(t, []sdk.ValAddress{opAddr(1)}, seatOps(res))
	require.Equal(t, []int64{80}, []int64{res.Powers[0].Power})
	require.Equal(t, []sdk.ValAddress{opAddr(2)}, res.Deferred)
	require.Empty(t, res.HeldOver)
}

// S11 W3g-F1: when no validator that has signed stays, the others that have
// signed are kept with the first while out is above the cap, before the
// seats that have not. Under an entity cap of 100, L1 and L2 (signed, 30
// each) leave; each sits at 0 next to a target of its entity that comes
// first and has not signed (U1 for L1, U2 for L2, 10 each). L1 and L2
// together hold 80 each, and out is 20 of 80, within the cap.
func TestChangeCapKeepsEverySignedValidatorThatFitsWhileOutIsAboveTheCap(t *testing.T) {
	l1, l2 := member(1, "e", 80, 100), member(2, "f", 80, 100)
	u1, u2 := member(3, "e", 100, 100), member(4, "f", 100, 100)
	res, err := types.ApplyChangeCap(types.CapInput{
		Current: []types.Held{
			{Operator: l1.Operator, Power: 30, Watched: true}, {Operator: l2.Operator, Power: 30, Watched: true},
			{Operator: u1.Operator, Power: 10}, {Operator: u2.Operator, Power: 10},
		},
		Targets: []types.Target{{Profile: u1, Kind: types.SeatKind_SEAT_KIND_RANKING}, {Profile: u2, Kind: types.SeatKind_SEAT_KIND_RANKING}},
		Leavers: map[string]types.Profile{string(l1.Operator): l1, string(l2.Operator): l2},
		Cap:     dec("0.25"), Seats: 4, EntityCap: math.NewInt(100), PowerReduction: math.NewInt(1),
	})
	require.NoError(t, err)
	require.False(t, res.Replaced)
	require.Equal(t, []sdk.ValAddress{l1.Operator, l2.Operator}, seatOps(res))
	require.Equal(t, []sdk.ValAddress{l1.Operator, l2.Operator}, res.HeldOver)
	require.Equal(t, []int64{80, 80}, []int64{res.Powers[0].Power, res.Powers[1].Power})
	require.Equal(t, []sdk.ValAddress{u1.Operator, u2.Operator}, res.Deferred)
	require.True(t, res.InShare.IsZero())
	require.True(t, res.OutShare.Equal(dec("0.25")), "U1 and U2's 20 of 80 leave: %s", res.OutShare)
	require.True(t, res.Met)
}

// S11 W3h-1: a later validator that has signed is kept only where out of the
// rebuilt set falls. A (7) and B (3) have signed and leave; U (52) is a held
// target that has not. With A kept, U is put back and 3 of 62 leaves; B would
// take U's seat, and U's 52 would leave, so B is not kept.
func TestChangeCapKeepsALaterSignedValidatorOnlyIfOutFalls(t *testing.T) {
	a, b, u := opAddr(1), opAddr(2), opAddr(3)
	pw := map[string]int64{string(a): 45, string(b): 5, string(u): 8}
	res, err := types.ApplyChangeCap(types.CapInput{
		Current: []types.Held{{Operator: a, Power: 7, Watched: true}, {Operator: b, Power: 3, Watched: true}, {Operator: u, Power: 52}},
		Targets: []types.Target{{Profile: types.Profile{Operator: u}, Kind: types.SeatKind_SEAT_KIND_RANKING}},
		Leavers: map[string]types.Profile{string(a): {Operator: a}, string(b): {Operator: b}},
		Cap:     dec("0.25"), Seats: 2,
		Powers: func(ps []types.Profile) ([]types.SeatPower, error) {
			out := make([]types.SeatPower, len(ps))
			for i, p := range ps {
				out[i] = types.SeatPower{Power: pw[string(p.Operator)]}
			}
			return out, nil
		},
	})
	require.NoError(t, err)
	require.False(t, res.Replaced)
	require.Equal(t, []sdk.ValAddress{u, a}, seatOps(res))
	require.Equal(t, []int64{8, 45}, []int64{res.Powers[0].Power, res.Powers[1].Power})
	require.Equal(t, []sdk.ValAddress{a}, res.HeldOver)
	require.Empty(t, res.Deferred)
	require.True(t, res.OutShare.Equal(math.LegacyNewDec(3).QuoInt64(62)), "B's 3 of 62 leaves: %s", res.OutShare)
	require.True(t, res.InShare.Equal(math.LegacyNewDec(8).QuoInt64(53)), "U's 8 of 53: %s", res.InShare)
	require.True(t, res.Met)
}

// S11 W3g-F2: only an entering validator can be the exempt entrant. A is held
// and has not signed; M enters, comes before A in entity e and takes its
// whole share, so A waits at 0 and M is deferred under the cap. M, not A, is
// then the exempt entrant.
func TestChangeCapExemptsOnlyAnEnteringValidator(t *testing.T) {
	w, a, m := member(1, "w", 100, 100), member(2, "e", 80, 100), member(3, "e", 100, 100)
	res, err := types.ApplyChangeCap(types.CapInput{
		Current: []types.Held{{Operator: w.Operator, Power: 100, Watched: true}, {Operator: a.Operator, Power: 80}},
		Targets: []types.Target{
			{Profile: w, Kind: types.SeatKind_SEAT_KIND_RANKING},
			{Profile: a, Kind: types.SeatKind_SEAT_KIND_RANKING},
			{Profile: m, Kind: types.SeatKind_SEAT_KIND_RANKING},
		},
		Cap: dec("0.25"), Seats: 3, EntityCap: math.NewInt(100), PowerReduction: math.NewInt(1),
	})
	require.NoError(t, err)
	require.Equal(t, m.Operator, res.Exempt)
	require.Equal(t, []sdk.ValAddress{w.Operator, m.Operator}, seatOps(res))
	require.Equal(t, []int64{100, 100}, []int64{res.Powers[0].Power, res.Powers[1].Power})
	require.Equal(t, []sdk.ValAddress{a.Operator}, res.Deferred)
	require.False(t, res.Met)
}

// Powers can come from the caller (the stock step): they are not VP.
func TestChangeCapWithGivenPowers(t *testing.T) {
	stock := map[string]int64{string(opAddr(1)): 300, string(opAddr(2)): 300, string(opAddr(3)): 100, string(opAddr(4)): 500}
	res, err := types.ApplyChangeCap(types.CapInput{
		Current: []types.Held{{Operator: opAddr(1), Power: 70, Watched: true}, {Operator: opAddr(2), Power: 70, Watched: true}},
		Targets: equalTargets(types.SeatKind_SEAT_KIND_STOCK, 3, 1, 2, 4),
		Cap:     dec("0.25"), Seats: 4,
		Powers: func(ps []types.Profile) ([]types.SeatPower, error) {
			out := make([]types.SeatPower, len(ps))
			for i, p := range ps {
				out[i] = types.SeatPower{Power: stock[string(p.Operator)]}
			}
			return out, nil
		},
	})
	require.NoError(t, err)
	// 3 fits (100 of 700 = 0.14); 4 would make (100+500)/1200 = 0.5.
	require.Equal(t, []sdk.ValAddress{opAddr(3), opAddr(1), opAddr(2)}, seatOps(res))
	require.Equal(t, []int64{100, 300, 300}, []int64{res.Powers[0].Power, res.Powers[1].Power, res.Powers[2].Power})
	require.Equal(t, []sdk.ValAddress{opAddr(4)}, res.Deferred)
	require.True(t, res.Met)
}

// Targets beyond the seat count are cut before the cap, lowest priority
// first (S11 F7): a snapshot taken under more seats than governance now
// allows seats no more than the seat count.
func TestChangeCapCutsTargetsToTheSeatCount(t *testing.T) {
	res := capRun(t, held(1, 2, 3, 4, 5, 6), equalTargets(types.SeatKind_SEAT_KIND_RANKING, 1, 2, 3, 4, 5, 6), leaversOf(), "0.33", 4)
	require.Len(t, res.Seats, 4)
	require.Equal(t, []sdk.ValAddress{opAddr(5), opAddr(6)}, res.Cut)
	require.Equal(t, []sdk.ValAddress{opAddr(1), opAddr(2), opAddr(3), opAddr(4)}, seatOps(res))
	require.Equal(t, "0.333333333333333333", res.OutShare.String())
	require.False(t, res.Met, "two of six leave and no seat is free to hold one")
}

// With max_validators = 75 the pool is at most 75, so the rest after 53
// ranking seats is at most 22 = lottery_seats: every ticket is drawn,
// whatever the seed (S11 F3). The seed orders the draw only. This test pins
// it: once x/staking bonds more than 75, the lottery decides seats and this
// test is to be changed with that decision.
func TestLotteryDrawsEveryTicketWhenThePoolIsSeventyFive(t *testing.T) {
	var entries []types.Entry
	for i := 0; i < 75; i++ {
		entries = append(entries, types.Entry{Profile: profile(i, fmt.Sprintf("%d", 66+i%30))})
	}
	pool := types.Pool(types.BuildPool(entries, 2, bigCap))
	require.Len(t, pool, 75)
	_, tickets := types.BuildTickets(pool, types.DefaultRankingSeats)
	require.Len(t, tickets, int(types.DefaultLotterySeats))
	orders := map[string]bool{}
	for s := 0; s < 200; s++ {
		won := types.Draw(seedOf(fmt.Sprintf("seed-%d", s)), tickets, types.DefaultLotterySeats)
		require.Len(t, won, len(tickets), "seed %d: every ticket wins", s)
		order := ""
		for _, w := range won {
			order += w.Holder + ","
		}
		orders[order] = true
	}
	require.Greater(t, len(orders), 1, "the seed changes the order of the draw")
	require.Equal(t, types.MaxSeats, types.DefaultRankingSeats+types.DefaultLotterySeats)
}

func TestParamsValidate(t *testing.T) {
	require.NoError(t, types.DefaultParams().Validate())
	bad := []func(*types.Params){
		func(p *types.Params) { p.RankingSeats = 0 },
		func(p *types.Params) { p.RankingSeats = 76 },
		func(p *types.Params) { p.LotterySeats = 75 },
		func(p *types.Params) { p.RankingSeats, p.LotterySeats = 60, 16 },
		func(p *types.Params) { p.MinSeats = 0 },
		func(p *types.Params) { p.MinSeats = 76 },
		func(p *types.Params) { p.MaxPowerChange = dec("0.04") },
		func(p *types.Params) { p.MaxPowerChange = dec("0.34") },
		func(p *types.Params) { p.MaxPowerChange = math.LegacyDec{} },
	}
	for i, f := range bad {
		p := types.DefaultParams()
		f(&p)
		require.Error(t, p.Validate(), "case %d", i)
	}
	p := types.DefaultParams()
	p.LotterySeats, p.MinSeats = 0, 1
	require.NoError(t, p.Validate(), "lottery_seats 0 is deterministic Top-K")
}
