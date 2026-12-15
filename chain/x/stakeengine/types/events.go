package types

const (
	EventTypeStakeEnqueued             = "stake_enqueued"
	EventTypeQueuedDelegationFilled    = "queued_delegation_filled"
	EventTypeQueuedDelegationCancelled = "queued_delegation_cancelled"
	EventTypeStakeCapsComputed         = "stake_caps_computed"
	EventTypeCommissionClamped         = "commission_clamped"

	AttributeKeyID                = "id"
	AttributeKeyDelegator         = "delegator"
	AttributeKeyValidator         = "validator"
	AttributeKeyAmount            = "amount"
	AttributeKeyRemaining         = "remaining"
	AttributeKeyEpoch             = "epoch"
	AttributeKeyGlobalCap         = "global_cap"
	AttributeKeyValidatorCap      = "validator_cap"
	AttributeKeyEntityCap         = "entity_cap"
	AttributeKeyPublicCirculating = "public_circulating"

	AttributeKeyReason              = "reason"
	AttributeKeyRateBefore          = "rate_before"
	AttributeKeyRate                = "rate"
	AttributeKeyMaxRateBefore       = "max_rate_before"
	AttributeKeyMaxRate             = "max_rate"
	AttributeKeyMaxChangeRateBefore = "max_change_rate_before"
	AttributeKeyMaxChangeRate       = "max_change_rate"
)
