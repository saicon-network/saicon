package keeper

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"

	"cosmossdk.io/collections"
	"cosmossdk.io/math"
	abci "github.com/cometbft/cometbft/abci/types"
	cmtprotocrypto "github.com/cometbft/cometbft/proto/tendermint/crypto"
	sdk "github.com/cosmos/cosmos-sdk/types"
	stakingtypes "github.com/cosmos/cosmos-sdk/x/staking/types"

	"github.com/saicon-network/saicon/chain/x/selection/types"
)

var errNotAValidator = errors.New("x/staking returned a validator of an unexpected type")

// Stock-mode reasons: a fixed set, so consensus state never carries an error
// text (the error goes to the log and the step_failed event).
const (
	reasonGenesis               = "genesis"
	reasonUpgrade               = "upgrade v0.12.0"
	reasonDisabled              = "selection disabled"
	reasonBelowMinSeats         = "seats below min_seats"
	reasonRotationBelowMinSeats = "rotation below min_seats"
	reasonNoSignedSeat          = "no signed seat stays"
)

// EndBlock computes the set CometBFT should hold and returns the difference
// from what it holds (S11 design R4). It runs after every other module, so it
// sees the round x/randomness closed or opened in this block and the state
// every other module settled.
//
// It never returns an error and never panics. The step runs in a cache
// context, and a returned error or a panic discards every write it made. The
// set CometBFT holds is then kept, less the validators x/staking has jailed,
// unbonded or left at power 0, which leave in this same block, and with the
// share limit applied to the others (the eject-only step, itself cached and
// recovered, reads x/staking and the mirror; see ejectOnly); if that fails
// too, nothing is returned and the set stays as it is. The next block runs
// the full step again. A failure moves the chain to the stock set only when
// no validator that has signed stays: the eject-only step then writes
// x/staking's set in full and moves to stock mode (S11 design R5, W3d-F1).
//
// The chain stops only where a stock chain stops: when x/staking bonds no
// validator, every validator is removed and CometBFT refuses the empty set.
func (k Keeper) EndBlock(ctx context.Context) ([]abci.ValidatorUpdate, error) {
	sdkCtx := sdk.UnwrapSDKContext(ctx)
	updates, err := runCached(sdkCtx, k.step)
	if err == nil {
		return updates, nil
	}
	sdkCtx.Logger().Error("selection: block step failed; only the eject-only step applies in this block", "err", err)
	sdkCtx.EventManager().EmitEvent(sdk.NewEvent(
		types.EventTypeStepFailed,
		sdk.NewAttribute(types.AttributeKeyError, err.Error()),
	))
	updates, err = runCached(sdkCtx, k.ejectOnly)
	if err != nil {
		sdkCtx.Logger().Error("selection: eject-only step failed; the consensus set is unchanged", "err", err)
		return nil, nil
	}
	return updates, nil
}

// runCached runs f in a cache context and writes its state only if it
// returns without an error and without a panic; a panic is returned as an
// error.
func runCached(ctx sdk.Context, f func(sdk.Context) ([]abci.ValidatorUpdate, error)) (updates []abci.ValidatorUpdate, err error) {
	cctx, write := ctx.CacheContext()
	defer func() {
		if r := recover(); r != nil {
			updates, err = nil, fmt.Errorf("panic: %v", r)
		}
	}()
	updates, err = f(cctx)
	if err != nil {
		return nil, err
	}
	write()
	return updates, nil
}

