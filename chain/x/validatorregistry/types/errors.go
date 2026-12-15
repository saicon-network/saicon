package types

// DONTCOVER

import (
	"cosmossdk.io/errors"
)

// x/validatorregistry module sentinel errors
var (
	ErrInvalidSigner              = errors.Register(ModuleName, 1100, "expected gov account as only signer for proposal message")
	ErrInvalidTransition          = errors.Register(ModuleName, 1101, "invalid validator status transition")
	ErrValidatorAlreadyRegistered = errors.Register(ModuleName, 1102, "validator already registered")
	ErrValidatorNotFound          = errors.Register(ModuleName, 1103, "validator not found")
	ErrLockupActive               = errors.Register(ModuleName, 1104, "validator self-stake is locked")
	ErrLockupTooShort             = errors.Register(ModuleName, 1105, "requested self-stake lock-up must not be negative")
	ErrLockupTooLong              = errors.Register(ModuleName, 1106, "requested self-stake lock-up is longer than the chain maximum")
	ErrActivationHeld             = errors.Register(ModuleName, 1107, "activation held by the entity registry")
	ErrExitPending                = errors.Register(ModuleName, 1108, "validator exit is pending")
	ErrExitNotPossible            = errors.Register(ModuleName, 1109, "validator exit is not possible")
	ErrExitEffective              = errors.Register(ModuleName, 1110, "validator exit has taken effect")
)
