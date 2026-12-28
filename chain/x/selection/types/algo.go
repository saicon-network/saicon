package types

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"math/big"
	"sort"

	"cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"
)

// This file is the selection itself, as pure functions: the keeper gathers the
// state, these decide. Every function is deterministic and integer-exact.

var (
	// warpDivisor turns stake·warp into stake·warp/100: a LegacyDec's BigInt
	// carries 18 decimals, and the scale is 100.
	warpDivisor = new(big.Int).Mul(big.NewInt(100), new(big.Int).Exp(big.NewInt(10), big.NewInt(math.LegacyPrecision), nil))
	// qDivisor turns a LegacyDec's BigInt into floor(WARP·10^6).
	qDivisor = new(big.Int).Exp(big.NewInt(10), big.NewInt(math.LegacyPrecision-6), nil)
	// maxQuality is q at WARP 100. WARP never exceeds 100 (V-16); the bound
	// keeps q² inside a uint64 whatever the store holds.
	maxQuality = uint64(100_000_000)
)

// VotingPower is floor(stake · warp / 100) (ADR-0008 §1 for a compliant
// validator), computed on integers so the floor is exact. A nil or
// non-positive input gives 0.
func VotingPower(stake math.Int, warp math.LegacyDec) math.Int {
	if stake.IsNil() || warp.IsNil() || !stake.IsPositive() || !warp.IsPositive() {
		return math.ZeroInt()
	}
	n := new(big.Int).Mul(stake.BigInt(), warp.BigInt())
	return math.NewIntFromBigInt(n.Quo(n, warpDivisor))
}

// Quality is q = floor(WARP · 10^6), at most 10^8 (S11 design R2).
func Quality(warp math.LegacyDec) uint64 {
	if warp.IsNil() || !warp.IsPositive() {
		return 0
	}
	q := new(big.Int).Quo(warp.BigInt(), qDivisor)
	if !q.IsUint64() || q.Uint64() > maxQuality {
		return maxQuality
	}
	return q.Uint64()
}

// TicketWeight is q², the ticket weight of a holder with this WARP.
func TicketWeight(warp math.LegacyDec) uint64 {
	q := Quality(warp)
	return q * q
}

// ConsensusPower is floor(vp / powerReduction), at least 1 when vp > 0
// (S11 design R4).
func ConsensusPower(vp, powerReduction math.Int) (int64, error) {
	if vp.IsNil() || !vp.IsPositive() {
		return 0, nil
	}
	if powerReduction.IsNil() || !powerReduction.IsPositive() {
		return 0, fmt.Errorf("power reduction must be positive")
	}
	p := vp.Quo(powerReduction)
	if !p.IsInt64() {
		return 0, fmt.Errorf("power of vp %s does not fit an int64", vp)
	}
	if p.Int64() == 0 {
		return 1, nil
	}
	return p.Int64(), nil
}

// Profile is what the selection reads of one validator.
type Profile struct {
	Operator sdk.ValAddress
	// Group is the attested entity id, the former entity id of a frozen seat,
	// or the operator address when the validator has neither (R1).
	Group string
	// Verified is true for a member of an attested entity: only such a
	// validator can hold its entity's ticket (R2).
	Verified bool
	// Warp is the stored WARP, or warp_initial for a validator never scored.
	Warp   math.LegacyDec
	Bonded math.Int
	// Capped is min(bonded, validator_cap).
	Capped    math.Int
	Compliant bool
}

// PreCapVP is floor(capped · warp / 100): the VP before the entity stake cap,
// the comparator's second key.
func (p Profile) PreCapVP() math.Int { return VotingPower(p.Capped, p.Warp) }

// ranked carries a profile with its comparator keys computed once.
type ranked struct {
	idx    int
	warp   *big.Int
	preCap *big.Int
	op     []byte
}

func rankOf(i int, p Profile) ranked {
	w := big.NewInt(0)
	if !p.Warp.IsNil() {
		w = p.Warp.BigInt()
	}
	return ranked{idx: i, warp: w, preCap: p.PreCapVP().BigInt(), op: p.Operator}
}

// before is the comparator of R1: WARP descending, then the pre-cap VP
// descending, then the operator address bytes ascending.
func (a ranked) before(b ranked) bool {
	if c := a.warp.Cmp(b.warp); c != 0 {
		return c > 0
	}
	if c := a.preCap.Cmp(b.preCap); c != 0 {
		return c > 0
	}
	return bytes.Compare(a.op, b.op) < 0
}

