package keeper

import (
	"context"

	"cosmossdk.io/collections"
	sdk "github.com/cosmos/cosmos-sdk/types"
	govkeeper "github.com/cosmos/cosmos-sdk/x/gov/keeper"
	govtypes "github.com/cosmos/cosmos-sdk/x/gov/types"

	"github.com/saicon-network/saicon/chain/x/participation/types"
)

// The governance signal of PS v2 (S11 ruling 2): for an epoch, the share of the
// proposals whose voting period overlapped it that the validator's operator
// account had voted on by the epoch's end.
//
// x/gov deletes a proposal's votes when it tallies it, so the signal cannot be
// rebuilt afterwards. It is recorded as it happens instead:
//
//   - EpochGovProposals is the epoch's proposals. At each close it is refilled
//     with every proposal still in its voting period (those overlap the next
//     epoch's first block), and a proposal that enters its voting period during
//     the epoch is added by AfterProposalDeposit, the hook x/gov fires right
//     after the deposit that activates it.
//   - GovVotes is every vote by an account that is a validator operator, written
//     by AfterProposalVote. It stands until the proposal leaves its voting
//     period: a vote cast in one epoch still counts in every later epoch the
//     proposal overlaps.
//
// A proposal x/gov no longer holds at the close (cancelled) leaves the epoch's
// denominator. A recorded vote on a proposal still in its voting period counts
// at the close only while x/gov still holds it: the expedited tally deletes
// every vote and can leave the proposal in its voting period as a regular one,
// and a vote cast again is recorded again. A proposal tallied during the epoch
// keeps the votes recorded before the tally, since x/gov deletes them at that
// tally. The hooks never fail a governance message: what cannot be recorded is
// logged.

// GovHooks records governance participation for the PS v2 governance signal.
type GovHooks struct{ k Keeper }

var _ govtypes.GovHooks = GovHooks{}

// GovHooks returns the keeper's x/gov hooks.
func (k Keeper) GovHooks() GovHooks { return GovHooks{k: k} }

// AfterProposalSubmission is a no-op: x/gov takes the initial deposit after it,
// through AddDeposit, which fires AfterProposalDeposit.
func (GovHooks) AfterProposalSubmission(context.Context, uint64) error { return nil }

// AfterProposalDeposit adds the proposal to the epoch's set when the deposit
// put it into its voting period.
func (h GovHooks) AfterProposalDeposit(ctx context.Context, proposalID uint64, _ sdk.AccAddress) error {
	if h.k.govKeeper() == nil {
		return nil
	}
	open, err := h.k.govKeeper().InVotingPeriod(ctx, proposalID)
	if err == nil && open {
		err = h.k.EpochGovProposals.Set(ctx, proposalID)
	}
	if err != nil {
		sdk.UnwrapSDKContext(ctx).Logger().Error("participation: proposal not recorded for the governance signal",
			"proposal_id", proposalID, "err", err)
	}
	return nil
}

// AfterProposalVote records the vote when the voter is a validator's operator
// account, and marks the proposal as overlapping the epoch.
func (h GovHooks) AfterProposalVote(ctx context.Context, proposalID uint64, voter sdk.AccAddress) error {
	if err := h.k.recordGovVote(ctx, proposalID, voter); err != nil {
		sdk.UnwrapSDKContext(ctx).Logger().Error("participation: vote not recorded for the governance signal",
			"proposal_id", proposalID, "voter", voter.String(), "err", err)
	}
	return nil
}

// AfterProposalFailedMinDeposit is a no-op: the proposal never reached voting.
func (GovHooks) AfterProposalFailedMinDeposit(context.Context, uint64) error { return nil }

// AfterProposalVotingPeriodEnded is a no-op: the record of the epoch keeps the
// proposal until the epoch closes.
func (GovHooks) AfterProposalVotingPeriodEnded(context.Context, uint64) error { return nil }

// recordGovVote writes the vote of a validator operator account. An account
// that is no validator's operator is not recorded.
func (k Keeper) recordGovVote(ctx context.Context, proposalID uint64, voter sdk.AccAddress) error {
	if k.validatorregistryKeeper == nil {
		return nil
	}
	valAddr := sdk.ValAddress(voter)
	_, found, err := k.validatorregistryKeeper.GetValidatorStatus(ctx, valAddr)
	if err != nil || !found {
		return err
	}
	if err := k.GovVotes.Set(ctx, collections.Join(proposalID, valAddr.Bytes())); err != nil {
		return err
	}
	return k.EpochGovProposals.Set(ctx, proposalID)
}

