package keeper

import (
	"context"
	"errors"
	"strconv"
	"time"

	"cosmossdk.io/collections"
	"cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"
	stakingtypes "github.com/cosmos/cosmos-sdk/x/staking/types"

	"github.com/saicon-network/saicon/chain/x/participation/types"
	vrtypes "github.com/saicon-network/saicon/chain/x/validatorregistry/types"
)

// decayEP applies multiplicative EP decay over `idle` epochs:
//
//	EP_new = floor( EP * (1 - epDecay)^idle ), but never below 1.
//
// It is a no-op (returns ep unchanged) when decay is disabled (epDecay == 0),
// there are no idle epochs (idle <= 0), or EP is already at/below the floor of 1
// — including the grace state EP == 0, which must stay 0 until the validator
// first earns. Decay only ever applies to validators that have positive EP.
func decayEP(ep math.Int, idle int64, epDecay math.LegacyDec) math.Int {
	one := math.OneInt()
	if ep.LTE(one) || idle <= 0 || epDecay.IsNil() || epDecay.IsZero() {
		return ep
	}
	factor := math.LegacyOneDec().Sub(epDecay).Power(uint64(idle))
	res := math.LegacyNewDecFromInt(ep).Mul(factor).TruncateInt()
	if res.LT(one) {
		return one
	}
	return res
}

// epochInput is one scored validator's measurements for the epoch, gathered for
// the whole set before anything is written: the outage rule reads every
// validator's uptime before any WARP moves.
type epochInput struct {
	addr     sdk.ValAddress
	signed   uint64
	missed   uint64
	uptime   math.LegacyDec
	proposed uint64
	turns    math.LegacyDec
	govVoted uint64
	// reentered: missing from a commit of the epoch after its first one.
	reentered bool
	// missing: fewer uptime observations than types.MinUptimeObservations.
	missing bool
}