// Order returns the indices of profiles in comparator order.
func Order(profiles []Profile) []int {
	rs := make([]ranked, len(profiles))
	for i, p := range profiles {
		rs[i] = rankOf(i, p)
	}
	sort.SliceStable(rs, func(i, j int) bool { return rs[i].before(rs[j]) })
	out := make([]int, len(rs))
	for i, r := range rs {
		out[i] = r.idx
	}
	return out
}

// Before reports whether a goes before b in the comparator.
func Before(a, b Profile) bool { return rankOf(0, a).before(rankOf(1, b)) }

// Entry is one bonded validator as a snapshot sees it. Excluded is the first
// pool condition it fails before the entity caps; empty when it passes them.
type Entry struct {
	Profile
	Excluded string
}

// BuildPool applies the entity caps to the entries that pass the pool
// conditions and ranks the pool (R1). It returns every entry as a Candidate:
// the pool first, in rank order (rank from 1), then the excluded, in
// comparator order.
//
//   - Seat cap: in each group, the first maxActiveSeats by the comparator stay;
//     the others leave with "entity seat cap".
//   - Stake cap: the kept members share entityCap in the same order, each
//     taking min(capped, remaining); one left with 0 leaves with "entity stake
//     cap". The VP is computed on the stake taken; a VP of 0 leaves with
//     "vp is zero".
func BuildPool(entries []Entry, maxActiveSeats uint32, entityCap math.Int) []Candidate {
	profiles := make([]Profile, len(entries))
	for i, e := range entries {
		profiles[i] = e.Profile
	}
	order := Order(profiles)

	excluded := make([]string, len(entries))
	for i, e := range entries {
		excluded[i] = e.Excluded
	}
	kept := map[string]uint32{}
	for _, i := range order {
		if excluded[i] != "" {
			continue
		}
		g := entries[i].Group
		if kept[g] >= maxActiveSeats {
			excluded[i] = ReasonEntitySeatCap
			continue
		}
		kept[g]++
	}

	remaining := map[string]math.Int{}
	effective := make([]math.Int, len(entries))
	vp := make([]math.Int, len(entries))
	for i := range entries {
		effective[i], vp[i] = math.ZeroInt(), math.ZeroInt()
	}
	for _, i := range order {
		if excluded[i] != "" {
			continue
		}
		g := entries[i].Group
		rem, ok := remaining[g]
		if !ok {
			rem = entityCap
			if rem.IsNil() || rem.IsNegative() {
				rem = math.ZeroInt()
			}
		}
		take := math.MinInt(capOrZero(entries[i].Capped), rem)
		remaining[g] = rem.Sub(take)
		if !take.IsPositive() {
			excluded[i] = ReasonEntityStakeCap
			continue
		}
		v := VotingPower(take, entries[i].Warp)
		if !v.IsPositive() {
			excluded[i] = ReasonZeroVP
			continue
		}
		effective[i], vp[i] = take, v
	}

	pool := make([]Candidate, 0, len(entries))
	var out []Candidate
	for _, i := range order {
		e := entries[i]
		c := Candidate{
			OperatorAddress: e.Operator.String(),
			Group:           e.Group,
			Verified:        e.Verified,
			Warp:            decOrZero(e.Warp),
			Bonded:          capOrZero(e.Bonded),
			Capped:          capOrZero(e.Capped),
			Effective:       effective[i],
			Vp:              vp[i],
			Excluded:        excluded[i],
		}
		if c.Excluded == "" {
			c.Rank = uint32(len(pool) + 1)
			pool = append(pool, c)
		} else {
			out = append(out, c)
		}
	}
	return append(pool, out...)
}

// Pool returns the candidates in the pool, in rank order.
func Pool(candidates []Candidate) []Candidate {
	var out []Candidate
	for _, c := range candidates {
		if c.Rank > 0 {
			out = append(out, c)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Rank < out[j].Rank })
	return out
}

// BuildTickets takes the ranking seats and the tickets from the pool (R2):
// the first rankingSeats of the pool are the ranking; in the rest, each
// attested entity with a member there has one ticket, held by its first member
// in rank order, weighing that member's q². The tickets are returned in entity
// id order. A frozen-seat or ungrouped validator holds no ticket.
func BuildTickets(pool []Candidate, rankingSeats uint32) (ranking []string, tickets []Ticket) {
	n := int(rankingSeats)
	if n > len(pool) {
		n = len(pool)
	}
	for _, c := range pool[:n] {
		ranking = append(ranking, c.OperatorAddress)
	}
	seen := map[string]bool{}
	for _, c := range pool[n:] {
		if !c.Verified || seen[c.Group] {
			continue
		}
		seen[c.Group] = true
		tickets = append(tickets, Ticket{EntityId: c.Group, Holder: c.OperatorAddress, Weight: TicketWeight(c.Warp)})
	}
	sort.SliceStable(tickets, func(i, j int) bool { return tickets[i].EntityId < tickets[j].EntityId })
	return ranking, tickets
}

