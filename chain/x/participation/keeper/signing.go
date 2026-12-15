package keeper

import (
	"context"
	"errors"

	"cosmossdk.io/collections"
	"cosmossdk.io/core/comet"
	"cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"
)

// RecordEpochVotes tallies one block's precommit votes into the current-epoch
// per-validator counters. For each vote: resolve the consensus address to a
// validator operator via the staking keeper (skip + debug-log if unknown), then
// bump EpochBlocksSigned if the validator committed, else EpochBlocksMissed.
//
// It also adds each voter's share of the commit's voting power, power / total
// over every vote in it, absent ones included, to EpochProposerTurns: the
// proposer turns proportional selection gives it for this block (PS v2 block
// quality, S11 ruling 1). The commit is the one the block carries, so its set is
// the one that signed the block before; CometBFT applies a validator update two
// blocks after x/staking returns it, so the two sets differ only around a set
// change.
//
// The first commit of the epoch that includes a validator records the block's
// height in EpochFirstCommit; ComputeEpoch compares the blocks since then with
// the validator's observations to tell whether it was missing from a commit in
// between (it left the set and entered it again, S11 review).
func (k Keeper) RecordEpochVotes(ctx context.Context, votes []comet.VoteInfo) error {
	sdkCtx := sdk.UnwrapSDKContext(ctx)
	total := math.ZeroInt()
	for _, v := range votes {
		if p := v.Validator().Power(); p > 0 {
			total = total.Add(math.NewInt(p))
		}
	}
	totalDec := math.LegacyNewDecFromInt(total)
	for _, v := range votes {
		consAddr := sdk.ConsAddress(v.Validator().Address())

		val, err := k.stakingKeeper.GetValidatorByConsAddr(ctx, consAddr)
		if err != nil {
			sdkCtx.Logger().Debug(
				"RecordEpochVotes: validator not found by cons addr, skipping",
				"cons_addr", consAddr.String(),
				"error", err,
			)
			continue
		}

		valAddr, err := sdk.ValAddressFromBech32(val.GetOperator())
		if err != nil {
			sdkCtx.Logger().Debug(
				"RecordEpochVotes: invalid operator address, skipping",
				"operator", val.GetOperator(),
				"error", err,
			)
			continue
		}

		seen, err := k.EpochFirstCommit.Has(ctx, valAddr.Bytes())
		if err != nil {
			return err
		}
		if !seen {
			if err := k.EpochFirstCommit.Set(ctx, valAddr.Bytes(), uint64(sdkCtx.BlockHeight())); err != nil {
				return err
			}
		}

		if v.GetBlockIDFlag() == comet.BlockIDFlagCommit {
			if err := incr(ctx, k.EpochBlocksSigned, valAddr.Bytes()); err != nil {
				return err
			}
		} else {
			if err := incr(ctx, k.EpochBlocksMissed, valAddr.Bytes()); err != nil {
				return err
			}
		}

		if p := v.Validator().Power(); p > 0 && total.IsPositive() {
			share := math.LegacyNewDec(p).Quo(totalDec)
			if err := addTurns(ctx, k.EpochProposerTurns, valAddr.Bytes(), share); err != nil {
				return err
			}
		}
	}
	return nil
}

// RecordProposer counts one proposed block for the validator whose consensus
// address the block header names as proposer (PS v2 block quality, S11 ruling
// 1). An address no validator holds is skipped and debug-logged, as
// RecordEpochVotes skips an unknown voter.
func (k Keeper) RecordProposer(ctx context.Context, proposer []byte) error {
	if len(proposer) == 0 {
		return nil
	}
	val, err := k.stakingKeeper.GetValidatorByConsAddr(ctx, sdk.ConsAddress(proposer))
	if err != nil {
		sdk.UnwrapSDKContext(ctx).Logger().Debug(
			"RecordProposer: validator not found by cons addr, skipping",
			"cons_addr", sdk.ConsAddress(proposer).String(), "error", err)
		return nil
	}
	valAddr, err := sdk.ValAddressFromBech32(val.GetOperator())
	if err != nil {
		sdk.UnwrapSDKContext(ctx).Logger().Debug(
			"RecordProposer: invalid operator address, skipping",
			"operator", val.GetOperator(), "error", err)
		return nil
	}
	return incr(ctx, k.EpochBlocksProposed, valAddr.Bytes())
}

// addTurns adds share to a validator's expected proposer turns. A missing
// entry is 0.
func addTurns(ctx context.Context, m collections.Map[[]byte, math.LegacyDec], addr []byte, share math.LegacyDec) error {
	cur, err := m.Get(ctx, addr)
	if err != nil {
		if !errors.Is(err, collections.ErrNotFound) {
			return err
		}
		cur = math.LegacyZeroDec()
	}
	return m.Set(ctx, addr, cur.Add(share))
}

// incr atomically increments a uint64 counter in the given Map for the
// provided key. A missing entry (ErrNotFound) is treated as 0.
func incr(ctx context.Context, m collections.Map[[]byte, uint64], addr []byte) error {
	cur, err := m.Get(ctx, addr)
	if err != nil {
		if !errors.Is(err, collections.ErrNotFound) {
			return err
		}
		cur = 0
	}
	return m.Set(ctx, addr, cur+1)
}

// epochUptime returns the current-epoch uptime fraction for a validator:
// signed/(signed+missed), clamped to [0,1]. With no observation this epoch
// (total==0) it returns 0: nothing was signed. Until S11 that case read 1 ("the
// benefit of the doubt"); ComputeEpoch now treats it as missing telemetry,
// graced on the first epoch of a run and scored 0 after (ADR-0009 §3).
func (k Keeper) epochUptime(ctx context.Context, valAddr sdk.ValAddress) (uptime math.LegacyDec, signed, missed uint64, err error) {
	signed, err = k.EpochBlocksSigned.Get(ctx, valAddr.Bytes())
	if err != nil {
		if !errors.Is(err, collections.ErrNotFound) {
			return math.LegacyZeroDec(), 0, 0, err
		}
		signed = 0
	}

	missed, err = k.EpochBlocksMissed.Get(ctx, valAddr.Bytes())
	if err != nil {
		if !errors.Is(err, collections.ErrNotFound) {
			return math.LegacyZeroDec(), 0, 0, err
		}
		missed = 0
	}

	total := signed + missed
	if total == 0 {
		// Missing telemetry: ComputeEpoch decides what it means.
		return math.LegacyZeroDec(), 0, 0, nil
	}

	uptime = math.LegacyNewDec(int64(signed)).Quo(math.LegacyNewDec(int64(total)))
	// Defensive clamp to [0,1].
	if uptime.IsNegative() {
		uptime = math.LegacyZeroDec()
	}
	if uptime.GT(math.LegacyOneDec()) {
		uptime = math.LegacyOneDec()
	}
	return uptime, signed, missed, nil
}

// ResetEpochCounters clears the per-validator epoch tallies: signed, missed,
// proposed, expected turns and the height of the first commit. Called at the end of ComputeEpoch so the next
// epoch starts from zero.
func (k Keeper) ResetEpochCounters(ctx context.Context) error {
	if err := k.EpochBlocksSigned.Clear(ctx, nil); err != nil {
		return err
	}
	if err := k.EpochBlocksMissed.Clear(ctx, nil); err != nil {
		return err
	}
	if err := k.EpochBlocksProposed.Clear(ctx, nil); err != nil {
		return err
	}
	if err := k.EpochFirstCommit.Clear(ctx, nil); err != nil {
		return err
	}
	return k.EpochProposerTurns.Clear(ctx, nil)
}
