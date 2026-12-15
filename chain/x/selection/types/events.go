package types

// Event types and attribute keys.
const (
	EventTypeSnapshot        = "selection_snapshot"
	EventTypeRotation        = "selection_rotation"
	EventTypeRotationSkipped = "selection_rotation_skipped"
	EventTypeFallback        = "selection_fallback"
	EventTypeSeatEjected     = "selection_seat_ejected"
	EventTypeStockStep       = "selection_stock_step"
	EventTypeStepFailed      = "selection_step_failed"
	// EventTypeNoBondedValidator: x/staking bonds no validator, and every
	// validator CometBFT holds is removed; the chain stops at that block.
	EventTypeNoBondedValidator = "selection_no_bonded_validator"
	// EventTypeSetReplaced: a step seated its targets in full because no
	// validator that has signed could stay (none is a target, none can keep
	// signing); none of the new set has signed. A rotation emits it once that
	// block's refresh has kept the seats.
	EventTypeSetReplaced = "selection_set_replaced"

	AttributeKeyRound      = "round"
	AttributeKeyPool       = "pool"
	AttributeKeyTickets    = "tickets"
	AttributeKeySeats      = "seats"
	AttributeKeyDrawn      = "drawn"
	AttributeKeyDropped    = "dropped"
	AttributeKeyDeferred   = "deferred"
	AttributeKeyHeldOver   = "held_over"
	AttributeKeyInShare    = "in_share"
	AttributeKeyOutShare   = "out_share"
	AttributeKeyCapMet     = "cap_met"
	AttributeKeyReason     = "reason"
	AttributeKeyValidator  = "validator"
	AttributeKeySeed       = "seed"
	AttributeKeyTotalPower = "total_power"
	AttributeKeyExempt     = "exempt"
	AttributeKeyAdmitted   = "admitted"
	AttributeKeyError      = "error"
	AttributeKeyReplaced   = "replaced"
	AttributeKeyRemoved    = "removed"
	AttributeKeyStep       = "step"
)

// Why a candidate is not in the pool, or a seat holder cannot keep its seat.
const (
	ReasonNotBonded          = "not bonded"
	ReasonJailed             = "jailed"
	ReasonNotActive          = "not active"
	ReasonExitFiled          = "exit filed"
	ReasonNonCompliant       = "non-compliant"
	ReasonWarpBelowThreshold = "warp below threshold"
	ReasonEntitySeatCap      = "entity seat cap"
	ReasonEntityStakeCap     = "entity stake cap"
	ReasonZeroVP             = "vp is zero"
)
