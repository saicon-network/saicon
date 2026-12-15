package keeper

import (
	"encoding/hex"
	"errors"
	"strconv"
	"strings"

	"cosmossdk.io/collections"
	"cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/saicon-network/saicon/chain/x/selection/types"
)

// Rotation reasons: a fixed set, joined by "; " when several hold.
const (
	rotationNoSnapshot    = "no snapshot of this round"
	rotationNotDrawn      = "the round was not drawn"
	rotationBelowMinSeats = "below min_seats"
	rotationCapNotMet     = "change cap not met"
	rotationExemptEntrant = "exempt entrant"
	rotationTargetsCut    = "targets beyond the seat count"
	rotationReplaced      = "targets seated in full: no signed validator can stay"
	rotationNoSignedHeld  = "no validator held has signed yet"
)

// rotate processes a round x/randomness closed (S11 design R3, R5). With the
// round's snapshot and a drawn seed it fills the seats: the snapshot's
// ranking seats, then the lottery's winners; a target that cannot take a seat
// now (a pool condition other than WARP and the entity caps fails) is dropped
// and its seat stays empty; the change cap may defer entering validators,
// hold over leaving ones and admit one exempt entrant; when no validator that
// has signed can stay (none is a target, none can keep signing), the targets
// are seated in full. A target whose power among the targets that fit the
// seats is 0 (its entity's stake cap taken by targets ahead of it) can never
// sign and is dropped too (S11 W3e-F1). A rotation with no snapshot of the
// round, or whose round was not drawn, keeps the set, and so does one at
// which no validator CometBFT holds has signed yet, right after a full
// replacement (S11 W3d-F1). One that yields fewer than min_seats seats moves
// the module to the stock set. It reports whether it seated its targets in
// full; the step announces that once refresh has kept the seats (S11
// W3e-F1).
func (k Keeper) rotate(ctx sdk.Context, params types.Params, state *types.State, round uint64) (bool, error) {
	rec := types.Rotation{
		Round:    round,
		Height:   ctx.BlockHeight(),
		InShare:  math.LegacyZeroDec(),
		OutShare: math.LegacyZeroDec(),
	}
	snap, err := k.Snapshot.Get(ctx)
	hasSnap := err == nil && snap.Round == round
	if err != nil && !errors.Is(err, collections.ErrNotFound) {
		return false, err
	}
	if err == nil && snap.Round <= round {
		if err := k.Snapshot.Remove(ctx); err != nil {
			return false, err
		}
	}
	seed, drawn, found, err := k.randomness.ClosedRoundSeed(ctx, round)
	if err != nil {
		return false, err
	}
	if found {
		rec.Seed = hex.EncodeToString(seed)
	}
	if hasSnap {
		rec.Snapshot = &snap
	}
	switch {
	case !hasSnap:
		return false, k.skip(ctx, rec, rotationNoSnapshot)
	case !found || !drawn:
		return false, k.skip(ctx, rec, rotationNotDrawn)
	}

	e, err := k.loadEnv(ctx)
	if err != nil {
		return false, err
	}

	// Targets in priority order: ranking by rank, then lottery by draw order.
	type pick struct {
		op   string
		kind types.SeatKind
	}
	var picks []pick
	for _, op := range snap.Ranking {
		picks = append(picks, pick{op, types.SeatKind_SEAT_KIND_RANKING})
	}
	for _, t := range types.Draw(seed, snap.Tickets, snap.LotterySeats) {
		rec.Drawn = append(rec.Drawn, t.Holder)
		picks = append(picks, pick{t.Holder, types.SeatKind_SEAT_KIND_LOTTERY})
	}
	var targets []types.Target
	isTarget := map[string]bool{}
	for _, pk := range picks {
		op, err := sdk.ValAddressFromBech32(pk.op)
		if err != nil {
			return false, err
		}
		p, _, reason, err := k.profile(ctx, e, op)
		if err != nil {
			return false, err
		}
		if reason != "" || !types.VotingPower(p.Capped, p.Warp).IsPositive() {
			rec.Dropped = append(rec.Dropped, pk.op)
			continue
		}
		targets = append(targets, types.Target{Profile: p, Kind: pk.kind})
		isTarget[string(op)] = true
	}
	// A target at power 0 among those that fit the seats would be seated and
	// ejected in the same block (S11 W3e-F1). Dropping one can let a later
	// target in, whose share of the entity cap is checked in turn.
	for {
		n := min(len(targets), int(params.Seats()))
		profiles := make([]types.Profile, n)
		for i := range profiles {
			profiles[i] = targets[i].Profile
		}
		powers, err := types.SeatPowers(profiles, e.entityCap, e.powerReduction)
		if err != nil {
			return false, err
		}
		kept := targets[:0:0]
		for i, t := range targets {
			if i < n && powers[i].Power <= 0 {
				rec.Dropped = append(rec.Dropped, t.Profile.Operator.String())
				delete(isTarget, string(t.Profile.Operator))
				continue
			}
			kept = append(kept, t)
		}
		if len(kept) == len(targets) {
			break
		}
		targets = kept
	}

	// What CometBFT holds, and who of it could be held over: a validator
	// that can keep signing (bonded, not jailed, VP > 0), whatever the pool
	// conditions say.
	current, err := k.ledger.current(ctx)
	if err != nil {
		return false, err
	}
	// Right after a full replacement none of the set has signed: there is
	// no signed power to keep, and seating the round's targets would drop
	// validators x/staking still bonds. The set is kept until the next round
	// (S11 W3d-F1).
	if len(current) > 0 && !anySigned(current) {
		return false, k.skip(ctx, rec, rotationNoSignedHeld)
	}
	leavers := map[string]types.Profile{}
	for _, h := range current {
		if isTarget[string(h.Operator)] {
			continue
		}
		p, reason, _, err := k.profile(ctx, e, h.Operator)
		if err != nil {
			return false, err
		}
		if reason == "" && p.Compliant && types.VotingPower(p.Capped, p.Warp).IsPositive() {
			leavers[string(h.Operator)] = p
		}
	}

	res, err := types.ApplyChangeCap(types.CapInput{
		Current:        current,
		Targets:        targets,
		Leavers:        leavers,
		Cap:            params.MaxPowerChange,
		Seats:          params.Seats(),
		EntityCap:      e.entityCap,
		PowerReduction: e.powerReduction,
	})
	if err != nil {
		return false, err
	}
	for _, d := range res.Deferred {
		rec.Deferred = append(rec.Deferred, d.String())
	}
	for _, h := range res.HeldOver {
		rec.HeldOver = append(rec.HeldOver, h.String())
	}
	for _, c := range res.Cut {
		rec.Dropped = append(rec.Dropped, c.String())
	}
	if res.Exempt != nil {
		rec.Exempt = res.Exempt.String()
	}
	rec.InShare, rec.OutShare, rec.CapMet = res.InShare, res.OutShare, res.Met
	var reasons []string
	if len(res.Cut) > 0 {
		reasons = append(reasons, rotationTargetsCut)
	}
	switch {
	case res.Exempt != nil:
		reasons = append(reasons, rotationExemptEntrant)
	case res.Replaced:
		reasons = append(reasons, rotationReplaced)
	case !res.Met:
		reasons = append(reasons, rotationCapNotMet)
	}

	var seated int
	for _, p := range res.Powers {
		if p.Power > 0 {
			seated++
		}
	}
	if seated == 0 || uint32(seated) < params.MinSeats {
		rec.Outcome = types.RotationOutcome_ROTATION_OUTCOME_FALLBACK
		rec.Reason = strings.Join(append([]string{rotationBelowMinSeats}, reasons...), "; ")
		ctx.Logger().Info("selection: rotation below min_seats", "round", round, "seats", seated, "min_seats", params.MinSeats)
		if err := k.toStock(ctx, state, reasonRotationBelowMinSeats); err != nil {
			return false, err
		}
		return false, k.record(ctx, rec)
	}
	rec.Reason = strings.Join(reasons, "; ")

	if err := k.Seats.Clear(ctx, nil); err != nil {
		return false, err
	}
	for i, t := range res.Seats {
		seat := types.Seat{OperatorAddress: t.Profile.Operator.String(), Kind: t.Kind, Vp: res.Powers[i].VP}
		if err := k.Seats.Set(ctx, t.Profile.Operator, seat); err != nil {
			return false, err
		}
		rec.Seats = append(rec.Seats, seat)
	}
	state.Mode, state.ModeReason = types.Mode_MODE_SELECTED, ""
	state.LastRotationHeight, state.LastRotationRound = ctx.BlockHeight(), round
	rec.Outcome = types.RotationOutcome_ROTATION_OUTCOME_APPLIED
	replaced := res.Replaced && anySigned(current)

	if msg, broken := rotationInvariant(rec, current, e.maxActiveSeats, params.Seats()); broken {
		ctx.Logger().Error("selection: V-17 broken at rotation", "round", round, "msg", msg)
	}
	return replaced, k.record(ctx, rec)
}