// ComputeEpoch computes a per-validator Participation Score (PS) snapshot and
// accumulates Empirical Points (EP) for every bonded (active) validator at the
// close of the given epoch. It is invoked from the module EndBlocker on a
// block-based epoch boundary (Decision D1 — no time-based x/epochs).
//
// PS v2 (S11, ADR-0009 §1 and "Implementation (S11)") is
//
//	PS = 0.50·Uptime + 0.35·BlockQuality + 0.15·Governance      each 0-100
//
// over the signals with input, the weights renormalised over them
// (types.WeighSignals):
//
//   - Uptime = 100 × signed / (signed + missed), from the per-epoch counters
//     RecordEpochVotes keeps in BeginBlock;
//   - BlockQuality = min(100, 100 × proposed / (expected − 2.125)): the blocks
//     whose header named the validator, against the sum of its voting-power
//     share over the epoch's commits less the shortfall proposer selection
//     gives an honest validator (types.BlockQualitySignal); no input below
//     block_quality_min_expected turns, nor for a validator missing from a
//     commit of the epoch after its first one (it left the set and entered it
//     again, which restarts its proposer priority);
//   - Governance = the share of the proposals whose voting period overlapped
//     the epoch that the operator account had voted on by its end, a vote on a
//     proposal still open counting only while x/gov holds it; no input when no
//     proposal did (gov.go).
//
// A validator with enough uptime observations that signed none of the epoch's
// blocks scores PS 0 on uptime alone: block quality and governance are
// dropped.
//
// computed_score is PS / 100, on the 0-1 scale it has always had. EP, the
// delegation router and the stake queue read it; WARP reads the PS.
//
// Two rules decide whether a scored validator's WARP moves (ADR-0009 §3):
//
//   - Outage (ruling 4): among the scored validators with enough uptime
//     observations, if the share of their consensus power held by those whose
//     uptime is below outage_uptime_floor exceeds outage_share_threshold, the
//     epoch is an outage. A validator's power is its summed share of the commit power over
//     the epoch's blocks (its expected proposer turns). participation_outage is
//     emitted, every snapshot carries outage = true and no scored validator's
//     WARP moves, in either direction. Snapshots and EP are written as in any
//     epoch. The recovery of a validator outside the consensus set (below)
//     reads no measurement and is not held.
//   - Missing telemetry (ruling 5): a scored validator with fewer uptime
//     observations than types.MinUptimeObservations (a tenth of the most any
//     scored validator had, at least one) has no evidence for the epoch:
//     usually it was in no commit the chain saw, or it entered the set in the
//     epoch's last blocks. The first epoch of such a run is no evidence: no
//     PS, WARP unchanged, nothing earned, and the epoch itself not decayed.
//     The next one in the run scores 0 on telemetry alone if the validator
//     signed none of the epoch's blocks; one in which it signed any is graced
//     again, since its few observations are not silence. "In the run" means
//     the validator's
//     snapshot of the previous epoch has telemetry_missing and that epoch was
//     the validator's last close (its EP last_epoch_update); a validator not
//     scored then starts a new run.
//
// A validator that is not ACTIVE (V-7) gets no snapshot and is not stepped, so
// its WARP is frozen until it is ACTIVE again (R5). A bonded, ACTIVE validator
// outside the consensus set is not scored either (no snapshot, no EP change),
// and after the scored validators its WARP takes one recovery step toward
// warp_initial if it is below warp_threshold, and is frozen otherwise
// (recoverWarp; ADR-0009 Implementation (S11), "Recovery outside the consensus
// set"). WARP never gets in EP's way: if the WARP parameters do not validate,
// or one validator's stored WARP is unreadable, that WARP is left as it was,
// stepped or recovered by nothing, and logged, and the snapshot and EP are
// written as before. PS v2 parameters that do not validate turn the outage
// rule off and drop block quality, logged.
//
// EP accumulation (§5.1.1, parameter-driven via ep_decay; see decayEP):
//   - first time we see the validator: initialize EP=0, LastEpochUpdate=epochID
//     (grace — no increment, no decay on the first observed epoch);
//   - score > 0: decay the idle gap since the last update, then EP += 1;
//   - score == 0: decay across the gap including this epoch;
//   - telemetry grace: decay the idle gap before this epoch, as the next
//     scored epoch would, and nothing else: no increment, and this epoch is
//     neither decayed nor charged later; LastEpochUpdate=epochID.
//
// After all validators are processed, the per-epoch counters are reset and the
// epoch's governance record is rolled over to the next epoch, even when the
// epoch failed part-way, so a partial epoch never leaks into the next.
func (k Keeper) ComputeEpoch(ctx context.Context, epochID uint64) error {
	sdkCtx := sdk.UnwrapSDKContext(ctx)
	computedAt := sdkCtx.BlockTime()
	logger := sdkCtx.Logger()

	defer func() {
		if rerr := k.ResetEpochCounters(ctx); rerr != nil {
			logger.Error("participation: reset epoch counters failed", "epoch_id", epochID, "err", rerr)
		}
		if rerr := k.rollGovEpoch(ctx); rerr != nil {
			logger.Error("participation: roll of the governance record failed", "epoch_id", epochID, "err", rerr)
		}
	}()

	params, perr := k.Params.Get(ctx)
	if perr != nil {
		return perr
	}
	warpOn := true
	if werr := params.Warp().Validate(); werr != nil {
		warpOn = false
		logger.Error("participation: WARP parameters invalid; WARP not stepped or recovered this epoch",
			"epoch_id", epochID, "err", werr)
	}
	psOn := true
	if verr := params.ValidatePSv2(); verr != nil {
		psOn = false
		logger.Error("participation: PS v2 parameters invalid; no outage rule and no block quality this epoch",
			"epoch_id", epochID, "err", verr)
	}

	gov, err := k.epochGovProposals(ctx)
	if err != nil {
		return err
	}

	inputs, unseated, err := k.epochInputs(ctx, gov)
	if err != nil {
		return err
	}

	var most uint64
	for _, in := range inputs {
		most = max(most, in.signed+in.missed)
	}
	minObs := types.MinUptimeObservations(most)
	for i := range inputs {
		inputs[i].missing = inputs[i].signed+inputs[i].missed < minObs
	}

	outage := false
	if psOn {
		// Only the scored validators enter the rule (inputs holds exactly
		// them), and of those only the ones with enough uptime observations;
		// each weighs its power over the epoch's commits.
		var below, counted uint64
		belowPower, countedPower := math.LegacyZeroDec(), math.LegacyZeroDec()
		for _, in := range inputs {
			if in.missing {
				continue
			}
			counted++
			countedPower = countedPower.Add(in.turns)
			if in.uptime.LT(params.OutageUptimeFloor) {
				below++
				belowPower = belowPower.Add(in.turns)
			}
		}
		outage = types.IsOutage(belowPower, countedPower, params.OutageShareThreshold)
		if outage {
			sdkCtx.EventManager().EmitEvent(sdk.NewEvent(
				types.EventTypeOutage,
				sdk.NewAttribute(types.AttributeKeyEpochID, strconv.FormatUint(epochID, 10)),
				sdk.NewAttribute(types.AttributeKeyValidatorsBelow, strconv.FormatUint(below, 10)),
				sdk.NewAttribute(types.AttributeKeyValidatorsCounted, strconv.FormatUint(counted, 10)),
				sdk.NewAttribute(types.AttributeKeyPowerBelow, belowPower.String()),
				sdk.NewAttribute(types.AttributeKeyPowerCounted, countedPower.String()),
				sdk.NewAttribute(types.AttributeKeyOutageShare, types.OutageShare(belowPower, countedPower).String()),
				sdk.NewAttribute(types.AttributeKeyUptimeFloor, params.OutageUptimeFloor.String()),
				sdk.NewAttribute(types.AttributeKeyShareThreshold, params.OutageShareThreshold.String()),
			))
			logger.Info("participation: network-wide outage; no scored validator's WARP moves this epoch",
				"epoch_id", epochID, "power_below", belowPower.String(), "power_counted", countedPower.String())
		}
	}

	for _, in := range inputs {
		if err := k.scoreValidator(ctx, epochID, in, uint64(len(gov.ids)), outage, psOn, warpOn, params, computedAt); err != nil {
			return err
		}
	}
	// The WARP parameters were found invalid and logged above: no recovery.
	if warpOn {
		for _, v := range unseated {
			k.recoverWarp(ctx, epochID, v, params)
		}
	}
	return nil
}

