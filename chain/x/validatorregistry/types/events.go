package types

// Event types and attribute keys emitted by the validatorregistry module.
const (
	// EventTypeStatusChanged is emitted by Keeper.ChangeStatus on a successful
	// validator status transition.
	EventTypeStatusChanged = "validator_status_changed"
	// EventTypeRegistryReset is emitted when a stale registry record is discarded
	// because x/staking created a validator at an address the registry still had
	// metadata for (re-onboarding is a fresh registration). It preserves the audit
	// trail of the discarded record, which the deletion itself would otherwise lose.
	EventTypeRegistryReset = "validator_registry_reset"

	// EventTypeExitRequested is emitted when MsgRequestExit is accepted.
	EventTypeExitRequested = "validator_exit_requested"
	// EventTypeExitEffective is emitted in the block that applied an exit — T0,
	// the first block after the epoch boundary it was due at; its height and time
	// attributes are T0's.
	EventTypeExitEffective = "validator_exit_effective"
	// EventTypeExitDeferred is emitted when a boundary leaves a due exit pending.
	EventTypeExitDeferred = "validator_exit_deferred"
	// EventTypeExitEnforced is emitted when a validator unjailed after its exit
	// took effect is jailed again.
	EventTypeExitEnforced = "validator_exit_enforced"
	// EventTypeExitStakeReturned is emitted when the own stake an exit held is
	// paid back to the operator, at the first block at or past its return time.
	EventTypeExitStakeReturned = "validator_exit_stake_returned"
	// EventTypeExitHoldBroken is emitted, with an error in the node's log, when
	// the exit hold check (V-18) finds an exit's own stake released before its return
	// time. It does not halt the chain (ADR-0017).
	EventTypeExitHoldBroken = "validator_exit_hold_broken"

	AttributeKeyValidator = "validator"
	// AttributeKeyPreviousStatus carries the status of the discarded record.
	AttributeKeyPreviousStatus = "previous_status"
	AttributeKeyFromStatus     = "from_status"
	AttributeKeyToStatus       = "to_status"
	AttributeKeyHeight         = "height"
	AttributeKeyTime           = "time"
	// AttributeKeyRequestedHeight is the block in which the exit was requested.
	AttributeKeyRequestedHeight = "requested_height"
	// AttributeKeyUnbondedAmount is the own stake, in nscn, put into unbonding at T0.
	AttributeKeyUnbondedAmount = "unbonded_amount"
	// AttributeKeyUnbondingCompleteTime is when x/staking's unbonding entry
	// matures (T0 + the unbonding period); since v0.12.0 the entry is held past
	// it, until AttributeKeyStakeReturnTime.
	AttributeKeyUnbondingCompleteTime = "unbonding_complete_time"
	// AttributeKeyReason says why a due exit was deferred.
	AttributeKeyReason = "reason"
	// AttributeKeyUnbondingID is x/staking's id of the unbonding entry holding
	// the exit's own stake.
	AttributeKeyUnbondingID = "unbonding_id"
	// AttributeKeyStakeReturnTime is when the held own stake comes back: T0 + 50 days.
	AttributeKeyStakeReturnTime = "stake_return_time"
	// AttributeKeyAmount is the own stake, in nscn, paid back to the operator.
	AttributeKeyAmount = "amount"
	// AttributeKeyMessage describes a broken exit hold.
	AttributeKeyMessage = "message"

	// Deferral reasons (EventTypeExitDeferred).
	ExitDeferredLastValidator = "last_validator"
	ExitDeferredPowerLimit    = "power_limit"
	ExitDeferredError         = "error"
)
