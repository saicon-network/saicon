package types

// Event types and attribute keys emitted by the participation module.
const (
	// EventTypeScoreComputed is emitted once per bonded validator on each epoch
	// boundary by Keeper.ComputeEpoch, after the snapshot and EP are written.
	EventTypeScoreComputed = "participation_score_computed"

	AttributeKeyValidator    = "validator"
	AttributeKeyEpochID      = "epoch_id"
	AttributeKeyBlocksSigned = "blocks_signed"
	AttributeKeyBlocksMissed = "blocks_missed"
	AttributeKeyUptime       = "uptime"
	AttributeKeyScore        = "score"
	AttributeKeyEPAfter      = "ep_after"
)

// warp_updated is emitted once per scored validator on each epoch boundary,
// after participation_score_computed, carrying one step of the WARP rule
// (ADR-0009 §2). Its validator and epoch_id attributes reuse the keys above.
const (
	EventTypeWarpUpdated = "warp_updated"

	// AttributeKeyPS is the Participation Score the step read, on 0-100.
	AttributeKeyPS         = "ps"
	AttributeKeyWarpBefore = "warp_before"
	AttributeKeyWarpAfter  = "warp_after"
	AttributeKeyEligible   = "eligible"
)

// PS v2 (S11) attributes on participation_score_computed. A signal with no
// input is an empty value; ps is empty when no PS was computed (telemetry
// grace).
const (
	AttributeKeyUptimeSignal       = "uptime_signal"
	AttributeKeyBlockQualitySignal = "block_quality_signal"
	AttributeKeyGovernanceSignal   = "governance_signal"
	AttributeKeyOutage             = "outage"
	AttributeKeyTelemetryGrace     = "telemetry_grace"
)

// warp_recovered is emitted at an epoch close for each validator that x/staking
// bonds and the registry holds ACTIVE but that is outside the consensus set,
// whose stored WARP is below warp_threshold (a last_epoch 0 row aside): one
// recovery step toward warp_initial (ADR-0009 Implementation (S11), "Recovery
// outside the consensus set"). It reuses the keys of warp_updated: validator, epoch_id, warp_before,
// warp_after and eligible (WARP's own predicate on warp_after). It carries no
// ps: a recovery step is not a measurement.
const EventTypeWarpRecovered = "warp_recovered"

// participation_outage is emitted once, before the per-validator events, at
// the close of an epoch that is a network-wide outage (ruling 4): no validator's
// WARP moves in it. share is power_below / power_counted, the power being each
// validator's summed share of the commit power over the epoch's blocks; the
// validator counts are informative.
const (
	EventTypeOutage = "participation_outage"

	AttributeKeyValidatorsBelow   = "validators_below"
	AttributeKeyValidatorsCounted = "validators_counted"
	AttributeKeyPowerBelow        = "power_below"
	AttributeKeyPowerCounted      = "power_counted"
	AttributeKeyOutageShare       = "share"
	AttributeKeyUptimeFloor       = "uptime_floor"
	AttributeKeyShareThreshold    = "share_threshold"
)

// warp_held is emitted for each scored validator whose WARP an epoch did not
// move: reason outage or telemetry_grace. warp is the unchanged value, empty
// for a validator never measured.
const (
	EventTypeWarpHeld = "warp_held"

	AttributeKeyReason = "reason"
	AttributeKeyWarp   = "warp"

	WarpHeldReasonOutage         = "outage"
	WarpHeldReasonTelemetryGrace = "telemetry_grace"
)
