package keeper

import (
	"context"
	"fmt"

	"cosmossdk.io/collections"
	"cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/saicon-network/saicon/chain/x/participation/types"
	vrtypes "github.com/saicon-network/saicon/chain/x/validatorregistry/types"
)

// PSActiveOnlyInvariant implements invariant V-7
// (chain/docs/validators/README.md §8): a Participation Score snapshot for the
// given epoch may exist ONLY for a validator whose SAICON status is ACTIVE.
//
// ComputeEpoch enforces this by construction — it skips any bonded validator
// whose status is not ACTIVE (e.g. quarantined). This invariant is fail-loud
// defense-in-depth: if a snapshot for a non-active validator ever appears in the
// just-computed epoch, the participation EndBlocker panics rather than letting
// the bad state persist. (Operational ComputeEpoch errors remain swallowed to
// avoid halting on a transient failure; an invariant BREACH is different — it is
// a correctness violation and halts, mirroring V-1/V-2/V-3.)
//
// Returns (message, broken). broken == true indicates a violation.
func (k Keeper) PSActiveOnlyInvariant(ctx context.Context, epochID uint64) (string, bool) {
	var (
		broken bool
		count  int
		detail string
	)

	rng := collections.NewPrefixedPairRange[uint64, []byte](epochID)
	err := k.ParticipationScore.Walk(ctx, rng, func(key collections.Pair[uint64, []byte], _ types.ParticipationScoreSnapshot) (bool, error) {
		valAddr := sdk.ValAddress(key.K2())
		status, found, e := k.validatorregistryKeeper.GetValidatorStatus(ctx, valAddr)
		if e != nil {
			return false, e
		}
		if !found || status != vrtypes.Status_STATUS_ACTIVE {
			broken = true
			count++
			detail += fmt.Sprintf("  validator %s has a PS snapshot in epoch %d but is not ACTIVE\n", valAddr.String(), epochID)
		}
		return false, nil
	})
	if err != nil {
		return fmt.Sprintf("participation V-7 invariant: iteration error: %v", err), true
	}
	if broken {
		return fmt.Sprintf("participation V-7 invariant broken: %d non-active validator(s) with a PS snapshot in epoch %d\n%s", count, epochID, detail), true
	}
	return "participation V-7 invariant: all epoch PS snapshots belong to active validators", false
}

// psTolerance bounds the rounding between a PS and the sum of its reported
// weights times its signals: each reported weight is rounded to 18 decimals.
var psTolerance = math.LegacyNewDecWithPrec(1, 15)

