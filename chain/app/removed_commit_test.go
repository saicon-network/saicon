package app

import (
	"testing"
	"time"

	"cosmossdk.io/math"
	abci "github.com/cometbft/cometbft/abci/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	auth "github.com/cosmos/cosmos-sdk/x/auth/types"
	staking "github.com/cosmos/cosmos-sdk/x/staking/types"
	sel "github.com/saicon-network/saicon/chain/x/selection/types"
	"github.com/stretchr/testify/require"
)

// Keep the replay's actual decided commit, even after staking removes the validator.
func TestRemovedCommitReader(t *testing.T) {
	for _, failure := range []bool{false, true} {
		name := "long_interval"
		if failure {
			name = "both_steps_fail"
		}
		t.Run(name, func(t *testing.T) {
			c := newTestChain(t, withFastRounds(), withDoubleSignReady())
			c.comet.signing = true
			c.nextBlock(61 * dayS12)
			op := c.vals[2]
			t0 := c.requestExit(op)
			c.runTo(t0 - 1)
			if failure {
				// Inject failures in the full step and eject-only respectively.
				require.NoError(t, c.app.SelectionKeeper.Params.Remove(c.ctx()))
				row, err := c.app.SelectionLedger.Mirror.Get(c.ctx(), op.val)
				require.NoError(t, err)
				row.PubKey = []byte{255}
				require.NoError(t, c.app.SelectionLedger.Mirror.Set(c.ctx(), op.val, row))
			}
			block := c.nextBlock(time.Second)
			require.True(t, c.exitOf(op.val).IsEffective())
			if failure {
				requireOnlyOne(t, block, sel.EventTypeStepFailed)
				require.Empty(t, block.ValidatorUpdates)
				for i := 0; i < 21; i++ {
					r := c.nextBlock(dayS12)
					requireOnlyOne(t, r, sel.EventTypeStepFailed)
					require.Empty(t, r.ValidatorUpdates)
				}
			} else {
				c.nextBlock(22 * dayS12)
			}
			_, err := c.app.StakingKeeper.GetValidator(c.ctx(), op.val)
			require.ErrorIs(t, err, staking.ErrNoValidatorFound)
			ctx := c.ctx()
			require.False(t, c.app.DistrKeeper.HasExternalCommunityPool())
			fee := scnCoin(11)
			require.NoError(t, c.app.BankKeeper.SendCoinsFromAccountToModule(ctx, c.delegators[0].addr, auth.FeeCollectorName, sdk.NewCoins(fee)))
			tax, err := c.app.DistrKeeper.GetCommunityTax(ctx)
			require.NoError(t, err)
			pool, err := c.app.DistrKeeper.FeePool.Get(ctx)
			require.NoError(t, err)
			before := []math.LegacyDec{c.outstanding(ctx, 0), c.outstanding(ctx, 1)}
			offset := func(i int) int64 {
				info, err := c.app.SlashingKeeper.GetValidatorSigningInfo(c.ctx(), sdk.ConsAddress(c.consKeys[i].PubKey().Address()))
				require.NoError(t, err)
				return info.IndexOffset
			}
			offsets := []int64{offset(0), offset(1)}
			commit, proposer := c.lastCommit()
			require.Len(t, commit.Votes, 3)
			res, err := c.app.FinalizeBlock(&abci.RequestFinalizeBlock{Height: c.height + 1, Time: c.time.Add(time.Second), DecidedLastCommit: commit, ProposerAddress: proposer})
			t.Logf("T0=%d, height=%d, votes=%d, FinalizeBlock=%v", t0, c.height+1, len(commit.Votes), err)
			require.NoError(t, err)
			requireOnlyOne(t, res, "removed_validator_vote")
			_, err = c.app.Commit()
			require.NoError(t, err)
			// Three equal powers. The two surviving validators keep exactly one
			// third each after tax. All remaining coins stay in the community pool.
			amount := math.LegacyNewDecFromInt(fee.Amount)
			share := amount.MulTruncate(math.LegacyOneDec().Sub(tax)).MulTruncate(math.LegacyOneDec().QuoInt64(3))
			for i, old := range before {
				require.Equal(t, offsets[i]+1, offset(i))
				require.Equal(t, share.String(), c.outstanding(c.ctx(), i).Sub(old).String())
			}
			after, err := c.app.DistrKeeper.FeePool.Get(c.ctx())
			require.NoError(t, err)
			require.Equal(t, amount.Sub(share.MulInt64(2)).String(), after.CommunityPool.AmountOf(fee.Denom).Sub(pool.CommunityPool.AmountOf(fee.Denom)).String())

		})
	}
}
