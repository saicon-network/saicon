package types

import "cosmossdk.io/collections"

const (
	// ModuleName defines the module name.
	ModuleName = "selection"

	// StoreKey defines the primary module store key.
	StoreKey = ModuleName

	// GovModuleName duplicates the gov module's name to avoid a dependency with x/gov.
	GovModuleName = "gov"
)

// Constants of the construction (tier 3: changing one is a code change).
const (
	// MaxSeats is the size of the consensus set (project decision 2026-09-03).
	MaxSeats uint32 = 75

	// MaxRotationHistory is how many rotation records are kept.
	MaxRotationHistory uint64 = 52

	// LotteryDomain prefixes the hash that draws a ticket.
	LotteryDomain = "saicon/selection/lottery/v1"
)

// Store prefixes. No prefix may be a prefix of another: the keeper and the
// ledger build two schemas over the one store.
var (
	ParamsKey    = collections.NewPrefix("p_selection")
	StateKey     = collections.NewPrefix("sl_state")
	SeatsKey     = collections.NewPrefix("sl_seats")
	SnapshotKey  = collections.NewPrefix("sl_snapshot")
	RotationsKey = collections.NewPrefix("sl_rotations")

	// MirrorKey holds what CometBFT holds, by operator address bytes.
	MirrorKey = collections.NewPrefix("sl_mirror")
	// StockKey holds the stock-power history, by (consensus address,
	// effective height).
	StockKey = collections.NewPrefix("sl_stock")
	// PendingKey holds the stock records the next block stamps.
	PendingKey = collections.NewPrefix("sl_pending")
	// UnwatchedKey holds the consensus addresses of the validators CometBFT
	// holds that have not signed a block since they entered the set.
	UnwatchedKey = collections.NewPrefix("sl_unwatched")
)

// MaxPrunePerUpdate bounds the stock records one update of a validator
// removes, so a backlog left by a long quiet spell is pruned over several
// updates rather than in one block.
const MaxPrunePerUpdate = 8
