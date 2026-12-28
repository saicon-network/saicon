package types

// DONTCOVER

import "cosmossdk.io/errors"

// x/stakeengine module sentinel errors
var (
	ErrInvalidSigner       = errors.Register(ModuleName, 1100, "expected gov account as only signer for proposal message")
	ErrGlobalCapReached    = errors.Register(ModuleName, 1101, "global bonded cap reached")
	ErrValidatorCapReached = errors.Register(ModuleName, 1102, "validator cap reached")
	ErrBelowEntryFloor     = errors.Register(ModuleName, 1103, "self-bond below the entry floor")
	ErrSelfBondBelowFloor  = errors.Register(ModuleName, 1104, "remaining self-bond would fall below the entry floor")
	ErrQueueFull           = errors.Register(ModuleName, 1105, "stake queue is full")
	ErrQueueEntryTooSmall  = errors.Register(ModuleName, 1106, "queue entry below the minimum")
	ErrQueueEntryNotFound  = errors.Register(ModuleName, 1107, "queue entry not found")
	ErrNotQueueOwner       = errors.Register(ModuleName, 1108, "queue entry belongs to another delegator")
	ErrCapsNotComputed     = errors.Register(ModuleName, 1109, "stake caps have not been computed")
	ErrInvalidDenom        = errors.Register(ModuleName, 1110, "invalid denom")
	ErrAuthzTooDeep        = errors.Register(ModuleName, 1111, "authz.MsgExec nested too deep to verify stake caps")
	ErrTooManyValidators   = errors.Register(ModuleName, 1112, "delegator already holds the maximum number of validators")
	ErrBelowMinDelegation  = errors.Register(ModuleName, 1113, "delegation below the minimum")
	ErrEntityCapReached    = errors.Register(ModuleName, 1114, "entity aggregate stake cap reached")
	ErrEntityFrozen        = errors.Register(ModuleName, 1115, "validator takes no new stake while its entity standing is frozen")

	ErrUnbondingDecrease = errors.Register(ModuleName, 1120, "unbonding_time may not decrease")

	// Commission bounds (S11, v0.12.0).
	ErrCommissionAboveCeiling      = errors.Register(ModuleName, 1116, "commission rate above the commission ceiling")
	ErrMaxCommissionAboveCeiling   = errors.Register(ModuleName, 1117, "commission max rate above the commission ceiling")
	ErrCommissionFloorOutOfBounds  = errors.Register(ModuleName, 1118, "commission floor outside its bounds")
	ErrCommissionFloorAboveCeiling = errors.Register(ModuleName, 1119, "commission floor above the commission ceiling")
)
