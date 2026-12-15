package keeper

import (
	"fmt"

	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/saicon-network/saicon/chain/x/participation/types"
)

// Migrator holds the participation module's store migrations.
type Migrator struct{ k Keeper }

// NewMigrator returns the migrator for a keeper.
func NewMigrator(k Keeper) Migrator { return Migrator{k: k} }

// Migrate1to2 brings in the WARP engine (S10, ruling R9): the four WARP
// parameters get the Register v1.0 defaults, and the parameters already stored
// are kept. No WARP rows are written: every validator starts from warp_initial
// at its first scored epoch after the upgrade, exactly as a new one would, and
// the snapshots written before it keep an absent warp.
func (m Migrator) Migrate1to2(ctx sdk.Context) error {
	params, err := m.k.Params.Get(ctx)
	if err != nil {
		return fmt.Errorf("participation migration 1 to 2: reading params: %w", err)
	}
	params.WarpFall = types.DefaultWarpFall()
	params.WarpRise = types.DefaultWarpRise()
	params.WarpInitial = types.DefaultWarpInitial()
	params.WarpThreshold = types.DefaultWarpThreshold()
	// Only what this step owns: the PS v2 params are 2 -> 3's, still unset here.
	if err := params.ValidateWarp(); err != nil {
		return fmt.Errorf("participation migration 1 to 2: params: %w", err)
	}
	return m.k.Params.Set(ctx, params)
}

// Migrate2to3 brings in Participation Score v2 (S11): the three PS v2
// parameters get their defaults (outage_uptime_floor 0.50,
// outage_share_threshold 1/3, block_quality_min_expected 3), and the parameters
// already stored are kept. The new state starts empty: the block-quality counts
// fill from the upgrade block on, so the epoch in progress is measured on its
// post-upgrade blocks for proposer turns and on all of them for uptime; the
// governance record is seeded by the v0.12.0 upgrade from x/gov
// (app/upgrade_v0120_ps.go). Closed snapshots are not rewritten: they keep
// ps_version 0 and no PS v2 fields.
func (m Migrator) Migrate2to3(ctx sdk.Context) error {
	params, err := m.k.Params.Get(ctx)
	if err != nil {
		return fmt.Errorf("participation migration 2 to 3: reading params: %w", err)
	}
	params.OutageUptimeFloor = types.DefaultOutageUptimeFloor()
	params.OutageShareThreshold = types.DefaultOutageShareThreshold()
	params.BlockQualityMinExpected = types.DefaultBlockQualityMinExpected()
	if err := params.Validate(); err != nil {
		return fmt.Errorf("participation migration 2 to 3: params: %w", err)
	}
	return m.k.Params.Set(ctx, params)
}