// RecordGovVote is recordGovVote for the v0.12.0 upgrade, which seeds the votes
// x/gov already holds on proposals still in their voting period.
func (k Keeper) RecordGovVote(ctx context.Context, proposalID uint64, voter sdk.AccAddress) error {
	return k.recordGovVote(ctx, proposalID, voter)
}

// govEpoch is the proposals that overlapped the epoch, ascending, without
// those x/gov no longer holds; open marks those still in their voting period
// at the close.
type govEpoch struct {
	ids  []uint64
	open map[uint64]bool
}

// epochGovProposals reads the epoch's proposals at the close.
func (k Keeper) epochGovProposals(ctx context.Context) (govEpoch, error) {
	g := govEpoch{open: map[uint64]bool{}}
	err := k.EpochGovProposals.Walk(ctx, nil, func(id uint64) (bool, error) {
		if k.govKeeper() != nil {
			ok, err := k.govKeeper().ProposalExists(ctx, id)
			if err != nil {
				return true, err
			}
			if !ok {
				return false, nil
			}
			if g.open[id], err = k.govKeeper().InVotingPeriod(ctx, id); err != nil {
				return true, err
			}
		}
		g.ids = append(g.ids, id)
		return false, nil
	})
	return g, err
}

// govVoted counts the proposals of the epoch the validator has a recorded vote
// on; on a proposal still in its voting period the vote counts only while x/gov
// holds it.
func (k Keeper) govVoted(ctx context.Context, g govEpoch, valAddr sdk.ValAddress) (uint64, error) {
	var n uint64
	for _, id := range g.ids {
		ok, err := k.GovVotes.Has(ctx, collections.Join(id, valAddr.Bytes()))
		if err != nil {
			return 0, err
		}
		if ok && g.open[id] {
			if ok, err = k.govKeeper().HasVote(ctx, id, sdk.AccAddress(valAddr)); err != nil {
				return 0, err
			}
		}
		if ok {
			n++
		}
	}
	return n, nil
}

// rollGovEpoch closes the epoch's governance record: the proposals still in
// their voting period become the next epoch's set, and the votes on every
// other proposal are dropped, since no later epoch can count them; so is a
// vote x/gov no longer holds on a proposal still open.
func (k Keeper) rollGovEpoch(ctx context.Context) error {
	if err := k.EpochGovProposals.Clear(ctx, nil); err != nil {
		return err
	}
	open := map[uint64]bool{}
	if k.govKeeper() != nil {
		ids, err := k.govKeeper().VotingPeriodProposalIDs(ctx)
		if err != nil {
			return err
		}
		for _, id := range ids {
			open[id] = true
			if err := k.EpochGovProposals.Set(ctx, id); err != nil {
				return err
			}
		}
	}
	var stale []collections.Pair[uint64, []byte]
	if err := k.GovVotes.Walk(ctx, nil, func(key collections.Pair[uint64, []byte]) (bool, error) {
		held := open[key.K1()]
		if held {
			var err error
			if held, err = k.govKeeper().HasVote(ctx, key.K1(), sdk.AccAddress(key.K2())); err != nil {
				return true, err
			}
		}
		if !held {
			stale = append(stale, key)
		}
		return false, nil
	}); err != nil {
		return err
	}
	for _, key := range stale {
		if err := k.GovVotes.Remove(ctx, key); err != nil {
			return err
		}
	}
	return nil
}

// govView adapts the x/gov keeper to types.GovKeeper.
type govView struct{ k *govkeeper.Keeper }

// NewGovView is the x/gov keeper as the governance signal reads it. A nil
// keeper gives a nil view.
func NewGovView(k *govkeeper.Keeper) types.GovKeeper {
	if k == nil {
		return nil
	}
	return govView{k: k}
}

func (g govView) InVotingPeriod(ctx context.Context, id uint64) (bool, error) {
	return g.k.VotingPeriodProposals.Has(ctx, id)
}

func (g govView) ProposalExists(ctx context.Context, id uint64) (bool, error) {
	return g.k.Proposals.Has(ctx, id)
}

func (g govView) HasVote(ctx context.Context, id uint64, voter sdk.AccAddress) (bool, error) {
	return g.k.Votes.Has(ctx, collections.Join(id, voter))
}

func (g govView) VotingPeriodProposalIDs(ctx context.Context) ([]uint64, error) {
	var ids []uint64
	err := g.k.VotingPeriodProposals.Walk(ctx, nil, func(id uint64, _ []byte) (bool, error) {
		ids = append(ids, id)
		return false, nil
	})
	return ids, err
}
