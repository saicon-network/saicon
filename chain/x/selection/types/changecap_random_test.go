package types

import (
	"math/rand"
	"testing"

	"cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"
)

// Random change-cap inputs, checked against the rules of the result: no more
// seats than the seat count, a seat is a target or a held-over leaver, no
// seat is at power 0, every target is seated or deferred, the shares and Met
// are those of the set returned, the exempt entrant is seated and entering
// (S11 W3g-F2), and, with
// targets, a full replacement happens exactly when no validator that has
// signed can stay at a power above 0, while any other result seats one that
// has signed (S11 W3d-F2, W3e-F2, W3f-1, W3g-1). Two power models: fixed
// powers per validator, and the powers of SeatPowers, where the validators of
// an entity share its stake cap, so a validator's power depends on the set.
func TestChangeCapRandomInputsKeepTheResultRules(t *testing.T) {
	for _, entity := range []bool{false, true} {
		checkChangeCapRandom(t, 20261203, 100_000, entity)
	}
}

// checkChangeCapRandom runs random inputs from seed under one power model and
// fails on the first result that breaks a rule. A validator that has signed
// can stay when it is a kept target, a leaver or a cut held target that
// holds a power above 0 alone: under both models adding a validator never
// raises another's power, so alone is where its power is largest.
func checkChangeCapRandom(t *testing.T, seed int64, cases int, entity bool) {
	t.Helper()
	valOp := func(b byte) sdk.ValAddress {
		return sdk.ValAddress([]byte{b, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16, 17, 18, 19})
	}
	rng := rand.New(rand.NewSource(seed))
	cap := math.LegacyMustNewDecFromStr("0.25")
	warps := []math.LegacyDec{math.LegacyZeroDec(), math.LegacyNewDec(50), math.LegacyNewDec(80), math.LegacyNewDec(100)}
	var replacedN, heldOverN, exemptN int
	for it := 0; it < cases; it++ {
		u := 2 + rng.Intn(7)
		var cur []Held
		held := map[string]Held{}
		pw := map[string]int64{}
		prof := map[string]Profile{}
		for i := 0; i < u; i++ {
			op := valOp(byte(i + 1))
			k := string(op)
			pw[k] = int64(rng.Intn(4)) * int64(1+rng.Intn(50))
			group := k
			if g := rng.Intn(3); g < 2 {
				group = string(rune('a' + g))
			}
			prof[k] = Profile{
				Operator: op, Group: group, Warp: warps[rng.Intn(len(warps))],
				Capped: math.NewInt(int64(rng.Intn(4)) * int64(1+rng.Intn(60))), Compliant: rng.Intn(8) > 0,
			}
			if rng.Intn(3) > 0 {
				h := Held{Operator: op, Power: int64(1 + rng.Intn(100)), Watched: rng.Intn(2) == 0}
				cur = append(cur, h)
				held[k] = h
			}
		}
		entityCap := math.NewInt(int64(rng.Intn(200)))
		reduction := math.NewInt([]int64{1, 7}[rng.Intn(2)])
		perm := rng.Perm(u)
		nt := rng.Intn(u + 1)
		var targets []Target
		isT := map[string]bool{}
		for _, i := range perm[:nt] {
			k := string(valOp(byte(i + 1)))
			// A target has VP > 0 before the entity cap; most stay so.
			if entity {
				if p := prof[k]; (!p.Compliant || !p.PreCapVP().IsPositive()) && rng.Intn(4) > 0 {
					p.Compliant, p.Warp, p.Capped = true, math.LegacyNewDec(100), math.NewInt(int64(1+rng.Intn(60)))
					prof[k] = p
				}
			} else if pw[k] == 0 {
				pw[k] = 1
				if rng.Intn(4) == 0 {
					pw[k] = 0
				}
			}
			targets = append(targets, Target{Profile: prof[k]})
			isT[k] = true
		}
		leavers := map[string]Profile{}
		for _, h := range cur {
			if !isT[string(h.Operator)] && rng.Intn(3) > 0 {
				leavers[string(h.Operator)] = prof[string(h.Operator)]
			}
		}
		seats := uint32(rng.Intn(u + 2))

		powerOf := func(ps []Profile) []SeatPower {
			if entity {
				out, err := SeatPowers(ps, entityCap, reduction)
				if err != nil {
					t.Fatal(err)
				}
				return out
			}
			out := make([]SeatPower, len(ps))
			for i, p := range ps {
				out[i] = SeatPower{Power: pw[string(p.Operator)]}
			}
			return out
		}
		input := CapInput{Current: cur, Targets: targets, Leavers: leavers, Cap: cap, Seats: seats}
		if entity {
			input.EntityCap, input.PowerReduction = entityCap, reduction
		} else {
			input.Powers = func(ps []Profile) ([]SeatPower, error) { return powerOf(ps), nil }
		}
		res, err := ApplyChangeCap(input)
		if err != nil {
			t.Fatal(err)
		}
		fail := func(msg string) {
			t.Fatalf("seed %d entity %v it %d: %s\ncur=%v\ntargets=%v leavers=%d seats=%d pw=%v cap=%s reduction=%s\nres=%+v",
				seed, entity, it, msg, cur, targets, len(leavers), seats, pw, entityCap, reduction, res)
		}

		kept := targets
		cutHeld := map[string]bool{}
		if uint32(len(kept)) > seats {
			for _, c := range kept[seats:] {
				if _, ok := held[string(c.Profile.Operator)]; ok {
					cutHeld[string(c.Profile.Operator)] = true
				}
			}
			kept = kept[:seats]
		}
		isKept := map[string]bool{}
		var keptProfiles []Profile
		for _, kt := range kept {
			isKept[string(kt.Profile.Operator)] = true
			keptProfiles = append(keptProfiles, kt.Profile)
		}
		if uint32(len(res.Seats)) > seats {
			fail("more seats than the seat count")
		}
		if len(res.Powers) != len(res.Seats) {
			fail("powers and seats differ")
		}
		seated := make([]Profile, len(res.Seats))
		for i, s := range res.Seats {
			seated[i] = prof[string(s.Profile.Operator)]
		}
		model := powerOf(seated)
		in := map[string]bool{}
		var newTotal, unw, watchedPower int64
		for i, s := range res.Seats {
			k := string(s.Profile.Operator)
			if in[k] {
				fail("duplicate seat")
			}
			in[k] = true
			if res.Powers[i].Power != model[i].Power || entity && !res.Powers[i].VP.Equal(model[i].VP) {
				fail("power not of the seat in the set returned")
			}
			if res.Powers[i].Power <= 0 {
				fail("a seat at power 0")
			}
			newTotal += res.Powers[i].Power
			if held[k].Watched {
				watchedPower += res.Powers[i].Power
			} else {
				unw += res.Powers[i].Power
			}
			_, isL := leavers[k]
			if !isKept[k] && !isL && !cutHeld[k] {
				fail("a seat that is neither a target nor a leaver")
			}
			if !isKept[k] {
				if _, ok := held[k]; !ok {
					fail("held-over seat not held")
				}
				if s.Kind != SeatKind_SEAT_KIND_HELD_OVER {
					fail("leaver seat without the held-over kind")
				}
			}
		}
		ho := map[string]bool{}
		for _, h := range res.HeldOver {
			if !in[string(h)] || ho[string(h)] {
				fail("held-over not seated, or twice")
			}
			ho[string(h)] = true
		}
		for _, s := range res.Seats {
			if s.Kind == SeatKind_SEAT_KIND_HELD_OVER && !ho[string(s.Profile.Operator)] {
				fail("held-over seat not listed")
			}
		}
		df := map[string]bool{}
		for _, d := range res.Deferred {
			if in[string(d)] || df[string(d)] {
				fail("deferred yet seated, or twice")
			}
			if !isKept[string(d)] {
				fail("deferred is not a kept target")
			}
			df[string(d)] = true
		}
		for _, kt := range kept {
			k := string(kt.Profile.Operator)
			if !in[k] && !df[k] {
				fail("a target neither seated nor deferred")
			}
		}
		if res.Exempt != nil {
			exemptN++
			if !in[string(res.Exempt)] {
				fail("exempt entrant not seated")
			}
			if _, ok := held[string(res.Exempt)]; ok {
				fail("exempt entrant is a validator CometBFT holds")
			}
		}
		var leave, curTotal int64
		for _, h := range cur {
			curTotal += h.Power
			if !in[string(h.Operator)] {
				leave += h.Power
			}
		}
		inS, outS := share(unw, newTotal), share(leave, curTotal)
		if !inS.Equal(res.InShare) || !outS.Equal(res.OutShare) {
			fail("shares differ from those of the set returned")
		}
		if met := res.Exempt == nil && !inS.GT(cap) && !outS.GT(cap); met != res.Met {
			fail("Met differs from that of the set returned")
		}

		canStay := false
		for _, h := range cur {
			k := string(h.Operator)
			if _, isL := leavers[k]; h.Watched && (isKept[k] || isL || cutHeld[k]) {
				canStay = canStay || powerOf([]Profile{prof[k]})[0].Power > 0
			}
		}

		if len(kept) == 0 {
			if res.Replaced {
				fail("Replaced with no targets")
			}
		} else if res.Replaced {
			replacedN++
			if canStay {
				fail("Replaced, yet a validator that has signed can stay above power 0")
			}
			if watchedPower > 0 {
				fail("Replaced, yet a seat that has signed holds power")
			}
			// The kept targets but for those at power 0 among them, which are
			// deferred, taken out the first one at a time.
			stay := append([]Profile(nil), keptProfiles...)
			var gone []Profile
			for {
				z := -1
				for i, p := range powerOf(stay) {
					if p.Power <= 0 {
						z = i
						break
					}
				}
				if z < 0 {
					break
				}
				gone = append(gone, stay[z])
				stay = append(stay[:z:z], stay[z+1:]...)
			}
			if len(res.Seats) != len(stay) || len(res.Deferred) != len(gone) || len(res.HeldOver) != 0 || res.Exempt != nil {
				fail("Replaced is not the targets in full but for those at power 0")
			}
			for i := range stay {
				if !res.Seats[i].Profile.Operator.Equals(stay[i].Operator) {
					fail("Replaced seats out of priority order")
				}
			}
			for i := range gone {
				if !res.Deferred[i].Equals(gone[i].Operator) {
					fail("Replaced defers other targets")
				}
			}
		} else {
			if watchedPower <= 0 {
				fail("not Replaced, yet no seat that has signed holds power")
			}
			if !canStay {
				fail("not Replaced, yet no validator that has signed can stay")
			}
		}
		if len(res.HeldOver) > 0 {
			heldOverN++
		}
	}
	t.Logf("seed %d entity %v, %d cases: replaced %d, with a hold-over %d, with an exempt entrant %d",
		seed, entity, cases, replacedN, heldOverN, exemptN)
}