// step is one block of the selection.
func (k Keeper) step(ctx sdk.Context) ([]abci.ValidatorUpdate, error) {
	if err := k.ledger.MarkSigned(ctx, ctx.VoteInfos()); err != nil {
		return nil, err
	}
	params, err := k.Params.Get(ctx)
	if err != nil {
		return nil, err
	}
	state, err := k.State.Get(ctx)
	if err != nil {
		return nil, err
	}
	latest, closed, err := k.randomness.LatestClosedRound(ctx)
	if err != nil {
		return nil, err
	}

	if !params.Enabled {
		if state.Mode != types.Mode_MODE_STOCK || state.ModeReason != reasonDisabled {
			if err := k.toStock(ctx, &state, reasonDisabled); err != nil {
				return nil, err
			}
		}
		// Rounds closed while off are never rotated on later.
		if closed && latest > state.LastRound {
			state.LastRound = latest
		}
		if err := k.Snapshot.Remove(ctx); err != nil {
			return nil, err
		}
		if err := k.State.Set(ctx, state); err != nil {
			return nil, err
		}
		return k.stockStep(ctx, params)
	}

	var replaced bool
	if closed && latest > state.LastRound {
		if replaced, err = k.rotate(ctx, params, &state, latest); err != nil {
			return nil, err
		}
		state.LastRound = latest
	}

	if round, fresh, err := k.randomness.FreshWindow(ctx); err != nil {
		return nil, err
	} else if fresh {
		snap, err := k.Snapshot.Get(ctx)
		if errors.Is(err, collections.ErrNotFound) || (err == nil && snap.Round != round) {
			// A failed snapshot leaves the round without one, and its
			// rotation keeps the set; it is retried while the window has no
			// output.
			sctx, swrite := ctx.CacheContext()
			if serr := k.takeSnapshot(sctx, params, round); serr != nil {
				ctx.Logger().Error("selection: snapshot not taken; retried while the window has no output",
					"round", round, "err", serr)
			} else {
				swrite()
			}
		} else if err != nil {
			return nil, err
		}
	}

	var set []member
	if state.Mode == types.Mode_MODE_SELECTED {
		if set, err = k.refresh(ctx, params, &state); err != nil {
			return nil, err
		}
	}
	// A rotation's full replacement is announced only once refresh has kept
	// its seats; if refresh moved to the stock set instead, the stock step
	// reports what it writes (S11 W3e-F1).
	if replaced && state.Mode == types.Mode_MODE_SELECTED {
		k.setReplaced(ctx, stepRotation, operatorsOf(set))
	}
	if err := k.State.Set(ctx, state); err != nil {
		return nil, err
	}
	if state.Mode != types.Mode_MODE_SELECTED {
		return k.stockStep(ctx, params)
	}
	updates, err := k.ledger.apply(ctx, set, params.MaxPowerChange)
	if err != nil {
		return nil, err
	}
	if msg, broken := k.SelectionInvariant(ctx); broken {
		ctx.Logger().Error("selection: V-17 broken", "msg", msg)
	}
	return updates, nil
}

