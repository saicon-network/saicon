package types

import "cosmossdk.io/collections"

const (
	// ModuleName defines the module name
	ModuleName = "participation"

	// StoreKey defines the primary module store key
	StoreKey = ModuleName

	// GovModuleName duplicates the gov module's name to avoid a dependency with x/gov.
	// It should be synced with the gov module's name if it is ever changed.
	// See: https://github.com/cosmos/cosmos-sdk/blob/v0.52.0-beta.2/x/gov/types/keys.go#L9
	GovModuleName = "gov"
)

var EpochStateKey = collections.NewPrefix("epoch_state_participation")

// ParamsKey is the prefix to retrieve all Params
var ParamsKey = collections.NewPrefix("p_participation")

// ParticipationScoreKey is the prefix for the ParticipationScore storage map,
// keyed by (epoch_id, validator operator address bytes).
// See chain/docs/validators/README.md §5.
var ParticipationScoreKey = collections.NewPrefix("ps_participation")

// EmpiricalPointsKey is the prefix for the EmpiricalPoints storage map,
// keyed by validator operator address bytes. EP gates rewards (invariant V-2).
var EmpiricalPointsKey = collections.NewPrefix("ep_participation")

// EpochBlocksSignedKey / EpochBlocksMissedKey are running per-validator precommit
// tallies for the CURRENT epoch (reset at each epoch boundary). Keyed by validator
// operator address bytes. Working state for the epoch-window uptime score (M1-B).
var EpochBlocksSignedKey = collections.NewPrefix("esi_participation")
var EpochBlocksMissedKey = collections.NewPrefix("emi_participation")

// WarpKey is the prefix for the Warp storage map (ADR-0009 §2), keyed by
// validator operator address bytes.
var WarpKey = collections.NewPrefix("warp_participation")

// EpochBlocksProposedKey and EpochProposerTurnsKey are the block-quality
// counts of the epoch in progress (PS v2, S11), keyed by validator operator
// address bytes and reset with the uptime counters at each epoch boundary: the
// blocks the validator proposed, and the proposer turns its share of the voting
// power gave it.
var EpochBlocksProposedKey = collections.NewPrefix("epr_participation")
var EpochProposerTurnsKey = collections.NewPrefix("ept_participation")

// EpochFirstCommitKey is, per validator operator address bytes, the height of
// the first block of the epoch in progress whose commit included it (PS v2,
// S11 review): a validator missing from a later commit left the set and
// entered it again. Reset with the uptime counters.
var EpochFirstCommitKey = collections.NewPrefix("efc_participation")

// EpochGovProposalsKey is the set of governance proposal ids whose voting
// period has overlapped the epoch in progress (PS v2, S11).
var EpochGovProposalsKey = collections.NewPrefix("egp_participation")

// GovVotesKey is the set of votes recorded at vote time, keyed by (proposal
// id, validator operator address bytes) (PS v2, S11). x/gov deletes its own
// votes at tally; these live until the proposal leaves its voting period.
var GovVotesKey = collections.NewPrefix("gvr_participation")