// epochInputs reads the measurements of every scored validator, in the bonded
// set's power order, and lists the bonded, ACTIVE validators it skips because
// they are outside the consensus set (unseated), in the same order.
func (k Keeper) epochInputs(ctx context.Context, gov govEpoch) ([]epochInput, []sdk.ValAddress, error) {
	var (
		inputs   []epochInput
		unseated []sdk.ValAddress
		iterErr  error
	)
	err := k.stakingKeeper.IterateBondedValidatorsByPower(ctx, func(_ int64, v stakingtypes.ValidatorI) bool {
		valAddr, e := sdk.ValAddressFromBech32(v.GetOperator())
		if e != nil {
			iterErr = e
			return true
		}

		// V-7: PS/EP are computed only for SAICON-active validators. A bonded
		// validator whose SAICON status is not ACTIVE (e.g. quarantined — quarantine
		// does not unbond in staking) is skipped: no snapshot, no EP change. This is
		// consistent with lazy EP decay — the idle gap is charged when (if) the
		// validator returns to ACTIVE.
		status, found, e := k.validatorregistryKeeper.GetValidatorStatus(ctx, valAddr)
		if e != nil {
			iterErr = e
			return true
		}
		if !found || status != vrtypes.Status_STATUS_ACTIVE {
			return false
		}
		// S11: a bonded validator outside the consensus set signs nothing; it
		// is not scored, like a non-ACTIVE one: no snapshot, and its idle
		// epochs decay EP when it is next scored (below). Read as no votes,
		// its WARP would drift to 100 (full uptime) or to 0 (missing
		// telemetry), and either breaks the selection's pool. Its WARP is
		// frozen at or above warp_threshold; below it, ComputeEpoch takes one
		// recovery step toward warp_initial (recoverWarp), so a validator the
		// pool left out for a low WARP can return to it.
		if k.consensusSet != nil {
			in, e := k.consensusSet.InConsensusSet(ctx, valAddr)
			if e != nil {
				iterErr = e
				return true
			}
			if !in {
				unseated = append(unseated, valAddr)
				return false
			}
		}

		in := epochInput{addr: valAddr}
		in.uptime, in.signed, in.missed, e = k.epochUptime(ctx, valAddr)
		if e != nil {
			iterErr = e
			return true
		}
		if in.proposed, e = getOr(ctx, k.EpochBlocksProposed, valAddr.Bytes(), 0); e != nil {
			iterErr = e
			return true
		}
		if in.turns, e = getOr(ctx, k.EpochProposerTurns, valAddr.Bytes(), math.LegacyZeroDec()); e != nil {
			iterErr = e
			return true
		}
		if in.govVoted, e = k.govVoted(ctx, gov, valAddr); e != nil {
			iterErr = e
			return true
		}
		if in.reentered, e = k.reenteredSet(ctx, valAddr, in.signed+in.missed); e != nil {
			iterErr = e
			return true
		}
		inputs = append(inputs, in)
		return false
	})
	if err != nil {
		return nil, nil, err
	}
	return inputs, unseated, iterErr
}