// stockStep moves the set CometBFT holds one step toward x/staking's bonded
// set (S11 design R5): the validators it holds that x/staking still bonds keep
// their seats at their stock power at once, the others leave, and x/staking's
// other validators enter under the change cap, smallest first, so that no
// step seats more than max_power_change of the power with validators that
// have not signed since they entered. When no validator that has signed
// stays, x/staking's set is written in full, as a stock chain writes it
// (selection_set_replaced); when x/staking bonds no validator, every
// validator is removed (noBondedValidator).
func (k Keeper) stockStep(ctx sdk.Context, params types.Params) ([]abci.ValidatorUpdate, error) {
	stock, err := k.ledger.stockSet(ctx)
	if err != nil {
		return nil, err
	}
	if len(stock) == 0 {
		return k.noBondedValidator(ctx)
	}
	current, err := k.ledger.current(ctx)
	if err != nil {
		return nil, err
	}
	held := map[string]bool{}
	for _, h := range current {
		held[string(h.Operator)] = true
	}
	byOp := map[string]member{}
	for _, m := range stock {
		byOp[string(m.operator)] = m
	}
	// Smallest first: an entrant that fits is admitted, and the exempt
	// entrant of a small set is the one with the least power.
	order := append([]member(nil), stock...)
	sort.SliceStable(order, func(i, j int) bool {
		if order[i].power != order[j].power {
			return order[i].power < order[j].power
		}
		return bytes.Compare(order[i].operator, order[j].operator) < 0
	})
	targets := make([]types.Target, len(order))
	for i, m := range order {
		targets[i] = types.Target{Profile: types.Profile{Operator: m.operator}, Kind: types.SeatKind_SEAT_KIND_STOCK}
	}
	res, err := types.ApplyChangeCap(types.CapInput{
		Current: current,
		Targets: targets,
		Cap:     params.MaxPowerChange,
		Seats:   uint32(len(targets)),
		Powers: func(ps []types.Profile) ([]types.SeatPower, error) {
			out := make([]types.SeatPower, len(ps))
			for i, p := range ps {
				out[i] = types.SeatPower{Power: byOp[string(p.Operator)].power}
			}
			return out, nil
		},
	})
	if err != nil {
		return nil, err
	}
	set := make([]member, 0, len(res.Seats))
	var admitted []string
	for _, s := range res.Seats {
		set = append(set, byOp[string(s.Profile.Operator)])
		if !held[string(s.Profile.Operator)] {
			admitted = append(admitted, s.Profile.Operator.String())
		}
	}
	if len(set) == 0 {
		return nil, nil
	}
	if res.Replaced && anySigned(current) {
		k.setReplaced(ctx, stepStock, operatorsOf(set))
	}
	if len(admitted) > 0 {
		deferred := make([]string, len(res.Deferred))
		for i, d := range res.Deferred {
			deferred[i] = d.String()
		}
		exempt := ""
		if res.Exempt != nil {
			exempt = res.Exempt.String()
		}
		ctx.EventManager().EmitEvent(sdk.NewEvent(
			types.EventTypeStockStep,
			sdk.NewAttribute(types.AttributeKeyAdmitted, strings.Join(admitted, ",")),
			sdk.NewAttribute(types.AttributeKeyExempt, exempt),
			sdk.NewAttribute(types.AttributeKeyDeferred, strings.Join(deferred, ",")),
			sdk.NewAttribute(types.AttributeKeyInShare, res.InShare.String()),
			sdk.NewAttribute(types.AttributeKeyOutShare, res.OutShare.String()),
			sdk.NewAttribute(types.AttributeKeyCapMet, fmt.Sprint(res.Met)),
			sdk.NewAttribute(types.AttributeKeyReplaced, fmt.Sprint(res.Replaced)),
		))
	}
	return k.ledger.apply(ctx, set, params.MaxPowerChange)
}