// DrawValue is r_i before the modulo: SHA-256(LotteryDomain ‖ seed ‖
// u32be(i)) read as a big-endian 256-bit integer.
func DrawValue(seed []byte, i uint32) *big.Int {
	h := sha256.New()
	h.Write([]byte(LotteryDomain))
	h.Write(seed)
	var b [4]byte
	binary.BigEndian.PutUint32(b[:], i)
	h.Write(b[:])
	return new(big.Int).SetBytes(h.Sum(nil))
}

// Draw draws up to n tickets without replacement (R2). Draw i takes
// r_i = DrawValue(seed, i) mod the remaining total weight and walks the
// remaining tickets in their order: the first whose cumulative weight exceeds
// r_i wins and leaves the list. It stops early when the remaining weight is 0.
// The winners are returned in draw order.
func Draw(seed []byte, tickets []Ticket, n uint32) []Ticket {
	remaining := append([]Ticket(nil), tickets...)
	var won []Ticket
	for i := uint32(0); i < n && len(remaining) > 0; i++ {
		total := new(big.Int)
		for _, t := range remaining {
			total.Add(total, new(big.Int).SetUint64(t.Weight))
		}
		if total.Sign() == 0 {
			break
		}
		r := new(big.Int).Mod(DrawValue(seed, i), total)
		cum := new(big.Int)
		for j, t := range remaining {
			cum.Add(cum, new(big.Int).SetUint64(t.Weight))
			if cum.Cmp(r) > 0 {
				won = append(won, t)
				remaining = append(remaining[:j], remaining[j+1:]...)
				break
			}
		}
	}
	return won
}

// SeatPower is one seat's VP and CometBFT power.
type SeatPower struct {
	VP    math.Int
	Power int64
}

// SeatPowers computes the VP and the power of a set of seats (R4): the seats
// of one group share entityCap in comparator order, each taking
// min(capped, remaining); VP = floor(taken · WARP / 100) for a compliant
// validator and 0 otherwise; power = ConsensusPower(VP). The result is in the
// order of the input.
func SeatPowers(seats []Profile, entityCap, powerReduction math.Int) ([]SeatPower, error) {
	out := make([]SeatPower, len(seats))
	remaining := map[string]math.Int{}
	for _, i := range Order(seats) {
		p := seats[i]
		rem, ok := remaining[p.Group]
		if !ok {
			rem = entityCap
			if rem.IsNil() || rem.IsNegative() {
				rem = math.ZeroInt()
			}
		}
		take := math.MinInt(capOrZero(p.Capped), rem)
		remaining[p.Group] = rem.Sub(take)
		vp := math.ZeroInt()
		if p.Compliant {
			vp = VotingPower(take, p.Warp)
		}
		power, err := ConsensusPower(vp, powerReduction)
		if err != nil {
			return nil, err
		}
		out[i] = SeatPower{VP: vp, Power: power}
	}
	return out, nil
}

// Target is a seat a rotation fills.
type Target struct {
	Profile Profile
	Kind    SeatKind
}

// Held is a validator CometBFT holds, with its current power. Watched is true
// when the validator has signed a block since it last entered the set: x/slashing
// counts the blocks it misses and jails it when it stops, so it has shown it is
// live (S11 design R5). A validator CometBFT does not hold is never watched.
type Held struct {
	Operator sdk.ValAddress
	Power    int64
	Watched  bool
}

// CapInput is what the change cap reads.
type CapInput struct {
	// Current is what CometBFT holds.
	Current []Held
	// Targets are the step's seats in priority order: for a rotation the
	// ranking seats by rank, then the lottery seats by draw order; for a step
	// toward the stock set, the stock set. Each must be able to hold a seat:
	// a target with no power even alone (not compliant, or no VP) is outside
	// this function's contract, and the keeper drops such targets before the
	// cap (S11 W3g-F4).
	Targets []Target
	// Leavers are the validators of Current that are not targets and could
	// keep signing, by operator address bytes (as a string): only they can be
	// held over.
	Leavers map[string]Profile
	// Cap is max_power_change. Seats bounds the set: targets beyond it, in
	// priority order, are cut before the cap applies.
	Cap   math.LegacyDec
	Seats uint32
	// Powers gives the CometBFT powers of a candidate set, in its order. When
	// nil, the powers are the VP powers of SeatPowers with EntityCap and
	// PowerReduction.
	Powers         func([]Profile) ([]SeatPower, error)
	EntityCap      math.Int
	PowerReduction math.Int
}

