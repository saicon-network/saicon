package keeper

import (
	"context"
	"fmt"

	"cosmossdk.io/collections"
	"cosmossdk.io/core/address"
	corestore "cosmossdk.io/core/store"
	"cosmossdk.io/math"
	"github.com/cosmos/cosmos-sdk/codec"
	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/saicon-network/saicon/chain/x/participation/types"
)

type Keeper struct {
	storeService corestore.KVStoreService
	cdc          codec.Codec
	addressCodec address.Codec
	// Address capable of executing a MsgUpdateParams message.
	// Typically, this should be the x/gov module account.
	authority []byte

	EpochState collections.Item[types.EpochState]
	Schema     collections.Schema
	Params     collections.Item[types.Params]

	// ParticipationScore stores the per-epoch participation snapshot per
	// validator, keyed by (epoch_id, operator address bytes).
	// See chain/docs/validators/README.md §5.
	ParticipationScore collections.Map[collections.Pair[uint64, []byte], types.ParticipationScoreSnapshot]
	// EmpiricalPoints stores accumulated EP per validator, keyed by operator
	// address bytes. EP gates rewards (invariant V-2).
	EmpiricalPoints collections.Map[[]byte, types.EmpiricalPointsState]

	// EpochBlocksSigned / EpochBlocksMissed are running per-validator precommit
	// tallies for the current epoch (reset each epoch boundary). M1-B.
	EpochBlocksSigned collections.Map[[]byte, uint64]
	EpochBlocksMissed collections.Map[[]byte, uint64]

	// Warp stores each validator's WARP (ADR-0009 §2), keyed by operator
	// address bytes. ComputeEpoch writes it for every scored validator and
	// raises it for a bonded, ACTIVE validator outside the consensus set whose
	// WARP is below warp_threshold, a last_epoch 0 row aside (recoverWarp), and
	// ZeroReputation zeroes it; genesis aside, nothing else writes it.
	Warp collections.Map[[]byte, types.WarpState]

	// EpochBlocksProposed / EpochProposerTurns are the block-quality counts of
	// the epoch in progress (PS v2, S11), reset with the uptime tallies: the
	// blocks whose header names the validator as proposer, and the sum of its
	// share of the voting power over the commits the epoch's blocks carried.
	EpochBlocksProposed collections.Map[[]byte, uint64]
	EpochProposerTurns  collections.Map[[]byte, math.LegacyDec]

	// EpochFirstCommit is the height of the first block of the epoch in
	// progress whose commit included the validator, written once per
	// validator and epoch (PS v2, S11 review). With the validator's uptime
	// observations it tells whether it was missing from a later commit.
	EpochFirstCommit collections.Map[[]byte, uint64]

	// EpochGovProposals is the governance proposals whose voting period has
	// overlapped the epoch in progress; GovVotes is the votes recorded at vote
	// time by validator operator accounts, keyed (proposal id, operator bytes),
	// kept until the proposal leaves its voting period (PS v2, S11).
	EpochGovProposals collections.KeySet[uint64]
	GovVotes          collections.KeySet[collections.Pair[uint64, []byte]]

	validatorregistryKeeper types.ValidatorregistryKeeper
	stakingKeeper           types.StakingKeeper
	// gov holds the x/gov view; the view may be nil (unit fixtures): the
	// governance signal then reads only what the hooks recorded and never
	// checks a proposal against x/gov. It is a pointer shared by every copy of
	// the keeper, so the app can set the view after depinject has built x/gov
	// (SetGovKeeper): x/gov executes through the S11 commission guard, which
	// holds x/stakeengine's keeper, which holds this one, so x/gov cannot be
	// an input of this keeper's provider without a cycle.
	gov     *govRef
	cadence *roundCadence
	// consensusSet is x/selection's ledger; nil counts every bonded validator
	// as in the consensus set.
	consensusSet types.ConsensusSetReader
}

// Randomness reads participation, so bind this reverse read after
// construction, once for every copy of the keeper.
type roundCadence struct {
	read func(context.Context) (uint32, uint64, error)
}

