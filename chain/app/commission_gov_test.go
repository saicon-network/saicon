package app

import (
	"testing"

	sdk "github.com/cosmos/cosmos-sdk/types"
	govv1 "github.com/cosmos/cosmos-sdk/x/gov/types/v1"
	"github.com/stretchr/testify/require"
)

// A proposal whose first message narrows the range (and
// clamps) and whose second message fails leaves no clamp and no event behind.
func TestCommissionFailedProposalLeavesNoClampBehind(t *testing.T) {
	c := commissionChain(t)
	c.fundGov()
	before := c.commissionOf(c.vals[0].val)
	status, log, evs := c.runGovProposal(c.stakingFloorMsg(pct(8)), c.ceilingMsg(pct(4)))
	t.Logf("status=%s log=%s clamp events=%d", status, log, len(clampEventsIn(evs)))
	require.Equal(t, govv1.StatusFailed, status)
	require.Empty(t, clampEventsIn(evs))
	require.Equal(t, before, c.commissionOf(c.vals[0].val))
	floor, ceiling, err := c.app.StakeengineKeeper.CommissionBounds(c.ctx())
	require.NoError(t, err)
	require.True(t, floor.Equal(pct(5)) && ceiling.Equal(pct(20)))
}

// A floor change wrapped in authz.MsgExec, 1 and 8 levels deep, inside a gov
// proposal: the guard has no depth limit and still refuses / clamps.
func TestCommissionGovMsgExecNestedFloorChange(t *testing.T) {
	c := commissionChain(t)
	c.fundGov()
	for _, depth := range []int{1, 8} {
		var bad sdk.Msg = nestExec(c.govAddr(), c.stakingFloorMsg(pct(16)), depth)
		status, log, _ := c.runGovProposal(bad)
		t.Logf("depth %d floor 16%%: status=%s log=%s", depth, status, log)
		require.Equal(t, govv1.StatusFailed, status)
		require.Contains(t, log, "min_commission_rate must be within")
	}
	status, log, evs := c.runGovProposal(nestExec(c.govAddr(), c.stakingFloorMsg(pct(8)), 8))
	t.Logf("depth 8 floor 8%%: status=%s log=%s clamp events=%d", status, log, len(clampEventsIn(evs)))
	require.Equal(t, govv1.StatusPassed, status)
	require.Len(t, clampEventsIn(evs), 3)
	msg, broken := c.app.StakeengineKeeper.CommissionInvariant(c.ctx())
	require.False(t, broken, msg)
}