// CapResult is the set a step writes.
type CapResult struct {
	// Seats are the targets kept, in priority order, then the held-over.
	Seats  []Target
	Powers []SeatPower
	// Deferred are targets kept out, in priority order: entering validators,
	// a target that would sit at power 0 (S11 W3g-1), and a held target left
	// out for a validator that has signed (S11 W3d-F2); HeldOver are leaving
	// validators kept in; Cut are targets beyond the seat count. No seat is
	// at power 0.
	Deferred []sdk.ValAddress
	HeldOver []sdk.ValAddress
	Cut      []sdk.ValAddress
	// Exempt is the entering validator admitted although none fitted under
	// the cap (nil when none was); never one CometBFT holds (S11 W3g-F2).
	Exempt sdk.ValAddress
	// InShare is the share of the new power held by validators that are not
	// watched; OutShare the share of the current power held by validators
	// that leave. Both are of the set returned.
	InShare  math.LegacyDec
	OutShare math.LegacyDec
	// Met is false when a share is above the cap.
	Met bool
	// Replaced is true when no validator that has signed can stay at a power
	// above 0 (none is a target or a leaver able to keep signing that holds
	// power even alone): the targets were seated in full, cut to the seat
	// count, but for those at power 0 there, which are deferred, and none of
	// them has signed yet.
	Replaced bool
}

// ApplyChangeCap bounds one step of the consensus set (S11 design R5). With
// in the share of the new power held by validators that are not watched
// (entering, or held but not yet signing) and out the share of the current
// power held by validators that leave, a validator in the set at power 0
// counting as leaving (it signs nothing):
//
//  0. it cuts the targets beyond the seat count, lowest priority first; a
//     cut validator CometBFT holds becomes a leaver; a target at power 0 in
//     the set waits with the deferred (S11 W3g-1);
//  1. it defers entering validators from the lowest priority up until
//     in <= cap;
//  2. while out > cap, it holds over the leaving validators with the largest
//     current power (ties by operator bytes), each into a free seat or, with
//     no seat free, in place of the lowest-priority entering validator, and
//     each only if out falls and every seat, the leaver's included, holds a
//     power above 0 (S11 W3f-1, W3g-1);
//  3. it re-admits deferred validators, highest priority first, into seats
//     still free, each only if in stays <= cap and every seat holds a power
//     above 0;
//  4. if no deferred validator could be re-admitted, a seat is free, and
//     every validator the set holds is watched (at least one), it admits
//     exactly one entering validator, the highest-priority deferred one that
//     leaves every seat above 0; a held target deferred at power 0 is not
//     one (S11 W3g-F2). (S11 F2: with n equal validators an entrant holds
//     1/(n+1), above every allowed cap for n = 1 or 2, and would otherwise
//     wait for ever.) The result then has Exempt set and Met false. The
//     shares are of full powers; LimitUnwatched bounds what CometBFT is
//     given.
//
// The set never holds a seat at power 0, and the shares and Met of the
// result are those of the set it returns (S11 W3g-1). A watched validator
// stays only at a power above 0 (S11 W3f-1). When the set these steps give
// holds none, one that can is kept: the first that holds a power above 0
// alone, a watched leaver by largest current power, then a watched target
// deferred at power 0 by priority. The seats of the set are then put back in
// priority order, each only if it fits the seat count and every seat keeps a
// power above 0, and a share can then rise (S11 W3d-F2, W3e-F2, W3g-1).
// While out of the set so rebuilt is above the cap, the watched validators
// after the first in that order are tried in turn: each is kept too, within
// the seat count and with every seat above 0, only if out of the set rebuilt
// with it falls (S11 W3g-F1, W3h-1). The phases do not run again: the
// deferred stay deferred, and a seat left free is filled at a later step.
// With powers that do not depend on the set and one validator kept, it takes
// a free seat or the lowest-priority seat's. When no watched validator can
// stay at all (every validator that has signed leaves and none can keep
// signing, none holds power even alone, or none is held), there is no signed
// power to bound a share against: the targets are seated in full instead,
// cut to the seat count, but for those at power 0 there, which are deferred,
// and the result has Replaced set (S11 W3b-F3, W3c2-F1). A held validator
// that has not signed stays then only as a target. When neither a deferral
// nor a hold-over can bring a share under the cap, the result is returned
// with Met false.
func ApplyChangeCap(in CapInput) (CapResult, error) {
	return applyChangeCap(in, true)
}