// reenteredSet reports whether the validator was missing from a commit of the
// epoch after its first one: from the block of its first commit to the close,
// every block carried a commit, so a validator in all of them has as many
// observations as blocks. One with fewer left the CometBFT set and, being
// scored at the close, entered it again (S11 review). A first commit recorded
// before the close's height, or none, says nothing.
func (k Keeper) reenteredSet(ctx context.Context, valAddr sdk.ValAddress, observations uint64) (bool, error) {
	first, err := k.EpochFirstCommit.Get(ctx, valAddr.Bytes())
	if errors.Is(err, collections.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	h := uint64(sdk.UnwrapSDKContext(ctx).BlockHeight())
	if first == 0 || first > h {
		return false, nil
	}
	return observations < h-first+1, nil
}

// getOr reads m[key], or def when it is absent.
func getOr[V any](ctx context.Context, m collections.Map[[]byte, V], key []byte, def V) (V, error) {
	v, err := m.Get(ctx, key)
	if errors.Is(err, collections.ErrNotFound) {
		return def, nil
	}
	return v, err
}

// scoreValidator writes one validator's snapshot, EP and WARP for the epoch.
func (k Keeper) scoreValidator(
	ctx context.Context, epochID uint64, in epochInput, govProposals uint64,
	outage, psOn, warpOn bool, params types.Params, computedAt time.Time,
) error {
	sdkCtx := sdk.UnwrapSDKContext(ctx)
	logger := sdkCtx.Logger()
	valAddr := in.addr

	missing := in.missing
	grace := false
	var (
		sig types.Signals
		w   = types.ZeroWeights()
		ps  *math.LegacyDec
	)
	if missing {
		consecutive := false
		if epochID > 0 {
			prev, found, err := k.GetSnapshot(ctx, epochID-1, valAddr)
			if err != nil {
				return err
			}
			if found && prev.TelemetryMissing {
				// The snapshot continues the run only if it is the validator's
				// last close: once epoch_length_blocks grows, epoch ids are
				// reused, and the snapshot under epochID-1 can be an old one.
				// LastEpochUpdate is written at every close that scores the
				// validator, and only there.
				ep, epFound, err := k.GetEP(ctx, valAddr)
				if err != nil {
					return err
				}
				consecutive = epFound && ep.LastEpochUpdate == epochID-1
			}
		}
		if consecutive && in.signed == 0 {
			// Silence must not be cheaper than reporting: the epoch scores 0 on
			// telemetry alone. A short epoch in which the validator signed any
			// block, even one, is not silence, and is graced again (S11
			// review, W2c-F2).
			zero := math.LegacyZeroDec()
			sig.Uptime = &zero
			w.WeightUptime = math.LegacyOneDec()
			p := math.LegacyZeroDec()
			ps = &p
		} else {
			grace = true
		}
	} else if in.signed == 0 {
		// In the commits but signed none of them: the validator took no part
		// in consensus, and a vote or a turn it was not given must not lift
		// that. PS 0 on uptime alone; block quality and governance are dropped.
		zero := math.LegacyZeroDec()
		sig.Uptime = &zero
		w.WeightUptime = math.LegacyOneDec()
		p := math.LegacyZeroDec()
		ps = &p
	} else {
		u := types.UptimeSignal(in.uptime)
		sig.Uptime = &u
		if psOn && !in.reentered {
			sig.BlockQuality = types.BlockQualitySignal(in.proposed, in.turns, params.BlockQualityMinExpected)
		}
		sig.Governance = types.GovernanceSignal(in.govVoted, govProposals)
		weighted, ok := types.WeighSignals(sig)
		if ok {
			w = weighted
			p := weighted.PS
			ps = &p
		}
	}

	score := math.LegacyZeroDec()
	if ps != nil {
		score = types.ComputedScore(*ps)
	}

	turns := in.turns
	wu, wb, wg := w.WeightUptime, w.WeightBlockQuality, w.WeightGovernance
	snap := types.ParticipationScoreSnapshot{
		ValidatorAddress:      valAddr.String(),
		EpochId:               epochID,
		BlocksSigned:          in.signed,
		BlocksMissed:          in.missed,
		VotesParticipated:     in.signed,
		UptimeFraction:        in.uptime,
		ComputedScore:         score,
		ComputedAt:            computedAt,
		PsVersion:             types.PSVersion,
		UptimeSignal:          sig.Uptime,
		BlockQualitySignal:    sig.BlockQuality,
		GovernanceSignal:      sig.Governance,
		WeightUptime:          &wu,
		WeightBlockQuality:    &wb,
		WeightGovernance:      &wg,
		Ps:                    ps,
		Outage:                outage,
		TelemetryMissing:      missing,
		TelemetryGrace:        grace,
		BlocksProposed:        in.proposed,
		ProposerTurnsExpected: &turns,
		GovProposals:          govProposals,
		GovProposalsVoted:     in.govVoted,
		ReenteredSet:          in.reentered,
	}

	held := ""
	switch {
	case outage:
		held = types.WarpHeldReasonOutage
	case grace:
		held = types.WarpHeldReasonTelemetryGrace
	}
	var warp *warpUpdate
	if warpOn {
		if held == "" && ps != nil {
			u, e := k.nextWarp(ctx, valAddr, *ps, params)
			if e != nil {
				logger.Error("participation: WARP not stepped for a validator",
					"validator", valAddr.String(), "epoch_id", epochID, "err", e)
			} else {
				warp = &u
				after := u.after
				snap.Warp = &after
			}
		} else {
			stored, found, e := k.GetWarp(ctx, valAddr)
			switch {
			case e != nil:
				logger.Error("participation: stored WARP not readable for a held epoch",
					"validator", valAddr.String(), "epoch_id", epochID, "err", e)
			case found && types.ValidateWarpValue(stored.Value) == nil:
				v := stored.Value
				snap.Warp = &v
			}
		}
	}

	if err := k.SetSnapshot(ctx, epochID, valAddr, snap); err != nil {
		return err
	}

	// EP accumulation (§5.1.1) — param-driven decay via decayEP.
	epState, found, err := k.GetEP(ctx, valAddr)
	if err != nil {
		return err
	}
	switch {
	case !found:
		epState = types.EmpiricalPointsState{ValidatorAddress: valAddr.String(), AccumulatedEp: math.ZeroInt(), LastEpochUpdate: epochID}
	case grace:
		// No evidence for this epoch: nothing earned, and the epoch is neither
		// decayed nor charged later as an idle one. The idle epochs before it
		// are decayed, as the next scored epoch would have decayed them, so a
		// graced return does not erase the gap (S11 review, W2c-F5).
		cur := epState.AccumulatedEp
		if cur.IsNil() {
			cur = math.ZeroInt()
		}
		idle := int64(epochID) - int64(epState.LastEpochUpdate)
		epState.AccumulatedEp = decayEP(cur, idle-1, params.EpDecay)
		epState.LastEpochUpdate = epochID
	default:
		cur := epState.AccumulatedEp
		if cur.IsNil() {
			cur = math.ZeroInt()
		}
		idle := int64(epochID) - int64(epState.LastEpochUpdate)
		if idle < 0 {
			idle = 0 // replay guard: epochID < LastEpochUpdate; decayEP no-ops on idle<=0
		}
		if score.IsPositive() {
			// Decay the idle gap (epochs strictly before this one), then earn.
			cur = decayEP(cur, idle-1, params.EpDecay)
			cur = cur.Add(math.OneInt())
		} else {
			// This epoch is idle too — decay across the whole gap incl. now.
			cur = decayEP(cur, idle, params.EpDecay)
		}
		epState.AccumulatedEp = cur
		epState.LastEpochUpdate = epochID
	}
	if err := k.SetEP(ctx, valAddr, epState); err != nil {
		return err
	}

	sdkCtx.EventManager().EmitEvent(sdk.NewEvent(
		types.EventTypeScoreComputed,
		sdk.NewAttribute(types.AttributeKeyValidator, valAddr.String()),
		sdk.NewAttribute(types.AttributeKeyEpochID, strconv.FormatUint(epochID, 10)),
		sdk.NewAttribute(types.AttributeKeyBlocksSigned, strconv.FormatUint(in.signed, 10)),
		sdk.NewAttribute(types.AttributeKeyBlocksMissed, strconv.FormatUint(in.missed, 10)),
		sdk.NewAttribute(types.AttributeKeyUptime, in.uptime.String()),
		sdk.NewAttribute(types.AttributeKeyScore, score.String()),
		sdk.NewAttribute(types.AttributeKeyEPAfter, epState.AccumulatedEp.String()),
		sdk.NewAttribute(types.AttributeKeyPS, decString(ps)),
		sdk.NewAttribute(types.AttributeKeyUptimeSignal, decString(sig.Uptime)),
		sdk.NewAttribute(types.AttributeKeyBlockQualitySignal, decString(sig.BlockQuality)),
		sdk.NewAttribute(types.AttributeKeyGovernanceSignal, decString(sig.Governance)),
		sdk.NewAttribute(types.AttributeKeyOutage, strconv.FormatBool(outage)),
		sdk.NewAttribute(types.AttributeKeyTelemetryGrace, strconv.FormatBool(grace)),
	))

	if warp != nil {
		return k.storeWarp(ctx, valAddr, epochID, *warp, params.WarpThreshold)
	}
	if held != "" && warpOn {
		sdkCtx.EventManager().EmitEvent(sdk.NewEvent(
			types.EventTypeWarpHeld,
			sdk.NewAttribute(types.AttributeKeyValidator, valAddr.String()),
			sdk.NewAttribute(types.AttributeKeyEpochID, strconv.FormatUint(epochID, 10)),
			sdk.NewAttribute(types.AttributeKeyReason, held),
			sdk.NewAttribute(types.AttributeKeyWarp, decString(snap.Warp)),
		))
	}
	return nil
}

// decString renders an optional value for an event attribute: empty when absent.
func decString(d *math.LegacyDec) string {
	if d == nil {
		return ""
	}
	return d.String()
}