// ejectOnly is the step of a block whose full step failed: the validators
// x/staking has ended the signing duty of (gone, jailed, not bonded, power 0)
// leave CometBFT in this block, with their seats, and the others keep their
// powers, less what the share limit takes from the ones that have not signed
// since they entered (LimitUnwatched over the mirror's powers, S11 W3b-F1).
// It reads x/staking, the mirror, the unwatched set and the share limit,
// and the state only when it moves to stock mode and never as a condition of
// its write, so a fault anywhere else in the step cannot keep a jailed or
// exited validator signing. When no validator that has signed stays, x/staking's
// bonded set is written in full, as a stock chain writes it (S11 W3c2-F1;
// a held validator that has not signed stays only as part of that set), and
// the module moves to stock mode so that no later step writes the seats
// again (S11 W3d-F1, ejectOnlyToStock); when x/staking bonds no validator,
// every validator is removed (noBondedValidator). It does not record the
// block's votes: while the full step keeps failing, a validator that signs
// stays counted as unsigned.
func (k Keeper) ejectOnly(ctx sdk.Context) ([]abci.ValidatorUpdate, error) {
	type leaving struct {
		op     sdk.ValAddress
		reason string
	}
	var (
		gone        []leaving
		stay        []member
		signedHeld  bool
		signedStays bool
	)
	err := k.ledger.Mirror.Walk(ctx, nil, func(key []byte, cv types.ConsensusValidator) (bool, error) {
		op := sdk.ValAddress(append([]byte(nil), key...))
		var pk cmtprotocrypto.PublicKey
		if err := pk.Unmarshal(cv.PubKey); err != nil {
			return true, fmt.Errorf("mirror key of %s: %w", cv.OperatorAddress, err)
		}
		cons, err := consAddress(pk)
		if err != nil {
			return true, err
		}
		unwatched, err := k.ledger.Unwatched.Has(ctx, cons)
		if err != nil {
			return true, err
		}
		signedHeld = signedHeld || !unwatched
		reason, err := k.signingEnded(ctx, op)
		if err != nil {
			return true, err
		}
		if reason != "" {
			gone = append(gone, leaving{op, reason})
			return false, nil
		}
		signedStays = signedStays || !unwatched
		stay = append(stay, member{operator: op, pubKey: pk, power: cv.Power})
		return false, nil
	})
	if err != nil {
		return nil, err
	}
	if len(gone) == 0 {
		return nil, nil
	}
	if !signedStays {
		if stay, err = k.ledger.stockSet(ctx); err != nil {
			return nil, err
		}
		if len(stay) == 0 {
			return k.noBondedValidator(ctx)
		}
		if signedHeld {
			k.setReplaced(ctx, stepEjectOnly, operatorsOf(stay))
		}
	}
	for _, g := range gone {
		if err := k.eject(ctx, g.op, g.reason); err != nil {
			return nil, err
		}
	}
	if !signedStays {
		if err := k.ejectOnlyToStock(ctx); err != nil {
			return nil, err
		}
	}
	// apply removes the validators that are gone from the mirror and the
	// unwatched set, and limits the unwatched among the others.
	return k.ledger.apply(ctx, stay, k.shareLimit(ctx))
}

// ejectOnlyToStock is the move to stock mode of an eject-only step that
// writes x/staking's set in full (S11 W3d-F1), the end state the full step's
// fallback reaches: the seats are cleared, so the next full step does not
// write them again, and the mode becomes stock with the reason
// "no signed seat stays". The state is read only to keep its other fields;
// if it cannot be read (the full step may have failed on it), it is left as
// it is, and the cleared seats move the next full step that can read it to
// the stock set (seats below min_seats). A module already in stock mode
// keeps its reason.
func (k Keeper) ejectOnlyToStock(ctx sdk.Context) error {
	if err := k.Seats.Clear(ctx, nil); err != nil {
		return err
	}
	state, err := k.State.Get(ctx)
	if err != nil {
		ctx.Logger().Error("selection: state unreadable in the eject-only step; the seats are cleared and the mode is left to the next full step", "err", err)
		return nil
	}
	if state.Mode == types.Mode_MODE_STOCK {
		return nil
	}
	if err := k.toStock(ctx, &state, reasonNoSignedSeat); err != nil {
		return err
	}
	return k.State.Set(ctx, state)
}

// shareLimit is max_power_change, the most the validators that have not
// signed since they entered may hold; the default if the params cannot be
// read (a failed step may have failed on them).
func (k Keeper) shareLimit(ctx sdk.Context) math.LegacyDec {
	params, err := k.Params.Get(ctx)
	if err != nil {
		ctx.Logger().Error("selection: params unreadable; the default share limit applies", "err", err)
		return types.DefaultMaxPowerChange()
	}
	return params.MaxPowerChange
}

