package keeper

import (
	"context"
	"fmt"
	"strings"

	"github.com/saicon-network/saicon/chain/x/selection/types"
)

// SelectionInvariant implements the state half of V-17: at most MaxSeats
// seats, the mirror never empty, in selected mode the mirror holds exactly
// the seats, and in stock mode no seat is kept. It is
// read-only and never panics. Like V-14 and V-16 it is not a halting
// invariant: x/selection must never be the reason the chain stops. A read
// error is reported as broken.
func (k Keeper) SelectionInvariant(ctx context.Context) (string, bool) {
	state, err := k.State.Get(ctx)
	if err != nil {
		return fmt.Sprintf("read error: %v", err), true
	}
	seats := map[string]bool{}
	if err := k.Seats.Walk(ctx, nil, func(_ []byte, s types.Seat) (bool, error) {
		seats[s.OperatorAddress] = true
		return false, nil
	}); err != nil {
		return fmt.Sprintf("read error: %v", err), true
	}
	var problems []string
	if uint32(len(seats)) > types.MaxSeats {
		problems = append(problems, fmt.Sprintf("%d seats, more than %d", len(seats), types.MaxSeats))
	}
	mirror := map[string]bool{}
	if err := k.ledger.Mirror.Walk(ctx, nil, func(_ []byte, cv types.ConsensusValidator) (bool, error) {
		mirror[cv.OperatorAddress] = true
		return false, nil
	}); err != nil {
		return fmt.Sprintf("read error: %v", err), true
	}
	if len(mirror) == 0 {
		problems = append(problems, "the consensus set is empty")
	}
	if state.Mode == types.Mode_MODE_SELECTED {
		for s := range seats {
			if !mirror[s] {
				problems = append(problems, "seat "+s+" not in the consensus set")
			}
		}
		for m := range mirror {
			if !seats[m] {
				problems = append(problems, m+" in the consensus set without a seat")
			}
		}
	} else if len(seats) > 0 {
		problems = append(problems, fmt.Sprintf("%d seats in stock mode", len(seats)))
	}
	if len(problems) > 0 {
		return "selection V-17 broken: " + strings.Join(sorted(problems), "; "), true
	}
	return "selection V-17: the consensus set is the seats", false
}

// rotationInvariant is the rotation half of V-17: at most MaxSeats seats and
// at most the seat count; ranking and lottery seats inside the rotation's
// pool and at most maxActiveSeats per group; held-over seats inside the
// previous set; an exempt entrant only with cap_met false, seated, and from
// outside the previous set.
func rotationInvariant(rec types.Rotation, previous []types.Held, maxActiveSeats, seatCount uint32) (string, bool) {
	var problems []string
	if uint32(len(rec.Seats)) > types.MaxSeats {
		problems = append(problems, fmt.Sprintf("%d seats, more than %d", len(rec.Seats), types.MaxSeats))
	}
	if uint32(len(rec.Seats)) > seatCount {
		problems = append(problems, fmt.Sprintf("%d seats, more than the seat count %d", len(rec.Seats), seatCount))
	}
	groupOf := map[string]string{}
	inPool := map[string]bool{}
	if rec.Snapshot != nil {
		for _, c := range rec.Snapshot.Candidates {
			groupOf[c.OperatorAddress] = c.Group
			inPool[c.OperatorAddress] = c.Rank > 0
		}
	}
	prev := map[string]bool{}
	for _, h := range previous {
		prev[h.Operator.String()] = true
	}
	perGroup := map[string]uint32{}
	for _, s := range rec.Seats {
		switch s.Kind {
		case types.SeatKind_SEAT_KIND_RANKING, types.SeatKind_SEAT_KIND_LOTTERY:
			if !inPool[s.OperatorAddress] {
				problems = append(problems, s.OperatorAddress+" seated outside the pool")
			}
			g := groupOf[s.OperatorAddress]
			perGroup[g]++
			if perGroup[g] == maxActiveSeats+1 {
				problems = append(problems, fmt.Sprintf("group %s holds more than %d seats", g, maxActiveSeats))
			}
		case types.SeatKind_SEAT_KIND_HELD_OVER:
			if !prev[s.OperatorAddress] {
				problems = append(problems, s.OperatorAddress+" held over from outside the previous set")
			}
		default:
			problems = append(problems, s.OperatorAddress+" has seat kind "+s.Kind.String())
		}
	}
	if rec.Exempt != "" {
		seated := false
		for _, s := range rec.Seats {
			seated = seated || s.OperatorAddress == rec.Exempt
		}
		switch {
		case rec.CapMet:
			problems = append(problems, "exempt entrant "+rec.Exempt+" with the cap met")
		case !seated:
			problems = append(problems, "exempt entrant "+rec.Exempt+" not seated")
		case prev[rec.Exempt]:
			problems = append(problems, "exempt entrant "+rec.Exempt+" was already in the set")
		}
	}
	if len(problems) > 0 {
		return strings.Join(sorted(problems), "; "), true
	}
	return "", false
}

func sorted(s []string) []string {
	out := append([]string(nil), s...)
	for i := 1; i < len(out); i++ {
		for j := i; j > 0 && out[j] < out[j-1]; j-- {
			out[j], out[j-1] = out[j-1], out[j]
		}
	}
	return out
}
