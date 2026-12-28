package types

// DONTCOVER

import (
	"cosmossdk.io/errors"
)

// x/participation module sentinel errors
var (
	ErrEpochLength   = errors.Register(ModuleName, 1101, "invalid epoch_length_blocks")
	ErrInvalidSigner = errors.Register(ModuleName, 1100, "expected gov account as only signer for proposal message")
)
