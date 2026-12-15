package types

import (
	"fmt"
	"math/rand"
	"strings"
	"testing"

	"cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"
)

// Rotation inputs of the shape the keeper gives the change cap, under
// SeatPowers: every validator compliant with a VP above 0 before the entity
// cap, the targets that fit the seats above 0 among themselves (the rotate
// drop loop), and leavers that hold power alone. On every case: the result
// does not depend on the order of Current, a kept target that has signed is
// seated, a result with targets is never empty, the set is replaced in full
// only when no target or leaver has signed, the exempt entrant is not a
// validator CometBFT holds (S11 W3g-F2), the seats are the targets in
// priority order and then the held-over, no seat is at power 0, no result
// leaves out above the cap with a seat free while a leaver that has signed,
// and would fit with every seat above 0, is left out (S11 W3g-F1), and the
// validators that have signed kept after the first lower out against the
// result without them (S11 W3h-1).
func TestChangeCapKeeperShapedInputs(t *testing.T) {
	for _, seed := range []int64{11, 12, 13} {
		checkChangeCapKeeperShaped(t, seed, 25_000)
	}
}

// capDump renders a result for comparison.
func capDump(res CapResult) string {
	var b strings.Builder
	for i, s := range res.Seats {
		fmt.Fprintf(&b, "%x:%d:%d:%s ", s.Profile.Operator[:1], s.Kind, res.Powers[i].Power, res.Powers[i].VP)
	}
	ops := func(name string, as []sdk.ValAddress) {
		fmt.Fprintf(&b, "%s[", name)
		for _, a := range as {
			fmt.Fprintf(&b, "%x ", a[:1])
		}
		b.WriteString("] ")
	}
	ops("def", res.Deferred)
	ops("held", res.HeldOver)
	ops("cut", res.Cut)
	fmt.Fprintf(&b, "ex=%x in=%s out=%s met=%v repl=%v", []byte(res.Exempt), res.InShare, res.OutShare, res.Met, res.Replaced)
	return b.String()
}