// noBondedValidator is the step of a block in which x/staking bonds no
// validator at all (S11 W3b-F2). x/selection does as x/staking does on a
// stock chain: it removes every validator CometBFT holds, CometBFT refuses
// the empty set, and the chain stops at this block, as it did before
// v0.12.0. Keeping the set would leave validators with no stake signing.
func (k Keeper) noBondedValidator(ctx sdk.Context) ([]abci.ValidatorUpdate, error) {
	var removed []string
	if err := k.ledger.Mirror.Walk(ctx, nil, func(_ []byte, cv types.ConsensusValidator) (bool, error) {
		removed = append(removed, cv.OperatorAddress)
		return false, nil
	}); err != nil {
		return nil, err
	}
	if err := k.Seats.Clear(ctx, nil); err != nil {
		return nil, err
	}
	ctx.Logger().Error("selection: x/staking bonds no validator; every validator CometBFT holds is removed and the chain stops here, as on a stock chain",
		"removed", strings.Join(removed, ","))
	ctx.EventManager().EmitEvent(sdk.NewEvent(
		types.EventTypeNoBondedValidator,
		sdk.NewAttribute(types.AttributeKeyRemoved, strings.Join(removed, ",")),
	))
	return k.ledger.removeAll(ctx)
}

// signingEnded is why x/staking has ended a validator's signing duty, or ""
// if it has not: gone or not bonded (an exit at T0 unbonds it in x/staking's
// EndBlock, which runs before this one), jailed, or a power of 0.
func (k Keeper) signingEnded(ctx context.Context, op sdk.ValAddress) (string, error) {
	v, err := k.staking.GetValidator(ctx, op)
	if errors.Is(err, stakingtypes.ErrNoValidatorFound) {
		return types.ReasonNotBonded, nil
	}
	if err != nil {
		return "", err
	}
	switch {
	case v.IsJailed():
		return types.ReasonJailed, nil
	case !v.IsBonded(), v.GetConsensusPower(k.staking.PowerReduction(ctx)) <= 0:
		return types.ReasonNotBonded, nil
	}
	return "", nil
}

// toStock switches to stock mode: the seats are cleared and the reason kept.
// The set CometBFT holds is not touched here; the stock step moves it.
func (k Keeper) toStock(ctx sdk.Context, state *types.State, reason string) error {
	if err := k.Seats.Clear(ctx, nil); err != nil {
		return err
	}
	wasSelected := state.Mode == types.Mode_MODE_SELECTED
	state.Mode, state.ModeReason = types.Mode_MODE_STOCK, reason
	if wasSelected {
		ctx.Logger().Info("selection: moving to the stock set under the change cap", "reason", reason)
	}
	ctx.EventManager().EmitEvent(sdk.NewEvent(
		types.EventTypeFallback,
		sdk.NewAttribute(types.AttributeKeyReason, reason),
	))
	return nil
}