// applyChangeCap is ApplyChangeCap. With keepMore false, the watched
// validators after the first kept are not tried: the result without the S11
// W3h-1 continuation, which a test compares against.
func applyChangeCap(in CapInput, keepMore bool) (CapResult, error) {
	current := map[string]Held{}
	var currentTotal int64
	for _, h := range in.Current {
		current[string(h.Operator)] = h
		currentTotal += h.Power
	}
	powersOf := in.Powers
	if powersOf == nil {
		powersOf = func(ps []Profile) ([]SeatPower, error) { return SeatPowers(ps, in.EntityCap, in.PowerReduction) }
	}

	// Each seat carries its priority: the targets' order, then the
	// held-over in the order they are held.
	type seat struct {
		Target
		prio int
	}
	targets := in.Targets
	leaverProfiles := in.Leavers
	var cut []sdk.ValAddress
	if uint32(len(targets)) > in.Seats {
		leaverProfiles = make(map[string]Profile, len(in.Leavers))
		for k, v := range in.Leavers {
			leaverProfiles[k] = v
		}
		for _, t := range targets[in.Seats:] {
			cut = append(cut, t.Profile.Operator)
			if _, held := current[string(t.Profile.Operator)]; held {
				leaverProfiles[string(t.Profile.Operator)] = t.Profile
			}
		}
		targets = targets[:in.Seats]
	}
	set := make([]seat, len(targets))
	for i, t := range targets {
		set[i] = seat{t, i}
	}
	var deferred []seat
	var heldOver []sdk.ValAddress
	entering := func(s seat) bool {
		_, held := current[string(s.Profile.Operator)]
		return !held
	}
	watched := func(s seat) bool { return current[string(s.Profile.Operator)].Watched }

	shares := func(set []seat) ([]SeatPower, math.LegacyDec, math.LegacyDec, error) {
		profiles := make([]Profile, len(set))
		for i, s := range set {
			profiles[i] = s.Profile
		}
		powers, err := powersOf(profiles)
		if err != nil {
			return nil, math.LegacyDec{}, math.LegacyDec{}, err
		}
		if len(powers) != len(set) {
			return nil, math.LegacyDec{}, math.LegacyDec{}, fmt.Errorf("%d powers for %d seats", len(powers), len(set))
		}
		// A seat at power 0 signs nothing: it counts as leaving (S11 W3g-1).
		var newTotal, unwatched int64
		inSet := map[string]bool{}
		for i, s := range set {
			if powers[i].Power > 0 {
				inSet[string(s.Profile.Operator)] = true
			}
			newTotal += powers[i].Power
			if !watched(s) {
				unwatched += powers[i].Power
			}
		}
		var leave int64
		for _, h := range in.Current {
			if !inSet[string(h.Operator)] {
				leave += h.Power
			}
		}
		return powers, share(unwatched, newTotal), share(leave, currentTotal), nil
	}
	lastEntrant := func(set []seat) int {
		at := -1
		for i, s := range set {
			if entering(s) && (at < 0 || s.prio > set[at].prio) {
				at = i
			}
		}
		return at
	}
	deferAt := func(i int) {
		deferred = append(deferred, set[i])
		set = append(set[:i], set[i+1:]...)
	}
	// The set never holds a seat at power 0 (S11 W3g-1). settle takes such
	// seats out of a set, the first one at a time, until none is left, and
	// gives the set, the seats taken out, and the set's powers and shares.
	settle := func(set []seat) ([]seat, []seat, []SeatPower, math.LegacyDec, math.LegacyDec, error) {
		set = append([]seat(nil), set...)
		var gone []seat
		for {
			p, inS, outS, err := shares(set)
			if err != nil {
				return nil, nil, nil, math.LegacyDec{}, math.LegacyDec{}, err
			}
			zero := -1
			for i := range p {
				if p[i].Power <= 0 {
					zero = i
					break
				}
			}
			if zero < 0 {
				return set, gone, p, inS, outS, nil
			}
			gone = append(gone, set[zero])
			set = append(set[:zero:zero], set[zero+1:]...)
		}
	}
	positive := func(p []SeatPower) bool {
		for _, sp := range p {
			if sp.Power <= 0 {
				return false
			}
		}
		return true
	}

	// A target at power 0 waits with the deferred.
	set, gone, powers, inShare, outShare, err := settle(set)
	if err != nil {
		return CapResult{}, err
	}
	deferred = append(deferred, gone...)
	// 1. Entering validators, lowest priority first.
	for inShare.GT(in.Cap) {
		i := lastEntrant(set)
		if i < 0 {
			break
		}
		deferAt(i)
		if set, gone, powers, inShare, outShare, err = settle(set); err != nil {
			return CapResult{}, err
		}
		deferred = append(deferred, gone...)
	}

	// 2. Leaving validators, largest current power first.
	leavers := make([]Held, 0, len(in.Current))
	for _, h := range in.Current {
		if _, ok := leaverProfiles[string(h.Operator)]; ok {
			leavers = append(leavers, h)
		}
	}
	sort.SliceStable(leavers, func(i, j int) bool {
		if leavers[i].Power != leavers[j].Power {
			return leavers[i].Power > leavers[j].Power
		}
		return bytes.Compare(leavers[i].Operator, leavers[j].Operator) < 0
	})
	// A hold is made only if it lowers out and every seat of the set it gives
	// holds power: a leaver at 0 there cannot keep signing (S11 W3f-1), and
	// one that would leave another seat at 0 is not held (S11 W3g-1); the
	// next is tried.
	next := len(targets)
	for _, l := range leavers {
		if !outShare.GT(in.Cap) {
			break
		}
		try := append([]seat(nil), set...)
		var gave []seat
		if uint32(len(try)) >= in.Seats {
			i := lastEntrant(try)
			if i < 0 {
				break
			}
			gave = []seat{try[i]}
			try = append(try[:i:i], try[i+1:]...)
		}
		try = append(try, seat{Target{Profile: leaverProfiles[string(l.Operator)], Kind: SeatKind_SEAT_KIND_HELD_OVER}, next})
		// inShare is not read after step 1: the result's shares are
		// recomputed from the final set below.
		p, _, outS, err := shares(try)
		if err != nil {
			return CapResult{}, err
		}
		if !positive(p) || !outS.LT(outShare) {
			continue
		}
		deferred = append(deferred, gave...)
		set, powers, outShare = try, p, outS
		next++
		heldOver = append(heldOver, l.Operator)
	}

	// 3. Deferred validators back into free seats, highest priority first.
	sort.SliceStable(deferred, func(i, j int) bool { return deferred[i].prio < deferred[j].prio })
	var still []seat
	for _, d := range deferred {
		if uint32(len(set)) >= in.Seats {
			still = append(still, d)
			continue
		}
		// The out share is not checked here: with every seat of try above
		// power 0, adding a seat leaves no current validator out, so it
		// cannot rise. Step 4 reads powers; the shares are recomputed below.
		try := append(append([]seat(nil), set...), d)
		p, inS, _, err := shares(try)
		if err != nil {
			return CapResult{}, err
		}
		if !positive(p) || inS.GT(in.Cap) {
			still = append(still, d)
			continue
		}
		set, powers = try, p
	}

	// 4. The one exempt entrant, when nothing could enter under the cap. The
	// set holds a seat only at a power above 0; with none held, no validator
	// that has signed stays, and the rule below applies (S11 W3f-1). Only an
	// entering validator can be exempt: a held target that waited at power 0
	// is left to the rules above (S11 W3g-F2).
	var exempt sdk.ValAddress
	allWatched, anyHeld := true, false
	for i, s := range set {
		if powers[i].Power <= 0 {
			continue
		}
		anyHeld = true
		if !watched(s) {
			allWatched = false
			break
		}
	}
	allWatched = allWatched && anyHeld
	if len(still) > 0 && len(still) == len(deferred) && allWatched && uint32(len(set)) < in.Seats {
		for i, d := range still {
			if !entering(d) {
				continue
			}
			// Exempt from the cap by design; the powers and shares of the
			// final set are recomputed below.
			try := append(append([]seat(nil), set...), d)
			p, _, _, err := shares(try)
			if err != nil {
				return CapResult{}, err
			}
			if !positive(p) {
				continue
			}
			set = try
			exempt = d.Profile.Operator
			still = append(still[:i:i], still[i+1:]...)
			break
		}
	}

	sort.SliceStable(set, func(i, j int) bool { return set[i].prio < set[j].prio })

	// A validator that has signed stays only at a power above 0 in the new
	// set; at 0 it signs nothing (S11 W3f-1).
	signedAbove0 := func(set []seat) (bool, []SeatPower, math.LegacyDec, math.LegacyDec, error) {
		p, inS, outS, err := shares(set)
		if err != nil {
			return false, nil, math.LegacyDec{}, math.LegacyDec{}, err
		}
		for i, s := range set {
			if watched(s) && p[i].Power > 0 {
				return true, p, inS, outS, nil
			}
		}
		return false, p, inS, outS, nil
	}
	signedStays, _, _, _, err := signedAbove0(set)
	if err != nil {
		return CapResult{}, err
	}
	// No validator that has signed stays, yet one can keep signing (S11
	// W3d-F2). The first that holds a power above 0 alone is kept: a leaver by
	// largest current power, then a target deferred at power 0 by priority
	// (one at 0 even alone cannot sign, S11 W3e-F2). The seats of the set,
	// none of which has signed, are put back after it in priority order, each
	// only if it fits the seat count and every seat keeps a power above 0 (S11
	// W3g-1); a seat left out is deferred, or leaves if held over. While out
	// of the set so rebuilt is above the cap, each one after the first in that
	// order is kept too where every seat stays above 0 and out of the set
	// rebuilt with it falls (S11 W3g-F1, W3h-1): one can take a seat a held
	// validator would keep, whose current power then leaves. The phases do not
	// run again in this step.
	if !signedStays && len(targets) > 0 {
		var keep []seat
		for _, l := range leavers {
			if l.Watched {
				keep = append(keep, seat{Target{Profile: leaverProfiles[string(l.Operator)], Kind: SeatKind_SEAT_KIND_HELD_OVER}, next})
				next++
			}
		}
		for _, d := range still {
			if watched(d) {
				keep = append(keep, d)
			}
		}
		// rebuild puts the seats of the set back after the signed ones; it
		// returns the set, the seats left out, and out of the set.
		rebuild := func(signed []seat) ([]seat, []seat, math.LegacyDec, error) {
			try := append([]seat(nil), signed...)
			var left []seat
			for _, s := range set {
				if uint32(len(try)) < in.Seats {
					p, _, _, err := shares(append(append([]seat(nil), try...), s))
					if err != nil {
						return nil, nil, math.LegacyDec{}, err
					}
					if positive(p) {
						try = append(try, s)
						continue
					}
				}
				left = append(left, s)
			}
			_, _, outS, err := shares(try)
			return try, left, outS, err
		}
		for at, k := range keep {
			p, _, _, err := shares([]seat{k})
			if err != nil {
				return CapResult{}, err
			}
			if p[0].Power <= 0 {
				continue
			}
			signed := []seat{k}
			try, left, outS, err := rebuild(signed)
			if err != nil {
				return CapResult{}, err
			}
			for _, c := range keep[at+1:] {
				if !keepMore || !outS.GT(in.Cap) || uint32(len(signed)) >= in.Seats {
					break
				}
				with := append(append([]seat(nil), signed...), c)
				p, _, _, err := shares(with)
				if err != nil {
					return CapResult{}, err
				}
				if !positive(p) {
					continue
				}
				rebuilt, dropped, o, err := rebuild(with)
				if err != nil {
					return CapResult{}, err
				}
				if o.LT(outS) {
					signed, try, left, outS = with, rebuilt, dropped, o
				}
			}
			isSigned := map[string]bool{}
			for _, s := range signed {
				isSigned[string(s.Profile.Operator)] = true
			}
			waiting := still[:0:0]
			for _, d := range still {
				if !isSigned[string(d.Profile.Operator)] {
					waiting = append(waiting, d)
				}
			}
			still = waiting
			for _, s := range left {
				if s.Kind != SeatKind_SEAT_KIND_HELD_OVER {
					still = append(still, s)
					continue
				}
				kept := heldOver[:0:0]
				for _, h := range heldOver {
					if !h.Equals(s.Profile.Operator) {
						kept = append(kept, h)
					}
				}
				heldOver = kept
			}
			sort.SliceStable(still, func(i, j int) bool { return still[i].prio < still[j].prio })
			for _, s := range signed {
				if s.Kind == SeatKind_SEAT_KIND_HELD_OVER {
					heldOver = append(heldOver, s.Profile.Operator)
				}
			}
			set = try
			sort.SliceStable(set, func(i, j int) bool { return set[i].prio < set[j].prio })
			signedStays = true
			break
		}
	}

	// Still no validator that has signed stays, and none can: the targets in
	// full, but for those at power 0 there (S11 W3g-1). Under SeatPowers,
	// where removing a seat never lowers another's power, a target that has
	// signed and holds power there was seated above already; under other
	// powers one can hold power there only: it then stays, and the result is
	// not a full replacement (S11 W3f-1).
	if !signedStays && len(targets) > 0 {
		full := make([]seat, len(targets))
		for i, t := range targets {
			full[i] = seat{t, i}
		}
		full, gone, _, _, _, err := settle(full)
		if err != nil {
			return CapResult{}, err
		}
		sort.SliceStable(gone, func(i, j int) bool { return gone[i].prio < gone[j].prio })
		stays, p, inS, outS, err := signedAbove0(full)
		if err != nil {
			return CapResult{}, err
		}
		res := CapResult{
			Powers:   p,
			Cut:      cut,
			InShare:  inS,
			OutShare: outS,
			Met:      !inS.GT(in.Cap) && !outS.GT(in.Cap),
			Replaced: !stays,
		}
		for _, s := range full {
			res.Seats = append(res.Seats, s.Target)
		}
		for _, s := range gone {
			res.Deferred = append(res.Deferred, s.Profile.Operator)
		}
		return res, nil
	}

	if powers, inShare, outShare, err = shares(set); err != nil {
		return CapResult{}, err
	}
	out := CapResult{
		Powers:   powers,
		HeldOver: heldOver,
		Cut:      cut,
		Exempt:   exempt,
		InShare:  inShare,
		OutShare: outShare,
		Met:      exempt == nil && !inShare.GT(in.Cap) && !outShare.GT(in.Cap),
	}
	for _, s := range set {
		out.Seats = append(out.Seats, s.Target)
	}
	for _, d := range still {
		out.Deferred = append(out.Deferred, d.Profile.Operator)
	}
	return out, nil
}

