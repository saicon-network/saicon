// Package keeper holds x/selection: the consensus set from v0.12.0 (S11
// design, ADR-0008). Its EndBlock runs last and is the only one that returns
// validator updates; no EndBlock path returns an error, since an EndBlock
// error would halt the chain.
package keeper

import (
	"fmt"

	"cosmossdk.io/collections"
	"cosmossdk.io/core/address"
	corestore "cosmossdk.io/core/store"
	"github.com/cosmos/cosmos-sdk/codec"

	"github.com/saicon-network/saicon/chain/x/selection/types"
)

// Keeper holds the seats, the snapshot and the rotation records; the mirror
// and the stock-power history are in its Ledger.
type Keeper struct {
	storeService corestore.KVStoreService
	cdc          codec.Codec
	addressCodec address.Codec
	authority    []byte

	Schema collections.Schema
	Params collections.Item[types.Params]
	State  collections.Item[types.State]
	// Seats are the selected set, by operator address bytes; empty in stock
	// mode.
	Seats collections.Map[[]byte, types.Seat]
	// Snapshot is the pending snapshot of the current round.
	Snapshot collections.Item[types.Snapshot]
	// Rotations are the last 52 rotation records, by round.
	Rotations collections.Map[uint64, types.Rotation]

	ledger Ledger

	staking       types.StakingKeeper
	participation types.ParticipationKeeper
	stakeengine   types.StakeengineKeeper
	entities      types.EntityregistryKeeper
	registry      types.ValidatorregistryKeeper
	compliance    types.ComplianceKeeper
	randomness    types.RandomnessKeeper
	exits         types.ExitReader
}

// NewKeeper builds the keeper. It panics on an invalid authority address, as
// every module's NewKeeper does.
func NewKeeper(
	storeService corestore.KVStoreService,
	cdc codec.Codec,
	addressCodec address.Codec,
	authority []byte,
	ledger Ledger,
	staking types.StakingKeeper,
	participation types.ParticipationKeeper,
	stakeengine types.StakeengineKeeper,
	entities types.EntityregistryKeeper,
	registry types.ValidatorregistryKeeper,
	compliance types.ComplianceKeeper,
	randomness types.RandomnessKeeper,
) Keeper {
	if _, err := addressCodec.BytesToString(authority); err != nil {
		panic(fmt.Sprintf("invalid authority address %s: %s", authority, err))
	}
	sb := collections.NewSchemaBuilder(storeService)
	k := Keeper{
		storeService:  storeService,
		cdc:           cdc,
		addressCodec:  addressCodec,
		authority:     authority,
		ledger:        ledger,
		staking:       staking,
		participation: participation,
		stakeengine:   stakeengine,
		entities:      entities,
		registry:      registry,
		compliance:    compliance,
		randomness:    randomness,
		Params:        collections.NewItem(sb, types.ParamsKey, "params", codec.CollValue[types.Params](cdc)),
		State:         collections.NewItem(sb, types.StateKey, "state", codec.CollValue[types.State](cdc)),
		Seats: collections.NewMap(sb, types.SeatsKey, "seats",
			collections.BytesKey, codec.CollValue[types.Seat](cdc)),
		Snapshot: collections.NewItem(sb, types.SnapshotKey, "snapshot", codec.CollValue[types.Snapshot](cdc)),
		Rotations: collections.NewMap(sb, types.RotationsKey, "rotations",
			collections.Uint64Key, codec.CollValue[types.Rotation](cdc)),
	}
	schema, err := sb.Build()
	if err != nil {
		panic(err)
	}
	k.Schema = schema
	return k
}

// WithExits returns the keeper reading filed exits from r. Without it no
// validator counts as exiting.
func (k Keeper) WithExits(r types.ExitReader) Keeper {
	k.exits = r
	return k
}

// Ledger returns the mirror and the stock-power history.
func (k Keeper) Ledger() Ledger { return k.ledger }

// GetAuthority returns the module's authority.
func (k Keeper) GetAuthority() []byte { return k.authority }