func checkChangeCapKeeperShaped(t *testing.T, seed int64, cases int) {
	t.Helper()
	valOp := func(i int) sdk.ValAddress {
		return sdk.ValAddress([]byte{byte(i), 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16, 17, 18, 19})
	}
	warps := []math.LegacyDec{math.LegacyNewDec(20), math.LegacyNewDec(50), math.LegacyNewDec(80), math.LegacyNewDec(100)}
	cap := math.LegacyMustNewDecFromStr("0.25")
	rng := rand.New(rand.NewSource(seed))
	var heldOverN, signedHeldOverN, moreKeptN, metLostN int
	for it := 0; it < cases; it++ {
		u := 2 + rng.Intn(7)
		prof := map[string]Profile{}
		held := map[string]Held{}
		var cur []Held
		groups := 1 + rng.Intn(3)
		for i := 0; i < u; i++ {
			op := valOp(i + 1)
			k := string(op)
			group := k
			if g := rng.Intn(groups + 1); g < groups {
				group = string(rune('a' + g))
			}
			var p Profile
			for {
				p = Profile{Operator: op, Group: group, Warp: warps[rng.Intn(len(warps))], Capped: math.NewInt(int64(1 + rng.Intn(60))), Compliant: true}
				if p.PreCapVP().IsPositive() {
					break
				}
			}
			prof[k] = p
			if rng.Intn(3) > 0 {
				h := Held{Operator: op, Power: int64(1 + rng.Intn(60)), Watched: rng.Intn(3) > 0}
				cur = append(cur, h)
				held[k] = h
			}
		}
		entityCap := math.NewInt(int64(1 + rng.Intn(150)))
		reduction := math.NewInt([]int64{1, 7}[rng.Intn(2)])
		seats := uint32(1 + rng.Intn(u+1))
		perm := rng.Perm(u)
		var targets []Target
		isT := map[string]bool{}
		for _, i := range perm[:rng.Intn(u+1)] {
			k := string(valOp(i + 1))
			targets = append(targets, Target{Profile: prof[k], Kind: SeatKind_SEAT_KIND_RANKING})
			isT[k] = true
		}
		// The rotate drop loop: a target at power 0 among those that fit the
		// seats is dropped, and the next is checked in turn.
		for {
			n := min(len(targets), int(seats))
			ps := make([]Profile, n)
			for i := range ps {
				ps[i] = targets[i].Profile
			}
			pw, err := SeatPowers(ps, entityCap, reduction)
			if err != nil {
				t.Fatal(err)
			}
			kept := targets[:0:0]
			for i, tg := range targets {
				if i < n && pw[i].Power <= 0 {
					delete(isT, string(tg.Profile.Operator))
					continue
				}
				kept = append(kept, tg)
			}
			if len(kept) == len(targets) {
				break
			}
			targets = kept
		}
		leavers := map[string]Profile{}
		for _, h := range cur {
			k := string(h.Operator)
			if isT[k] || rng.Intn(5) == 0 {
				continue
			}
			if alone, err := SeatPowers([]Profile{prof[k]}, entityCap, reduction); err == nil && alone[0].Power > 0 {
				leavers[k] = prof[k]
			}
		}
		in := CapInput{Current: cur, Targets: targets, Leavers: leavers, Cap: cap, Seats: seats, EntityCap: entityCap, PowerReduction: reduction}
		res, err := ApplyChangeCap(in)
		if err != nil {
			t.Fatal(err)
		}
		fail := func(msg string) {
			t.Fatalf("seed %d it %d: %s\ncur=%v\ntargets=%v\nleavers=%d seats=%d cap=%s reduction=%s\nres=%s",
				seed, it, msg, cur, targets, len(leavers), seats, entityCap, reduction, capDump(res))
		}

		shuffled := append([]Held(nil), cur...)
		rng.Shuffle(len(shuffled), func(i, j int) { shuffled[i], shuffled[j] = shuffled[j], shuffled[i] })
		in2 := in
		in2.Current = shuffled
		res2, err := ApplyChangeCap(in2)
		if err != nil {
			t.Fatal(err)
		}
		if capDump(res) != capDump(res2) {
			fail("the result depends on the order of Current: " + capDump(res2))
		}

		without, err := applyChangeCap(in, false)
		if err != nil {
			t.Fatal(err)
		}
		if capDump(res) != capDump(without) {
			moreKeptN++
			if !res.OutShare.LT(without.OutShare) {
				fail("the validators kept after the first do not lower out; without them: " + capDump(without))
			}
			if without.Met && !res.Met {
				metLostN++
			}
		}

		kept := targets
		if uint32(len(kept)) > seats {
			kept = kept[:seats]
		}
		seated := map[string]bool{}
		var seatProfiles []Profile
		for i, s := range res.Seats {
			seated[string(s.Profile.Operator)] = true
			seatProfiles = append(seatProfiles, prof[string(s.Profile.Operator)])
			if res.Powers[i].Power <= 0 {
				fail("a seat at power 0")
			}
		}
		signedTarget, signedLeaver := false, false
		for _, k := range kept {
			if held[string(k.Profile.Operator)].Watched {
				signedTarget = true
				if !seated[string(k.Profile.Operator)] {
					fail("a kept target that has signed is not seated")
				}
			}
		}
		for k := range leavers {
			signedLeaver = signedLeaver || held[k].Watched
		}
		if len(kept) > 0 && len(res.Seats) == 0 {
			fail("an empty result with targets")
		}
		if res.Replaced && (signedTarget || signedLeaver) {
			fail("replaced in full with a target or leaver that has signed")
		}
		if res.Exempt != nil {
			if _, ok := held[string(res.Exempt)]; ok {
				fail("the exempt entrant is a validator CometBFT holds")
			}
		}
		last, heldOverSeen := -1, false
		for _, s := range res.Seats {
			if s.Kind == SeatKind_SEAT_KIND_HELD_OVER {
				heldOverSeen = true
				continue
			}
			if heldOverSeen {
				fail("a target after a held-over seat")
			}
			at := -1
			for i, k := range kept {
				if k.Profile.Operator.Equals(s.Profile.Operator) {
					at = i
				}
			}
			if at <= last {
				fail("targets out of priority order")
			}
			last = at
		}
		signedHeld := 0
		for _, h := range res.HeldOver {
			if held[string(h)].Watched {
				signedHeld++
			}
		}
		if len(res.HeldOver) > 0 {
			heldOverN++
		}
		if signedHeld > 1 {
			signedHeldOverN++
		}

		if res.OutShare.GT(cap) && uint32(len(res.Seats)) < seats {
			for _, h := range cur {
				k := string(h.Operator)
				if _, isL := leavers[k]; !isL || !h.Watched || seated[k] {
					continue
				}
				pw, err := SeatPowers(append(append([]Profile(nil), seatProfiles...), prof[k]), entityCap, reduction)
				if err != nil {
					t.Fatal(err)
				}
				fits := true
				for _, p := range pw {
					fits = fits && p.Power > 0
				}
				if fits {
					fail(fmt.Sprintf("out above the cap with a seat free, and leaver %x, which has signed and fits, is left out", h.Operator[:1]))
				}
			}
		}
	}
	t.Logf("seed %d, %d cases: with a hold-over %d, with two or more held-over validators that have signed %d, changed by those kept after the first %d (Met lost %d)",
		seed, cases, heldOverN, signedHeldOverN, moreKeptN, metLostN)
}