// LimitUnwatched gives the CometBFT powers of a set in which the validators
// marked unwatched (they have not signed a block since they entered it) hold
// more than limit of the power: every unwatched power is scaled by the same
// factor to a total of at most t = floor(limit·W/(1-limit)), W the watched
// power, each rounded down; the watched powers are unchanged (S11 design R5).
// Within the limit, with no unwatched or no watched power, or with a limit of
// 1 or more, the powers are returned unchanged.
//
// A scaled power is at least 1, since a member's power cannot be 0. That
// floor is the one exception to the bound (S11 W3b-F5): without it the
// unwatched hold at most limit of the total; with it, each of the n
// unwatched validators it raises adds less than one unit, so they hold at
// most t + n. The watched validators therefore keep more than 2/3 of the
// power whenever W·(1-3·limit) > 2n·(1-limit): W > 6n at 0.25, W > 134n at
// max_power_change's bound of 0.33. In stock mode one watched validator at
// the 2,000 SCN entry floor has a stock power of 200,000, and n is at most
// 75. In selected mode W is VP power, floor(2,000 · WARP) for that validator
// (at least 1 while VP > 0), and a seat or a held-over leaver is kept at any
// WARP above 0, so there the bound depends on WARP (S11 W3c2-F2): one such
// validator against the 74 unsigned validators of a 75-seat set falls below
// W > 6n at 0.25 with WARP under 0.2225.
func LimitUnwatched(powers []int64, unwatched []bool, limit math.LegacyDec) []int64 {
	out := append([]int64(nil), powers...)
	if len(unwatched) != len(powers) || limit.IsNil() || limit.GTE(math.LegacyOneDec()) {
		return out
	}
	u, w := math.ZeroInt(), math.ZeroInt()
	for i, p := range powers {
		if unwatched[i] {
			u = u.AddRaw(p)
		} else {
			w = w.AddRaw(p)
		}
	}
	if !u.IsPositive() || !w.IsPositive() {
		return out
	}
	rest := math.LegacyOneDec().Sub(limit)
	// Within the limit: u / (u + w) <= limit, that is u * (1 - limit) <= limit * w.
	if !math.LegacyNewDecFromInt(u).Mul(rest).GT(limit.MulInt(w)) {
		return out
	}
	// The unwatched total: the largest t with t / (t + w) <= limit.
	t := limit.MulInt(w).Quo(rest).TruncateInt()
	for i, p := range powers {
		if !unwatched[i] {
			continue
		}
		v := math.NewInt(p).Mul(t).Quo(u).Int64()
		if v < 1 {
			v = 1
		}
		out[i] = v
	}
	return out
}

// share is part/total as a LegacyDec, 0 when total is 0.
func share(part, total int64) math.LegacyDec {
	if total <= 0 {
		return math.LegacyZeroDec()
	}
	return math.LegacyNewDec(part).QuoInt64(total)
}

func capOrZero(i math.Int) math.Int {
	if i.IsNil() || i.IsNegative() {
		return math.ZeroInt()
	}
	return i
}

func decOrZero(d math.LegacyDec) math.LegacyDec {
	if d.IsNil() {
		return math.LegacyZeroDec()
	}
	return d
}
