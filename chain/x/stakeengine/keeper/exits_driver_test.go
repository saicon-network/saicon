package keeper_test

import (
	"testing"

	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/stretchr/testify/require"

	vrkeeper "github.com/saicon-network/saicon/chain/x/validatorregistry/keeper"
	vrtypes "github.com/saicon-network/saicon/chain/x/validatorregistry/types"
)

// The exits due at x/participation's epoch boundary b — the heights
// MaybeRecomputeCaps uses — are carried out in BeginBlock of b+1, and never
// from EndBlock; with epochs off, every block's BeginBlock carries out the
// requests made before it (ADR-0017).
func TestBeginBlockDrivesExitsAfterTheBoundary(t *testing.T) {
	f := hookFixture(t)
	for _, h := range []int64{1, 2, 99, 100, 101, 102, 199, 200, 201} {
		ctx := f.ctx.WithBlockHeight(h)
		require.NoError(t, f.k.OpenBeginBlockWindow(ctx))
		require.NoError(t, f.k.BeginBlock(ctx))
		require.NoError(t, f.k.EndBlock(ctx))
	}
	require.Equal(t, [][2]int64{{101, 100}, {201, 200}}, f.reg.exitsAt)

	f.reg.exitsAt = nil
	f.part.epochLen = 0
	for _, h := range []int64{2, 3} {
		require.NoError(t, f.k.BeginBlock(f.ctx.WithBlockHeight(h)))
		require.NoError(t, f.k.EndBlock(f.ctx.WithBlockHeight(h)))
	}
	require.Equal(t, [][2]int64{{2, 2}, {3, 3}}, f.reg.exitsAt)
}

// The exits run after BeginBlock closed the backstop's window, so the exit's
// undelegation goes through the staking hooks awake, as a transaction's would:
// inside ProcessExits a withdrawal inside the lock-up is refused again.
func TestBeginBlockClosesTheWindowBeforeTheExits(t *testing.T) {
	f := hookFixture(t)
	op := sdk.AccAddress(val(2))
	require.NoError(t, f.grow(t, op, val(2), nscn(1_000), true))
	f.reg.locked[string(val(2))] = true
	f.ctx = f.ctx.WithBlockHeight(101)
	require.NoError(t, f.k.OpenBeginBlockWindow(f.ctx))
	var during error
	f.reg.onExits = func() { during = f.shrink(t, op, val(2), nscn(100), false) }
	require.NoError(t, f.k.BeginBlock(f.ctx))
	require.Len(t, f.reg.exitsAt, 1)
	require.ErrorIs(t, during, vrtypes.ErrLockupActive, "the backstop is awake when the exits run")
}

// The hook backstop (gov / group / ICA paths, no ante): a live validator's
// operator cannot withdraw all of its own stake; the boundary's own
// undelegation, marked WithExitInProgress, passes.
func TestHookRefusesAFullOwnWithdrawalOutsideTheBoundary(t *testing.T) {
	f := hookFixture(t)
	op := acc(2)
	f.reg.exitOnly[string(val(2))] = true
	err := f.shrink(t, op, val(2), nscn(2_000), true)
	require.ErrorIs(t, err, vrtypes.ErrExitNotPossible)

	marked := f.ctx
	f.ctx = vrkeeper.WithExitInProgress(f.ctx, val(2))
	require.NoError(t, f.shrink(t, op, val(2), nscn(2_000), true))
	f.ctx = marked
}

// A validator whose exit is pending takes no queued stake; its entry waits.
func TestFillQueue_SkipsAPendingExit(t *testing.T) {
	f := newFixture(t)
	f.staking.addValidator(val(3), nscn(10_000))
	f.caps(t)
	f.reg.pending[string(val(3))] = true
	id, err := f.k.Enqueue(f.ctx, acc(1), val(3), nscn(1_000))
	require.NoError(t, err)
	require.NoError(t, f.k.FillQueue(f.ctx))
	e, ok := f.entry(t, id)
	require.True(t, ok)
	require.Equal(t, nscn(1_000), e.Amount, "the entry keeps its place")
	f.requireV10(t)
}