// refresh recomputes every seat from live state (S11 design R4): a seat whose
// validator x/staking has jailed or no longer bonds, or whose power is 0, is
// ejected; the others get their VP and power. If the seats left are fewer
// than min_seats, or no seat left has signed while a seat that has signed was
// held or a seat was ejected, the module moves to the stock set from this
// block on: its stock step then writes x/staking's set in full, as the
// eject-only step would (S11 W3c2-F1). The second case keeps a set none of
// which has signed yet, right after a rotation seated its targets in full,
// from losing a validator x/staking still bonds (S11 W3d-F1).
func (k Keeper) refresh(ctx sdk.Context, params types.Params, state *types.State) ([]member, error) {
	e, err := k.loadEnv(ctx)
	if err != nil {
		return nil, err
	}
	held, err := k.ledger.current(ctx)
	if err != nil {
		return nil, err
	}
	signed := map[string]bool{}
	for _, h := range held {
		if h.Watched {
			signed[string(h.Operator)] = true
		}
	}
	var seats []types.Seat
	if err := k.Seats.Walk(ctx, nil, func(_ []byte, s types.Seat) (bool, error) {
		seats = append(seats, s)
		return false, nil
	}); err != nil {
		return nil, err
	}

	var (
		live       []types.Seat
		profiles   []types.Profile
		signedSeat bool
		ejected    bool
	)
	for _, s := range seats {
		op, err := sdk.ValAddressFromBech32(s.OperatorAddress)
		if err != nil {
			return nil, err
		}
		signedSeat = signedSeat || signed[string(op)]
		p, reason, _, err := k.profile(ctx, e, op)
		if err != nil {
			return nil, err
		}
		if reason != "" {
			if err := k.eject(ctx, op, reason); err != nil {
				return nil, err
			}
			ejected = true
			continue
		}
		live = append(live, s)
		profiles = append(profiles, p)
	}
	powers, err := types.SeatPowers(profiles, e.entityCap, e.powerReduction)
	if err != nil {
		return nil, err
	}

	var set []member
	for i, s := range live {
		op := profiles[i].Operator
		if powers[i].Power <= 0 {
			if err := k.eject(ctx, op, zeroReason(profiles[i])); err != nil {
				return nil, err
			}
			ejected = true
			continue
		}
		if !s.Vp.Equal(powers[i].VP) {
			s.Vp = powers[i].VP
			if err := k.Seats.Set(ctx, op, s); err != nil {
				return nil, err
			}
		}
		m, err := k.ledger.memberOf(ctx, op, powers[i].Power)
		if err != nil {
			return nil, err
		}
		set = append(set, m)
	}

	if len(set) == 0 || uint32(len(set)) < params.MinSeats {
		ctx.Logger().Info("selection: seats below min_seats", "seats", len(set), "min_seats", params.MinSeats)
		if err := k.toStock(ctx, state, reasonBelowMinSeats); err != nil {
			return nil, err
		}
		return nil, nil
	}
	if signedSeat || ejected {
		signedLeft := false
		for _, m := range set {
			signedLeft = signedLeft || signed[string(m.operator)]
		}
		if !signedLeft {
			ctx.Logger().Info("selection: no seat that has signed stays", "seats", len(set))
			if err := k.toStock(ctx, state, reasonNoSignedSeat); err != nil {
				return nil, err
			}
			return nil, nil
		}
	}
	return set, nil
}

// The step whose targets are seated in full, in selection_set_replaced.
const (
	stepRotation  = "rotation"
	stepStock     = "stock step"
	stepEjectOnly = "eject-only"
)

// setReplaced reports a step that seated its targets in full because no
// validator that has signed could stay (none is a target, none can keep
// signing); none of the new set has signed yet (S11 W3b-F3, W3c2-F1,
// W3d-F2).
func (k Keeper) setReplaced(ctx sdk.Context, step string, seats []string) {
	ctx.Logger().Error("selection: no validator that has signed can stay; the step seated its targets in full, and none of them has signed yet",
		"step", step, "seats", strings.Join(seats, ","))
	ctx.EventManager().EmitEvent(sdk.NewEvent(
		types.EventTypeSetReplaced,
		sdk.NewAttribute(types.AttributeKeyStep, step),
		sdk.NewAttribute(types.AttributeKeySeats, strings.Join(seats, ",")),
	))
}

// anySigned says whether a validator CometBFT holds has signed.
func anySigned(held []types.Held) bool {
	for _, h := range held {
		if h.Watched {
			return true
		}
	}
	return false
}

// operatorsOf is the operator addresses of a set.
func operatorsOf(set []member) []string {
	out := make([]string, len(set))
	for i, m := range set {
		out[i] = m.operator.String()
	}
	return out
}

// eject removes a seat at once.
func (k Keeper) eject(ctx sdk.Context, op sdk.ValAddress, reason string) error {
	if err := k.Seats.Remove(ctx, op); err != nil {
		return err
	}
	ctx.EventManager().EmitEvent(sdk.NewEvent(
		types.EventTypeSeatEjected,
		sdk.NewAttribute(types.AttributeKeyValidator, op.String()),
		sdk.NewAttribute(types.AttributeKeyReason, reason),
	))
	return nil
}
