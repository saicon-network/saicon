package types

import (
	"math"
	"time"

	"cosmossdk.io/collections"
)

const (
	// ModuleName defines the module name
	ModuleName = "validatorregistry"

	// StoreKey defines the primary module store key
	StoreKey = ModuleName

	// GovModuleName duplicates the gov module's name to avoid a dependency with x/gov.
	// It should be synced with the gov module's name if it is ever changed.
	// See: https://github.com/cosmos/cosmos-sdk/blob/v0.52.0-beta.2/x/gov/types/keys.go#L9
	GovModuleName = "gov"

	// There is no default or minimum self-stake lock-up since v0.12.0 (ADR-0017):
	// a validator carries none unless it commits to one voluntarily at
	// registration. Records written before v0.12.0 keep the 60-day (earlier
	// 180-day) lock-up they were given, to its recorded expiry. See
	// chain/docs/validators/README.md §3.

	// MaxLockupDurationSeconds caps the lock-up a validator may commit to: ten
	// years. The duration is signer-supplied and becomes a time.Duration in
	// nanoseconds, which overflows int64 past ~292 years and wraps the expiry into
	// the past — an unlocked self-stake. The cap keeps the arithmetic far from that
	// edge while leaving room for any lock-up an operator would mean seriously.
	MaxLockupDurationSeconds int64 = 10 * 365 * 24 * 60 * 60

	// MaxRepresentableLockupSeconds is the longest lock-up whose expiry can be
	// computed at all: one second more overflows the nanosecond time.Duration
	// (~292 years). Registration applies the much lower MaxLockupDurationSeconds;
	// this bound is for records that already exist — stored state and genesis —
	// which may predate that cap and are honoured as written up to here.
	MaxRepresentableLockupSeconds int64 = math.MaxInt64 / int64(time.Second)
)

// ParamsKey is the prefix to retrieve all Params
var ParamsKey = collections.NewPrefix("p_validatorregistry")

// ValidatorMetadataKey is the prefix for the ValidatorMetadata storage map.
// Keyed by validator operator address bytes (sdk.ValAddress).
// See chain/docs/architecture/README.md §7 — module prefix range 0x80..0x8F.
var ValidatorMetadataKey = collections.NewPrefix("vm_validatorregistry")