// PSv2Invariant implements invariant V-16b, V-16's sibling for Participation
// Score v2 (S11): every snapshot of the epoch just closed is a PS v2 snapshot
// whose fields agree with each other and with WARP.
//
//   - ps_version is 2; each signal, and the PS, when set, lies in [0, 100];
//   - the three weights are set and in [0, 1], and a weight is positive exactly
//     when its signal has input; when there is a PS they sum to 1, and the PS
//     is their weighted sum of the signals (a PS of 0 is always accepted: that
//     is what ZeroReputation leaves);
//   - there is a PS exactly when the epoch was not telemetry grace, and
//     computed_score is PS / 100, or 0 without a PS;
//   - telemetry grace implies missing telemetry, and telemetry is missing
//     exactly when the snapshot has fewer uptime observations than
//     types.MinUptimeObservations of the most any snapshot of the epoch has;
//     missing telemetry is scored (not graced) only when no block was signed;
//     an uptime signal without missing telemetry is uptime_fraction × 100;
//   - a snapshot without missing telemetry and no block signed has PS 0, and
//     no block quality or governance input;
//   - block quality, when set, is types.BlockQualitySignal of its counts, with
//     expected at least the floor's lower bound, and a snapshot that re-entered
//     the set has none; governance, when set, is 100 × voted / proposals, with
//     voted <= proposals;
//   - the outage flag is the same on every snapshot of the epoch;
//   - a held WARP (outage or grace) did not move in this epoch, and a stepped
//     one reached the stored row in this epoch: the row is at this epoch with
//     the snapshot's value, or at a later one (it has been scored since).
//
// Checked at every epoch close and logged, never halted, like V-16. The check
// is meant for the epoch just closed: ZeroReputation and the recovery of a
// validator outside the consensus set (recoverWarp) move a row's value and
// keep its last_epoch, so for an older epoch the row can be at that epoch with
// a value other than the snapshot's. After epoch_length_blocks grows, the
// epoch just closed can reuse an older id and hold such a snapshot, of a
// validator unseated and recovered since; the check then logs a false breach,
// like the other false breaches of a reused id (ADR-0009, Implementation
// (S11), V-16b).
func (k Keeper) PSv2Invariant(ctx context.Context, epochID uint64) (string, bool) {
	var (
		count  int
		detail string
		outage *bool
	)
	breach := func(format string, args ...any) {
		count++
		detail += "  " + fmt.Sprintf(format, args...) + "\n"
	}
	inRange := func(v *math.LegacyDec, hi math.LegacyDec) bool {
		return v == nil || (!v.IsNil() && !v.IsNegative() && v.LTE(hi))
	}
	one, hundred := math.LegacyOneDec(), types.WarpScale()

	// The snapshots of an epoch are exactly the validators it scored, so the
	// most observations among them is the one the close measured against.
	var most uint64
	err := k.ParticipationScore.Walk(ctx, collections.NewPrefixedPairRange[uint64, []byte](epochID),
		func(_ collections.Pair[uint64, []byte], s types.ParticipationScoreSnapshot) (bool, error) {
			most = max(most, s.BlocksSigned+s.BlocksMissed)
			return false, nil
		})
	if err != nil {
		return fmt.Sprintf("participation V-16b invariant: iteration error: %v", err), true
	}
	minObs := types.MinUptimeObservations(most)

	rng := collections.NewPrefixedPairRange[uint64, []byte](epochID)
	err = k.ParticipationScore.Walk(ctx, rng, func(key collections.Pair[uint64, []byte], s types.ParticipationScoreSnapshot) (bool, error) {
		val := sdk.ValAddress(key.K2())
		if s.PsVersion != types.PSVersion {
			breach("%s: ps_version %d, want %d", val, s.PsVersion, types.PSVersion)
			return false, nil
		}
		if outage == nil {
			o := s.Outage
			outage = &o
		} else if *outage != s.Outage {
			breach("%s: outage %t differs from the epoch's other snapshots", val, s.Outage)
		}
		for _, f := range []struct {
			name string
			v    *math.LegacyDec
		}{{"uptime_signal", s.UptimeSignal}, {"block_quality_signal", s.BlockQualitySignal}, {"governance_signal", s.GovernanceSignal}, {"ps", s.Ps}} {
			if !inRange(f.v, hundred) {
				breach("%s: %s %s is outside [0, 100]", val, f.name, f.v)
			}
		}
		weights := []struct {
			name   string
			w      *math.LegacyDec
			signal *math.LegacyDec
		}{{"uptime", s.WeightUptime, s.UptimeSignal}, {"block_quality", s.WeightBlockQuality, s.BlockQualitySignal}, {"governance", s.WeightGovernance, s.GovernanceSignal}}
		wsum, weighted, weightsOK := math.LegacyZeroDec(), math.LegacyZeroDec(), true
		for _, w := range weights {
			if w.w == nil || !inRange(w.w, one) {
				breach("%s: weight_%s is not set or outside [0, 1]", val, w.name)
				weightsOK = false
				continue
			}
			if w.w.IsPositive() != (w.signal != nil) {
				breach("%s: weight_%s %s does not match its signal's input", val, w.name, w.w)
				weightsOK = false
				continue
			}
			wsum = wsum.Add(*w.w)
			if w.signal != nil {
				weighted = weighted.Add(w.w.Mul(*w.signal))
			}
		}
		if (s.Ps != nil) == s.TelemetryGrace {
			breach("%s: ps set %t with telemetry_grace %t", val, s.Ps != nil, s.TelemetryGrace)
		}
		if s.Ps != nil {
			if weightsOK && wsum.Sub(one).Abs().GT(psTolerance) {
				breach("%s: weights sum to %s", val, wsum)
			}
			if weightsOK && !s.Ps.IsZero() && weighted.Sub(*s.Ps).Abs().GT(psTolerance) {
				breach("%s: ps %s is not its weighted signals %s", val, s.Ps, weighted)
			}
			if !s.ComputedScore.Equal(types.ComputedScore(*s.Ps)) {
				breach("%s: computed_score %s is not ps/100", val, s.ComputedScore)
			}
		} else if !s.ComputedScore.IsZero() {
			breach("%s: computed_score %s without a PS", val, s.ComputedScore)
		}
		if s.TelemetryGrace && !s.TelemetryMissing {
			breach("%s: telemetry grace without missing telemetry", val)
		}
		if s.TelemetryMissing && !s.TelemetryGrace && s.BlocksSigned > 0 {
			breach("%s: scored on missing telemetry, yet signed %d blocks", val, s.BlocksSigned)
		}
		if s.TelemetryMissing != (s.BlocksSigned+s.BlocksMissed < minObs) {
			breach("%s: telemetry_missing %t with %d signed and %d missed, %d needed", val, s.TelemetryMissing, s.BlocksSigned, s.BlocksMissed, minObs)
		}
		if !s.TelemetryMissing && s.UptimeSignal != nil && (s.Ps == nil || !s.Ps.IsZero()) &&
			!s.UptimeSignal.Equal(types.UptimeSignal(s.UptimeFraction)) {
			breach("%s: uptime_signal %s is not uptime_fraction %s × 100", val, s.UptimeSignal, s.UptimeFraction)
		}
		if !s.TelemetryMissing && s.BlocksSigned == 0 &&
			(s.Ps == nil || !s.Ps.IsZero() || s.BlockQualitySignal != nil || s.GovernanceSignal != nil) {
			breach("%s: signed no block of %d, yet ps %s, block quality %s, governance %s",
				val, s.BlocksMissed, s.Ps, s.BlockQualitySignal, s.GovernanceSignal)
		}
		if s.ReenteredSet && s.BlockQualitySignal != nil {
			breach("%s: re-entered the set, yet block quality %s", val, s.BlockQualitySignal)
		}
		if s.BlockQualitySignal != nil {
			if s.ProposerTurnsExpected == nil || s.ProposerTurnsExpected.LT(types.MinBlockQualityMinExpected) {
				breach("%s: block quality with %s expected turns", val, s.ProposerTurnsExpected)
			} else if want := types.BlockQualitySignal(s.BlocksProposed, *s.ProposerTurnsExpected, types.MinBlockQualityMinExpected); want == nil || !want.Equal(*s.BlockQualitySignal) {
				breach("%s: block_quality_signal %s is not that of %d proposed of %s expected", val, s.BlockQualitySignal, s.BlocksProposed, s.ProposerTurnsExpected)
			}
		}
		if s.GovProposalsVoted > s.GovProposals {
			breach("%s: voted on %d of %d proposals", val, s.GovProposalsVoted, s.GovProposals)
		}
		if s.GovernanceSignal != nil {
			if want := types.GovernanceSignal(s.GovProposalsVoted, s.GovProposals); want == nil || !want.Equal(*s.GovernanceSignal) {
				breach("%s: governance_signal %s is not 100 × %d / %d", val, s.GovernanceSignal, s.GovProposalsVoted, s.GovProposals)
			}
		}

		w, found, e := k.GetWarp(ctx, val)
		if e != nil {
			return true, e
		}
		if s.Outage || s.TelemetryGrace {
			if found && w.LastEpoch == epochID {
				breach("%s: WARP moved in epoch %d, which held it", val, epochID)
			}
		} else if s.Warp != nil {
			switch {
			case !found || w.LastEpoch < epochID:
				breach("%s: the snapshot's warp %s was not written to the row in epoch %d", val, s.Warp, epochID)
			case w.LastEpoch == epochID && !w.Value.Equal(*s.Warp):
				breach("%s: the snapshot's warp %s is not the row %s written in epoch %d", val, s.Warp, w.Value, epochID)
			}
		}
		return false, nil
	})
	if err != nil {
		return fmt.Sprintf("participation V-16b invariant: iteration error: %v", err), true
	}
	if count > 0 {
		return fmt.Sprintf("participation V-16b invariant broken: %d PS v2 breach(es) in epoch %d\n%s", count, epochID, detail), true
	}
	return fmt.Sprintf("participation V-16b invariant: the PS v2 snapshots of epoch %d are consistent", epochID), false
}