// skip records a rotation that keeps the set.
func (k Keeper) skip(ctx sdk.Context, rec types.Rotation, reason string) error {
	rec.Outcome, rec.Reason = types.RotationOutcome_ROTATION_OUTCOME_SKIPPED, reason
	ctx.Logger().Info("selection: rotation skipped; the set is kept", "round", rec.Round, "reason", reason)
	ctx.EventManager().EmitEvent(sdk.NewEvent(
		types.EventTypeRotationSkipped,
		sdk.NewAttribute(types.AttributeKeyRound, strconv.FormatUint(rec.Round, 10)),
		sdk.NewAttribute(types.AttributeKeyReason, reason),
	))
	return k.storeRotation(ctx, rec)
}

// record stores an applied or fallen-back rotation and announces it.
func (k Keeper) record(ctx sdk.Context, rec types.Rotation) error {
	seats := make([]string, len(rec.Seats))
	for i, s := range rec.Seats {
		seats[i] = s.OperatorAddress
	}
	ctx.EventManager().EmitEvent(sdk.NewEvent(
		types.EventTypeRotation,
		sdk.NewAttribute(types.AttributeKeyRound, strconv.FormatUint(rec.Round, 10)),
		sdk.NewAttribute(types.AttributeKeySeed, rec.Seed),
		sdk.NewAttribute(types.AttributeKeyReason, rec.Reason),
		sdk.NewAttribute(types.AttributeKeySeats, strings.Join(seats, ",")),
		sdk.NewAttribute(types.AttributeKeyDrawn, strings.Join(rec.Drawn, ",")),
		sdk.NewAttribute(types.AttributeKeyDropped, strings.Join(rec.Dropped, ",")),
		sdk.NewAttribute(types.AttributeKeyDeferred, strings.Join(rec.Deferred, ",")),
		sdk.NewAttribute(types.AttributeKeyHeldOver, strings.Join(rec.HeldOver, ",")),
		sdk.NewAttribute(types.AttributeKeyInShare, rec.InShare.String()),
		sdk.NewAttribute(types.AttributeKeyOutShare, rec.OutShare.String()),
		sdk.NewAttribute(types.AttributeKeyCapMet, strconv.FormatBool(rec.CapMet)),
		sdk.NewAttribute(types.AttributeKeyExempt, rec.Exempt),
	))
	ctx.Logger().Info("selection: rotation", "round", rec.Round, "outcome", rec.Outcome.String(),
		"seats", len(rec.Seats), "reason", rec.Reason)
	return k.storeRotation(ctx, rec)
}

// storeRotation writes a record and keeps the newest MaxRotationHistory.
func (k Keeper) storeRotation(ctx sdk.Context, rec types.Rotation) error {
	if err := k.Rotations.Set(ctx, rec.Round, rec); err != nil {
		return err
	}
	var rounds []uint64
	if err := k.Rotations.Walk(ctx, nil, func(r uint64, _ types.Rotation) (bool, error) {
		rounds = append(rounds, r)
		return false, nil
	}); err != nil {
		return err
	}
	for i := 0; uint64(len(rounds)-i) > types.MaxRotationHistory; i++ {
		if err := k.Rotations.Remove(ctx, rounds[i]); err != nil {
			return err
		}
	}
	return nil
}