func (k Keeper) SetRoundCadence(read func(context.Context) (uint32, uint64, error)) {
	k.cadence.read = read
}

// govRef is the late-bound x/gov view, shared by every copy of the keeper.
type govRef struct{ view types.GovKeeper }

// govKeeper is the x/gov view, or nil when none is set.
func (k Keeper) govKeeper() types.GovKeeper {
	if k.gov == nil {
		return nil
	}
	return k.gov.view
}

// SetGovKeeper sets the x/gov view for this keeper and every copy of it. The
// module's depinject invoker calls it once x/gov is built.
func (k Keeper) SetGovKeeper(g types.GovKeeper) {
	k.gov.view = g
}

// WithConsensusSet returns the keeper reading the consensus set from r.
func (k Keeper) WithConsensusSet(r types.ConsensusSetReader) Keeper {
	k.consensusSet = r
	return k
}

func NewKeeper(
	storeService corestore.KVStoreService,
	cdc codec.Codec,
	addressCodec address.Codec,
	authority []byte,

	validatorregistryKeeper types.ValidatorregistryKeeper,
	stakingKeeper types.StakingKeeper,
	govKeeper types.GovKeeper,
) Keeper {
	if _, err := addressCodec.BytesToString(authority); err != nil {
		panic(fmt.Sprintf("invalid authority address %s: %s", authority, err))
	}

	sb := collections.NewSchemaBuilder(storeService)

	k := Keeper{
		storeService: storeService,
		cdc:          cdc,
		addressCodec: addressCodec,
		authority:    authority,

		validatorregistryKeeper: validatorregistryKeeper,
		stakingKeeper:           stakingKeeper,
		cadence:                 &roundCadence{},
		gov:                     &govRef{view: govKeeper},
		EpochState:              collections.NewItem(sb, types.EpochStateKey, "epoch_state", codec.CollValue[types.EpochState](cdc)),
		Params:                  collections.NewItem(sb, types.ParamsKey, "params", codec.CollValue[types.Params](cdc)),
		ParticipationScore: collections.NewMap(
			sb,
			types.ParticipationScoreKey,
			"participation_score",
			collections.PairKeyCodec(collections.Uint64Key, collections.BytesKey),
			codec.CollValue[types.ParticipationScoreSnapshot](cdc),
		),
		EmpiricalPoints: collections.NewMap(
			sb,
			types.EmpiricalPointsKey,
			"empirical_points",
			collections.BytesKey,
			codec.CollValue[types.EmpiricalPointsState](cdc),
		),
		EpochBlocksSigned: collections.NewMap(sb, types.EpochBlocksSignedKey, "epoch_blocks_signed", collections.BytesKey, collections.Uint64Value),
		EpochBlocksMissed: collections.NewMap(sb, types.EpochBlocksMissedKey, "epoch_blocks_missed", collections.BytesKey, collections.Uint64Value),
		Warp:              collections.NewMap(sb, types.WarpKey, "warp", collections.BytesKey, codec.CollValue[types.WarpState](cdc)),

		EpochBlocksProposed: collections.NewMap(sb, types.EpochBlocksProposedKey, "epoch_blocks_proposed", collections.BytesKey, collections.Uint64Value),
		EpochProposerTurns:  collections.NewMap(sb, types.EpochProposerTurnsKey, "epoch_proposer_turns", collections.BytesKey, sdk.LegacyDecValue),
		EpochFirstCommit:    collections.NewMap(sb, types.EpochFirstCommitKey, "epoch_first_commit", collections.BytesKey, collections.Uint64Value),
		EpochGovProposals:   collections.NewKeySet(sb, types.EpochGovProposalsKey, "epoch_gov_proposals", collections.Uint64Key),
		GovVotes: collections.NewKeySet(sb, types.GovVotesKey, "gov_votes",
			collections.PairKeyCodec(collections.Uint64Key, collections.BytesKey)),
	}

	schema, err := sb.Build()
	if err != nil {
		panic(err)
	}
	k.Schema = schema

	return k
}

// GetAuthority returns the module's authority.
func (k Keeper) GetAuthority() []byte {
	return k.authority
}
