package types

// DONTCOVER

import "cosmossdk.io/errors"

// x/selection module sentinel errors.
var (
	ErrInvalidSigner = errors.Register(ModuleName, 1200, "expected gov account as only signer for proposal message")
	ErrInvalidParams = errors.Register(ModuleName, 1201, "invalid selection parameters")
)
