package app

import (
	"errors"
	"fmt"

	"cosmossdk.io/collections"
	"cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"
	govtypes "github.com/cosmos/cosmos-sdk/x/gov/types/v1"
)

// The DevNet values of the PS v2 parameters at v0.12.0 (ADR-0009
// "Implementation (S11)"). They are the module defaults; they are spelled out
// here so the upgrade states what it puts in force rather than inheriting
// whatever the defaults become later.
var (
	v0120OutageUptimeFloor       = math.LegacyNewDecWithPrec(50, 2)              // 0.50
	v0120OutageShareThreshold    = math.LegacyOneDec().Quo(math.LegacyNewDec(3)) // 1/3
	v0120BlockQualityMinExpected = math.LegacyNewDec(3)                          // 3 turns
)

// upgradeV0120PS is the S11 Participation Score v2 state change at v0.12.0 (W2).
// The v0.12.0 handler calls it; it registers nothing itself.
//
//  1. It writes the three PS v2 parameters with their DevNet values and
//     refuses to go on if the module's params do not validate afterwards: a
//     chain whose epoch close would run without an outage rule is not one to
//     start. x/participation's Migrate2to3 writes the same values today.
//  2. It seeds the governance record (x/participation gov.go) from x/gov, in a
//     cache context: every proposal in its voting period joins the epoch in
//     progress, and every vote x/gov holds on one by a validator's operator
//     account is recorded, as AfterProposalVote would have recorded it had
//     the hook existed when it was cast. x/gov still holds those votes, since
//     it deletes them only at tally. A proposal that closed earlier in the
//     epoch in progress is not recoverable and is not counted. A failure here
//     is logged and the seed dropped: the record then starts empty, which
//     costs one epoch of governance input, not the upgrade.
//  3. It logs what is in force.
//
// It must run after RunMigrations: Migrate2to3 writes the defaults
// unconditionally and would override these values if they ever differed.
func upgradeV0120PS(ctx sdk.Context, app *App) error {
	logger := ctx.Logger()
	pk := app.ParticipationKeeper

	params, err := pk.Params.Get(ctx)
	if err != nil {
		return fmt.Errorf("v0.12.0 PS v2: reading participation params: %w", err)
	}
	params.OutageUptimeFloor = v0120OutageUptimeFloor
	params.OutageShareThreshold = v0120OutageShareThreshold
	params.BlockQualityMinExpected = v0120BlockQualityMinExpected
	if err := params.Validate(); err != nil {
		return fmt.Errorf("v0.12.0 PS v2: participation params: %w", err)
	}
	if err := pk.Params.Set(ctx, params); err != nil {
		return fmt.Errorf("v0.12.0 PS v2: writing participation params: %w", err)
	}

	proposals, votes, seedErr := 0, 0, error(nil)
	if app.GovKeeper == nil {
		seedErr = errors.New("no x/gov keeper")
	} else {
		cache, write := ctx.CacheContext()
		proposals, votes, seedErr = seedGovRecord(cache, app)
		if seedErr == nil {
			write()
		}
	}
	if seedErr != nil {
		proposals, votes = 0, 0
		logger.Error("v0.12.0: governance record not seeded; it starts empty", "error", seedErr)
	}

	logger.Info("v0.12.0: PS v2 params in force",
		"outage_uptime_floor", params.OutageUptimeFloor.String(),
		"outage_share_threshold", params.OutageShareThreshold.String(),
		"block_quality_min_expected", params.BlockQualityMinExpected.String(),
		"epoch_length_blocks", fmt.Sprint(params.EpochLengthBlocks),
		"open_proposals", fmt.Sprint(proposals), "operator_votes_seeded", fmt.Sprint(votes))
	return nil
}

// seedGovRecord writes the proposals x/gov holds in their voting period, and
// the operator votes on them, into x/participation's governance record. It
// returns how many of each it wrote.
func seedGovRecord(ctx sdk.Context, app *App) (proposals, votes int, err error) {
	pk, gk := app.ParticipationKeeper, app.GovKeeper
	var open []uint64
	if err := gk.VotingPeriodProposals.Walk(ctx, nil, func(id uint64, _ []byte) (bool, error) {
		open = append(open, id)
		return false, nil
	}); err != nil {
		return 0, 0, err
	}
	for _, id := range open {
		if err := pk.EpochGovProposals.Set(ctx, id); err != nil {
			return 0, 0, err
		}
		rng := collections.NewPrefixedPairRange[uint64, sdk.AccAddress](id)
		if err := gk.Votes.Walk(ctx, rng, func(key collections.Pair[uint64, sdk.AccAddress], _ govtypes.Vote) (bool, error) {
			if err := pk.RecordGovVote(ctx, id, key.K2()); err != nil {
				return true, err
			}
			has, err := pk.GovVotes.Has(ctx, collections.Join(id, sdk.ValAddress(key.K2()).Bytes()))
			if err != nil {
				return true, err
			}
			if has {
				votes++
			}
			return false, nil
		}); err != nil {
			return 0, 0, err
		}
	}
	return len(open), votes, nil
}
