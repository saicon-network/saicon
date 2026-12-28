package app

import (
	"encoding/json"
	"os"
	"path"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"

	"cosmossdk.io/log"
	"cosmossdk.io/math"
	abci "github.com/cometbft/cometbft/abci/types"
	"github.com/cosmos/cosmos-sdk/codec"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/cosmos/cosmos-sdk/x/auth/ante"
	"github.com/cosmos/cosmos-sdk/x/authz"
	govv1 "github.com/cosmos/cosmos-sdk/x/gov/types/v1"
	"github.com/cosmos/cosmos-sdk/x/group"
	stakingtypes "github.com/cosmos/cosmos-sdk/x/staking/types"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/encoding/protowire"

	seante "github.com/saicon-network/saicon/chain/x/stakeengine/ante"
	stakeenginekeeper "github.com/saicon-network/saicon/chain/x/stakeengine/keeper"
	stakeenginetypes "github.com/saicon-network/saicon/chain/x/stakeengine/types"
)

// S11: validator commission within governed bounds. The floor is x/staking's
// min_commission_rate, the ceiling x/stakeengine's max_commission_rate. These
// tests take every path a commission can move by: a transaction (the ante), the
// message router with no guard (the staking hook), authz, a gov proposal (the
// router guard), the v0.12.0 upgrade and genesis.

func pct(n int64) math.LegacyDec { return math.LegacyNewDecWithPrec(n, 2) }

// commissionChain is a fresh chain with the v0.12.0 commission bounds in force:
// floor 5%, ceiling 20%. The harness validators charge 0%, so the upgrade
// function raises them to the floor.
func commissionChain(t *testing.T) *testChain {
	t.Helper()
	c := newTestChain(t)
	require.NoError(t, upgradeV0120Commission(c.ctx(), c.app))
	c.nextBlock(time.Second)
	floor, ceiling, err := c.app.StakeengineKeeper.CommissionBounds(c.ctx())
	require.NoError(t, err)
	require.Equal(t, pct(5), floor)
	require.Equal(t, pct(20), ceiling)
	return c
}

func createValidatorMsg(t *testing.T, op acct, cons string, rate, maxRate, maxChange math.LegacyDec) *stakingtypes.MsgCreateValidator {
	t.Helper()
	msg, err := stakingtypes.NewMsgCreateValidator(op.val.String(), newConsKey(cons).PubKey(), scnCoin(2_000),
		stakingtypes.Description{Moniker: cons}, stakingtypes.NewCommissionRates(rate, maxRate, maxChange), math.OneInt())
	require.NoError(t, err)
	return msg
}

func editCommissionMsg(v sdk.ValAddress, rate math.LegacyDec) *stakingtypes.MsgEditValidator {
	return stakingtypes.NewMsgEditValidator(v.String(), stakingtypes.Description{
		Moniker: stakingtypes.DoNotModifyDesc, Identity: stakingtypes.DoNotModifyDesc, Website: stakingtypes.DoNotModifyDesc,
		SecurityContact: stakingtypes.DoNotModifyDesc, Details: stakingtypes.DoNotModifyDesc,
	}, &rate, nil)
}

func (c *testChain) validatorExists(v sdk.ValAddress) bool {
	_, err := c.app.StakingKeeper.GetValidator(c.ctx(), v)
	return err == nil
}

func (c *testChain) commissionOf(v sdk.ValAddress) stakingtypes.Commission {
	c.t.Helper()
	val, err := c.app.StakingKeeper.GetValidator(c.ctx(), v)
	require.NoError(c.t, err)
	return val.Commission
}

func requireCommission(t *testing.T, got stakingtypes.Commission, rate, maxRate, maxChange math.LegacyDec) {
	t.Helper()
	require.True(t, got.Rate.Equal(rate), "rate %s, want %s", got.Rate, rate)
	require.True(t, got.MaxRate.Equal(maxRate), "max rate %s, want %s", got.MaxRate, maxRate)
	require.True(t, got.MaxChangeRate.Equal(maxChange), "max change rate %s, want %s", got.MaxChangeRate, maxChange)
}

// requireCode checks a refused transaction's error by its registered code, not
// only its text.
func requireCode(t *testing.T, res *abci.ExecTxResult, codespace string, code uint32, text string) {
	t.Helper()
	require.Equal(t, codespace, res.Codespace, res.Log)
	require.Equal(t, code, res.Code, res.Log)
	require.Contains(t, res.Log, text)
}

func clampEventsIn(evs []abci.Event) []map[string]string {
	var out []map[string]string
	for _, e := range evs {
		if e.Type != stakeenginetypes.EventTypeCommissionClamped {
			continue
		}
		m := map[string]string{}
		for _, a := range e.Attributes {
			m[a.Key] = a.Value
		}
		out = append(out, m)
	}
	return out
}

// runGovProposal is runProposal for a chain that runs several proposals: it
// reads the proposal's id, and returns the events of the block that executed it.
func (c *testChain) runGovProposal(msgs ...sdk.Msg) (govv1.ProposalStatus, string, []abci.Event) {
	c.t.Helper()
	ctx := c.ctx()
	params, err := c.app.GovKeeper.Params.Get(ctx)
	require.NoError(c.t, err)
	id, err := c.app.GovKeeper.ProposalID.Peek(ctx)
	require.NoError(c.t, err)

	submit, err := govv1.NewMsgSubmitProposal(msgs, params.MinDeposit, c.delegators[0].addr.String(),
		"", "S11 commission", "S11 commission", false)
	require.NoError(c.t, err)
	res := c.deliverTx(c.delegators[0], submit)
	require.Equal(c.t, uint32(0), res.Code, res.Log)

	var votes [][]byte
	for _, v := range c.vals {
		votes = append(votes, c.signedTx(v, govv1.NewMsgVote(v.addr, id, govv1.OptionYes, "")))
	}
	for _, r := range c.nextBlock(time.Second, votes...).TxResults {
		require.Equal(c.t, uint32(0), r.Code, r.Log)
	}
	end := c.nextBlock(30 * time.Second)

	p, err := c.app.GovKeeper.Proposals.Get(c.ctx(), id)
	require.NoError(c.t, err)
	return p.Status, p.FailedReason, end.Events
}

func (c *testChain) stakingFloorMsg(floor math.LegacyDec) *stakingtypes.MsgUpdateParams {
	c.t.Helper()
	p, err := c.app.StakingKeeper.GetParams(c.ctx())
	require.NoError(c.t, err)
	p.MinCommissionRate = floor
	return &stakingtypes.MsgUpdateParams{Authority: c.govAddr().String(), Params: p}
}

func (c *testChain) ceilingMsg(ceiling math.LegacyDec) *stakeenginetypes.MsgUpdateParams {
	c.t.Helper()
	p, err := c.app.StakeengineKeeper.Params.Get(c.ctx())
	require.NoError(c.t, err)
	p.MaxCommissionRate = ceiling
	return &stakeenginetypes.MsgUpdateParams{Authority: c.govAddr().String(), Params: p}
}

// ---- create ---------------------------------------------------------------------

// A transaction: below the floor is x/staking's own refusal; above the ceiling,
// for the rate or for the max rate, the ante's; at the floor and at the ceiling a
// validator is created.
func TestCreateValidatorTxMeetsTheCommissionBounds(t *testing.T) {
	c := commissionChain(t)
	e, f := c.delegators[1], c.delegators[2]

	res := c.deliverTx(e, createValidatorMsg(t, e, "E", pct(4), pct(20), pct(1)))
	requireCode(t, res, stakingtypes.ModuleName, stakingtypes.ErrCommissionLTMinRate.ABCICode(),
		"cannot set validator commission to less than minimum rate of 0.050000000000000000")

	res = c.deliverTx(e, createValidatorMsg(t, e, "E", pct(21), pct(25), pct(1)))
	requireCode(t, res, stakeenginetypes.ModuleName, 1116,
		"commission rate 0.210000000000000000 is above the commission ceiling 0.200000000000000000; see saicond q stakeengine commission-bounds")

	res = c.deliverTx(e, createValidatorMsg(t, e, "E", pct(10), pct(21), pct(1)))
	requireCode(t, res, stakeenginetypes.ModuleName, 1117,
		"commission max rate 0.210000000000000000 is above the commission ceiling 0.200000000000000000; declare a max rate at or below it")
	require.False(t, c.validatorExists(e.val), "every refused create changed nothing")

	res = c.deliverTx(e, createValidatorMsg(t, e, "E", pct(5), pct(20), pct(1)))
	require.Equal(t, uint32(0), res.Code, res.Log)
	requireCommission(t, c.commissionOf(e.val), pct(5), pct(20), pct(1))

	res = c.deliverTx(f, createValidatorMsg(t, f, "F", pct(20), pct(20), pct(20)))
	require.Equal(t, uint32(0), res.Code, res.Log)
	requireCommission(t, c.commissionOf(f.val), pct(20), pct(20), pct(20))
}

// The message router with no guard in front, the way a path that bypasses both
// the ante and the guard would deliver it: the staking hook, which reads the
// stored validator, refuses the same creates.
func TestCreateValidatorThroughTheRouterMeetsTheCommissionBounds(t *testing.T) {
	c := commissionChain(t)
	e := c.delegators[1]
	ctx := c.ctx()

	require.ErrorIs(t, c.deliverViaRouter(ctx, createValidatorMsg(t, e, "E", pct(21), pct(25), pct(1))),
		stakeenginetypes.ErrCommissionAboveCeiling)
	require.ErrorIs(t, c.deliverViaRouter(ctx, createValidatorMsg(t, e, "E", pct(10), pct(21), pct(1))),
		stakeenginetypes.ErrMaxCommissionAboveCeiling)
	require.ErrorIs(t, c.deliverViaRouter(ctx, createValidatorMsg(t, e, "E", pct(4), pct(20), pct(1))),
		stakingtypes.ErrCommissionLTMinRate)
	require.NoError(t, c.deliverViaRouter(ctx, createValidatorMsg(t, e, "E", pct(20), pct(20), pct(1))))
}

// ---- edit -----------------------------------------------------------------------

// validatorE creates validator E (delegator 1) at the floor, max rate at the
// ceiling and a max change rate that lets one edit cross the whole range, then
// steps past x/staking's 24-hour wait between commission changes.
func validatorE(t *testing.T, c *testChain) acct {
	t.Helper()
	e := c.delegators[1]
	res := c.deliverTx(e, createValidatorMsg(t, e, "E", pct(5), pct(20), pct(20)))
	require.Equal(t, uint32(0), res.Code, res.Log)
	c.nextBlock(25 * time.Hour)
	return e
}

func TestEditValidatorTxMeetsTheCommissionBounds(t *testing.T) {
	c := commissionChain(t)
	e := validatorE(t, c)

	res := c.deliverTx(e, editCommissionMsg(e.val, pct(4)))
	requireCode(t, res, "sdk", 18, "commission rate cannot be less than the min commission rate 0.050000000000000000")

	// x/staking alone would answer "commission cannot be more than the max rate";
	// the ante names the ceiling.
	res = c.deliverTx(e, editCommissionMsg(e.val, pct(21)))
	requireCode(t, res, stakeenginetypes.ModuleName, 1116, "commission rate 0.210000000000000000 is above the commission ceiling")
	requireCommission(t, c.commissionOf(e.val), pct(5), pct(20), pct(20))

	res = c.deliverTx(e, editCommissionMsg(e.val, pct(20)))
	require.Equal(t, uint32(0), res.Code, res.Log)
	require.True(t, c.commissionOf(e.val).Rate.Equal(pct(20)), "at the ceiling")

	c.nextBlock(25 * time.Hour)
	res = c.deliverTx(e, editCommissionMsg(e.val, pct(5)))
	require.Equal(t, uint32(0), res.Code, res.Log)
	require.True(t, c.commissionOf(e.val).Rate.Equal(pct(5)), "at the floor")
}

// With no guard and no ante, an edit above the ceiling still fails: a
// validator's max rate is never above the ceiling, and x/staking refuses a rate
// above the max rate.
func TestEditAboveTheCeilingThroughTheRouterMeetsTheMaxRate(t *testing.T) {
	c := commissionChain(t)
	e := validatorE(t, c)
	require.ErrorIs(t, c.deliverViaRouter(c.ctx(), editCommissionMsg(e.val, pct(21))), stakingtypes.ErrCommissionGTMaxRate)
}

// ---- authz ----------------------------------------------------------------------

// grantEdit lets delegator 2 edit E's commission through authz.
func grantEdit(t *testing.T, c *testChain, e acct) acct {
	t.Helper()
	g := c.delegators[2]
	exp := c.time.Add(365 * 24 * time.Hour)
	grant, err := authz.NewMsgGrant(e.addr, g.addr,
		authz.NewGenericAuthorization(sdk.MsgTypeURL(&stakingtypes.MsgEditValidator{})), &exp)
	require.NoError(t, err)
	res := c.deliverTx(e, grant)
	require.Equal(t, uint32(0), res.Code, res.Log)
	return g
}

func nestExec(grantee sdk.AccAddress, msg sdk.Msg, depth int) sdk.Msg {
	for i := 0; i < depth; i++ {
		exec := authz.NewMsgExec(grantee, []sdk.Msg{msg})
		msg = &exec
	}
	return msg
}

// In a transaction the ante unwraps authz.MsgExec, and fails closed past its
// depth; through the router, x/authz dispatches with the guarded router.
func TestAuthzWrappedEditsMeetTheCeiling(t *testing.T) {
	c := commissionChain(t)
	e := validatorE(t, c)
	g := grantEdit(t, c, e)

	res := c.deliverTx(g, nestExec(g.addr, editCommissionMsg(e.val, pct(21)), 1))
	requireCode(t, res, stakeenginetypes.ModuleName, 1116, "commission rate 0.210000000000000000 is above the commission ceiling")
	res = c.deliverTx(g, nestExec(g.addr, editCommissionMsg(e.val, pct(21)), 5))
	requireCode(t, res, stakeenginetypes.ModuleName, 1116, "commission rate 0.210000000000000000 is above the commission ceiling")
	// Past depth 5 the chain refuses even an edit inside the bounds. The lock-up
	// decorator, the first in the chain to unwrap, refuses it before the
	// commission decorator, which fails closed at the same depth on its own
	// (x/stakeengine/ante TestCommission_AuthzNestingFailsClosed).
	res = c.deliverTx(g, nestExec(g.addr, editCommissionMsg(e.val, pct(6)), 6))
	require.NotEqual(t, uint32(0), res.Code)
	require.Contains(t, res.Log, "authz.MsgExec nested beyond depth 5")
	require.True(t, c.commissionOf(e.val).Rate.Equal(pct(5)))

	// The raw router has no guard, but x/authz holds the guarded one.
	err := c.deliverViaRouter(c.ctx(), nestExec(g.addr, editCommissionMsg(e.val, pct(21)), 1))
	require.ErrorIs(t, err, stakeenginetypes.ErrCommissionAboveCeiling)

	res = c.deliverTx(g, nestExec(g.addr, editCommissionMsg(e.val, pct(6)), 1))
	require.Equal(t, uint32(0), res.Code, res.Log)
	require.True(t, c.commissionOf(e.val).Rate.Equal(pct(6)))
}

// ---- governance -----------------------------------------------------------------

// Governance moves the floor and the ceiling, each only inside its limits and
// never past the other; a move that narrows the range clamps every validator
// into it in the executing block, with an event each.
func TestGovProposalsMoveTheCommissionBoundsOnlyWithinTheirLimits(t *testing.T) {
	c := commissionChain(t)

	status, reason, _ := c.runGovProposal(c.stakingFloorMsg(pct(16)))
	require.Equal(t, govv1.StatusFailed, status)
	require.Contains(t, reason, "min_commission_rate must be within [0, 0.150000000000000000], got 0.160000000000000000")

	for _, bad := range []math.LegacyDec{pct(26), pct(4)} {
		status, reason, _ = c.runGovProposal(c.ceilingMsg(bad))
		require.Equal(t, govv1.StatusFailed, status, bad.String())
		require.Contains(t, reason, "max_commission_rate must be within [0.050000000000000000, 0.250000000000000000]")
	}

	status, reason, evs := c.runGovProposal(c.ceilingMsg(pct(10)))
	require.Equal(t, govv1.StatusPassed, status, reason)
	clamps := clampEventsIn(evs)
	require.Len(t, clamps, len(c.vals), "each validator's max rate came down to the new ceiling")
	for _, v := range c.vals {
		requireCommission(t, c.commissionOf(v.val), pct(5), pct(10), pct(1))
	}
	require.Equal(t, stakeenginetypes.ClampReasonGovernance, clamps[0][stakeenginetypes.AttributeKeyReason])
	require.Equal(t, pct(20).String(), clamps[0][stakeenginetypes.AttributeKeyMaxRateBefore])
	require.Equal(t, pct(10).String(), clamps[0][stakeenginetypes.AttributeKeyMaxRate])

	status, reason, _ = c.runGovProposal(c.stakingFloorMsg(pct(12)))
	require.Equal(t, govv1.StatusFailed, status)
	require.Contains(t, reason, "min_commission_rate 0.120000000000000000 is above the commission ceiling 0.100000000000000000")

	status, reason, evs = c.runGovProposal(c.stakingFloorMsg(pct(8)))
	require.Equal(t, govv1.StatusPassed, status, reason)
	clamps = clampEventsIn(evs)
	require.Len(t, clamps, len(c.vals), "each validator's rate came up to the new floor")
	require.Equal(t, pct(5).String(), clamps[0][stakeenginetypes.AttributeKeyRateBefore])
	require.Equal(t, pct(8).String(), clamps[0][stakeenginetypes.AttributeKeyRate])
	for _, v := range c.vals {
		requireCommission(t, c.commissionOf(v.val), pct(8), pct(10), pct(1))
	}

	status, reason, _ = c.runGovProposal(c.ceilingMsg(pct(7)))
	require.Equal(t, govv1.StatusFailed, status)
	require.Contains(t, reason, "max_commission_rate 0.070000000000000000 is below the commission floor 0.080000000000000000")

	q, err := stakeenginekeeper.NewQueryServerImpl(c.app.StakeengineKeeper).CommissionBounds(c.ctx(), &stakeenginetypes.QueryCommissionBoundsRequest{})
	require.NoError(t, err)
	require.Equal(t, pct(8), q.MinCommissionRate)
	require.Equal(t, pct(10), q.MaxCommissionRate)
	require.Equal(t, pct(15), q.FloorLimit)
	require.Equal(t, pct(5), q.CeilingMin)
	require.Equal(t, pct(25), q.CeilingMax)
	msg, broken := c.app.StakeengineKeeper.CommissionInvariant(c.ctx())
	require.False(t, broken, msg)
}

// A validator created and edited by a gov proposal meets the same ceiling. The
// edit above the ceiling fails on the router guard's error, not on x/staking's
// own max-rate error: the guard sees it first.
func TestGovExecutedValidatorMessagesMeetTheCeiling(t *testing.T) {
	c := commissionChain(t)
	c.fundGov()
	gv := sdk.ValAddress(c.govAddr())
	gov := acct{addr: c.govAddr(), val: gv}

	status, reason, _ := c.runGovProposal(createValidatorMsg(t, gov, "G", pct(10), pct(21), pct(1)))
	require.Equal(t, govv1.StatusFailed, status)
	require.Contains(t, reason, "commission max rate 0.210000000000000000 is above the commission ceiling 0.200000000000000000")
	require.False(t, c.validatorExists(gv))

	status, reason, _ = c.runGovProposal(createValidatorMsg(t, gov, "G", pct(10), pct(20), pct(20)))
	require.Equal(t, govv1.StatusPassed, status, reason)
	c.nextBlock(25 * time.Hour)

	status, reason, _ = c.runGovProposal(editCommissionMsg(gv, pct(21)))
	require.Equal(t, govv1.StatusFailed, status)
	require.Contains(t, reason, "commission rate 0.210000000000000000 is above the commission ceiling 0.200000000000000000")

	status, reason, _ = c.runGovProposal(editCommissionMsg(gv, pct(4)))
	require.Equal(t, govv1.StatusFailed, status)
	require.Contains(t, reason, "commission rate cannot be less than the min commission rate 0.050000000000000000")

	status, reason, _ = c.runGovProposal(editCommissionMsg(gv, pct(20)))
	require.Equal(t, govv1.StatusPassed, status, reason)
	require.True(t, c.commissionOf(gv).Rate.Equal(pct(20)))
}

// ---- the v0.12.0 upgrade ----------------------------------------------------------

// stripProtoField drops every occurrence of field number n from a protobuf message.
func stripProtoField(t *testing.T, bz []byte, n protowire.Number) []byte {
	t.Helper()
	var out []byte
	for len(bz) > 0 {
		num, typ, l := protowire.ConsumeTag(bz)
		require.GreaterOrEqual(t, l, 0)
		v := protowire.ConsumeFieldValue(num, typ, bz[l:])
		require.GreaterOrEqual(t, v, 0)
		if num != n {
			out = append(out, bz[:l+v]...)
		}
		bz = bz[l+v:]
	}
	return out
}

// preV0120Stakeengine stores the stakeengine params as v0.11.x left them: the
// same bytes without field 14, max_commission_rate. Writing them through the
// collection would store a zero instead.
func preV0120Stakeengine(t *testing.T, c *testChain) {
	t.Helper()
	p, err := c.app.StakeengineKeeper.Params.Get(c.ctx())
	require.NoError(t, err)
	preV0120Raw(t, c, p)
}

// preV0120Raw stores p without field 14.
func preV0120Raw(t *testing.T, c *testChain, p stakeenginetypes.Params) {
	t.Helper()
	bz, err := c.app.AppCodec().Marshal(&p)
	require.NoError(t, err)
	c.ctx().KVStore(c.app.GetKey(stakeenginetypes.StoreKey)).Set(stakeenginetypes.ParamsKey.Bytes(), stripProtoField(t, bz, 14))
	p, err = c.app.StakeengineKeeper.Params.Get(c.ctx())
	require.NoError(t, err)
	require.True(t, p.MaxCommissionRate.IsNil(), "the stored params carry no ceiling")
}

func (c *testChain) setCommission(v sdk.ValAddress, rate, maxRate, maxChange math.LegacyDec) {
	c.t.Helper()
	ctx := c.ctx()
	val, err := c.app.StakingKeeper.GetValidator(ctx, v)
	require.NoError(c.t, err)
	val.Commission.CommissionRates = stakingtypes.NewCommissionRates(rate, maxRate, maxChange)
	require.NoError(c.t, c.app.StakingKeeper.SetValidator(ctx, val))
}

// The upgrade on a v0.11.x state: no ceiling, a 0% floor, validators below the
// floor (A), above the ceiling in everything (B) and in their max rate only (C),
// and one inside (D). The ceiling and the floor are written, each validator
// outside is clamped with an event, the update times are kept, and a second run
// changes nothing.
func TestUpgradeV0120CommissionSetsTheBoundsAndClampsEveryValidator(t *testing.T) {
	c := newTestChain(t)
	a, b, cv, d := c.vals[0].val, c.vals[1].val, c.vals[2].val, c.fourth.val
	require.NoError(t, c.createFourthValidator(c.ctx(), 2_000))
	c.setCommission(b, pct(30), pct(50), pct(40))
	c.setCommission(cv, pct(10), pct(100), pct(1))
	c.setCommission(d, pct(10), pct(20), pct(1))
	updated := map[string]time.Time{}
	for _, v := range []sdk.ValAddress{a, b, cv, d} {
		updated[v.String()] = c.commissionOf(v).UpdateTime
	}
	preV0120Stakeengine(t, c)
	c.nextBlock(time.Second)

	// Before the upgrade every check fails closed: a validator cannot be created.
	_, err := c.app.StakeengineKeeper.MaxCommissionRate(c.ctx())
	require.ErrorContains(t, err, "max_commission_rate is not set; the v0.12.0 upgrade sets it")
	e := c.delegators[1]
	require.ErrorContains(t, c.deliverViaRouter(c.ctx(), createValidatorMsg(t, e, "E", pct(10), pct(20), pct(1))),
		"max_commission_rate is not set")

	var logs strings.Builder
	ctx := c.ctx().WithLogger(log.NewLogger(&logs, log.ColorOption(false)))
	require.NoError(t, upgradeV0120Commission(ctx, c.app))

	floor, ceiling, err := c.app.StakeengineKeeper.CommissionBounds(c.ctx())
	require.NoError(t, err)
	require.Equal(t, pct(5), floor)
	require.Equal(t, pct(20), ceiling)
	requireCommission(t, c.commissionOf(a), pct(5), pct(20), pct(1))
	requireCommission(t, c.commissionOf(b), pct(20), pct(20), pct(20))
	requireCommission(t, c.commissionOf(cv), pct(10), pct(20), pct(1))
	requireCommission(t, c.commissionOf(d), pct(10), pct(20), pct(1))
	for _, v := range []sdk.ValAddress{a, b, cv, d} {
		require.Equal(t, updated[v.String()], c.commissionOf(v).UpdateTime, "%s: the 24-hour clock is not reset", v)
	}

	clamps := clampEventsIn(sdk.Events(ctx.EventManager().Events()).ToABCIEvents())
	require.Len(t, clamps, 3)
	byVal := map[string]map[string]string{}
	for _, m := range clamps {
		require.Equal(t, stakeenginetypes.ClampReasonUpgrade, m[stakeenginetypes.AttributeKeyReason])
		byVal[m[stakeenginetypes.AttributeKeyValidator]] = m
	}
	require.NotContains(t, byVal, d.String(), "a validator inside the bounds is not touched")
	require.Equal(t, map[string]string{
		stakeenginetypes.AttributeKeyValidator:           b.String(),
		stakeenginetypes.AttributeKeyReason:              stakeenginetypes.ClampReasonUpgrade,
		stakeenginetypes.AttributeKeyRateBefore:          pct(30).String(),
		stakeenginetypes.AttributeKeyRate:                pct(20).String(),
		stakeenginetypes.AttributeKeyMaxRateBefore:       pct(50).String(),
		stakeenginetypes.AttributeKeyMaxRate:             pct(20).String(),
		stakeenginetypes.AttributeKeyMaxChangeRateBefore: pct(40).String(),
		stakeenginetypes.AttributeKeyMaxChangeRate:       pct(20).String(),
	}, byVal[b.String()])
	require.Equal(t, pct(0).String(), byVal[a.String()][stakeenginetypes.AttributeKeyRateBefore])
	require.Equal(t, pct(100).String(), byVal[cv.String()][stakeenginetypes.AttributeKeyMaxRateBefore])

	out := logs.String()
	require.Contains(t, out, "v0.12.0: commission bounds in force")
	require.Contains(t, out, "floor=0.050000000000000000")
	require.Contains(t, out, "floor_before=0.000000000000000000")
	require.Contains(t, out, "ceiling=0.200000000000000000")
	require.Contains(t, out, "validators_clamped=3")

	logs.Reset()
	again := c.ctx().WithLogger(log.NewLogger(&logs, log.ColorOption(false)))
	require.NoError(t, upgradeV0120Commission(again, c.app))
	require.Empty(t, clampEventsIn(sdk.Events(again.EventManager().Events()).ToABCIEvents()), "a second run changes nothing")
	require.Contains(t, logs.String(), "validators_clamped=0")

	c.nextBlock(time.Second)
	require.NoError(t, c.deliverViaRouter(c.ctx(), createValidatorMsg(t, e, "E", pct(10), pct(20), pct(1))),
		"after the upgrade a validator inside the bounds is created")
}

// The upgrade function validates only what it writes: another v0.12.0 step that
// adds stakeengine params of its own may run before or after it.
func TestUpgradeV0120CommissionDoesNotDependOnTheOtherStakeengineParams(t *testing.T) {
	c := newTestChain(t)
	preV0120Stakeengine(t, c)
	ctx := c.ctx()
	p, err := c.app.StakeengineKeeper.Params.Get(ctx)
	require.NoError(t, err)
	p.EntityCapFraction = math.LegacyZeroDec() // a field another step has not set yet
	p.MaxCommissionRate = math.LegacyDec{}
	require.Error(t, p.Validate())
	preV0120Raw(t, c, p)

	require.NoError(t, upgradeV0120Commission(c.ctx(), c.app))
	got, err := c.app.StakeengineKeeper.Params.Get(c.ctx())
	require.NoError(t, err)
	require.Equal(t, pct(20), got.MaxCommissionRate)
	require.True(t, got.EntityCapFraction.IsZero(), "the other fields are left as they were")
}

// The floor the upgrade leaves: raised to 5% from below, kept inside [5%, 15%],
// brought down to the 15% limit from above.
func TestUpgradeV0120CommissionFloor(t *testing.T) {
	c := newTestChain(t)
	for _, tc := range []struct{ before, after math.LegacyDec }{
		{pct(0), pct(5)},
		{pct(3), pct(5)},
		{pct(5), pct(5)},
		{pct(8), pct(8)},
		{pct(15), pct(15)},
		{pct(30), pct(15)},
	} {
		ctx, _ := c.ctx().CacheContext()
		sp, err := c.app.StakingKeeper.GetParams(ctx)
		require.NoError(t, err)
		sp.MinCommissionRate = tc.before
		require.NoError(t, c.app.StakingKeeper.SetParams(ctx, sp))
		require.NoError(t, upgradeV0120Commission(ctx, c.app), tc.before.String())
		got, err := c.app.StakingKeeper.MinCommissionRate(ctx)
		require.NoError(t, err)
		require.True(t, got.Equal(tc.after), "floor %s became %s, want %s", tc.before, got, tc.after)
		vals, err := c.app.StakingKeeper.GetAllValidators(ctx)
		require.NoError(t, err)
		for _, v := range vals {
			require.True(t, v.Commission.Rate.GTE(tc.after), "%s below the floor", v.OperatorAddress)
		}
	}
}

// ---- genesis ----------------------------------------------------------------------

// A genesis validator outside the bounds, a gentx or a staking genesis written
// by hand, is clamped into them by x/stakeengine's InitGenesis.
func TestGenesisValidatorsAreClampedIntoTheCommissionBounds(t *testing.T) {
	c := newTestChainAtGenesis(t, func(cdc codec.Codec, gen map[string]json.RawMessage) {
		var st stakingtypes.GenesisState
		cdc.MustUnmarshalJSON(gen[stakingtypes.ModuleName], &st)
		st.Validators[0].Commission = stakingtypes.NewCommission(pct(50), pct(100), pct(100))
		gen[stakingtypes.ModuleName] = cdc.MustMarshalJSON(&st)
	})
	ctx := c.app.GetContextForFinalizeBlock(nil)
	val, err := c.app.StakingKeeper.GetValidator(ctx, c.vals[0].val)
	require.NoError(t, err)
	requireCommission(t, val.Commission, pct(20), pct(20), pct(20))
	msg, broken := c.app.StakeengineKeeper.CommissionInvariant(ctx)
	require.False(t, broken, msg)
}

// A genesis whose floor is past its limit, or above the ceiling, does not start.
func TestStakeengineInitGenesisRefusesAFloorOutsideItsBounds(t *testing.T) {
	c := newTestChain(t)
	for _, tc := range []struct {
		floor, ceiling math.LegacyDec
		want           string
	}{
		{pct(16), pct(20), "min_commission_rate must be within [0, 0.150000000000000000], got 0.160000000000000000"},
		{pct(12), pct(10), "min_commission_rate 0.120000000000000000 is above the commission ceiling 0.100000000000000000"},
	} {
		ctx, _ := c.ctx().CacheContext()
		gs, err := c.app.StakeengineKeeper.ExportGenesis(ctx)
		require.NoError(t, err)
		gs.Params.MaxCommissionRate = tc.ceiling
		sp, err := c.app.StakingKeeper.GetParams(ctx)
		require.NoError(t, err)
		sp.MinCommissionRate = tc.floor
		require.NoError(t, c.app.StakingKeeper.SetParams(ctx, sp))
		err = c.app.StakeengineKeeper.InitGenesis(ctx, *gs)
		require.ErrorContains(t, err, "stakeengine genesis: commission bounds: "+tc.want)
	}
}

// A chain made by a genesis script starts with the floor an upgraded one ends
// with: x/staking's default is 0.
func TestBothGenesisPathsPinTheCommissionFloor(t *testing.T) {
	assign := regexp.MustCompile(`\.app_state\.staking\.params\.min_commission_rate\s*=\s*"([0-9.]+)"`)
	for _, script := range genesisScripts {
		t.Run(path.Base(script), func(t *testing.T) {
			src, err := os.ReadFile(script)
			require.NoError(t, err)
			m := assign.FindAllSubmatch(src, -1)
			require.Len(t, m, 1, "%s must set staking.params.min_commission_rate once", script)
			floor, err := math.LegacyNewDecFromStr(string(m[0][1]))
			require.NoError(t, err)
			require.True(t, floor.Equal(stakeenginetypes.PolicyMinCommissionRate()),
				"%s sets the floor to %s, the v0.12.0 upgrade to %s", script, floor, stakeenginetypes.PolicyMinCommissionRate())
		})
	}
}

// ---- wiring -----------------------------------------------------------------------

// Every keeper that executes messages it did not receive in a transaction holds
// the commission router, wrapping the app's own message router: x/gov, x/group,
// x/authz, the ICA host and controller, and IBC transfer. A keeper that held the
// raw router would let a gov, group or ICA message move a commission past the
// bounds with only the staking hook and the max-rate rule in its way.
func TestEveryMessageExecutorUsesTheCommissionRouter(t *testing.T) {
	c := newTestChain(t)
	want := reflect.TypeOf(stakeenginekeeper.CommissionRouter{})
	inner := reflect.ValueOf(c.app.MsgServiceRouter()).Pointer()

	check := func(name string, r reflect.Value) {
		t.Helper()
		require.True(t, r.IsValid(), "%s: no router field", name)
		if r.Kind() == reflect.Interface {
			r = r.Elem()
		}
		require.Equal(t, want, r.Type(), "%s holds %s", name, r.Type())
		require.Equal(t, inner, r.FieldByName("inner").Elem().Pointer(), "%s: the guard wraps the app's router", name)
	}
	field := func(v any, names ...string) reflect.Value {
		r := reflect.ValueOf(v)
		for _, n := range names {
			if r.Kind() == reflect.Pointer || r.Kind() == reflect.Interface {
				r = r.Elem()
			}
			r = r.FieldByName(n)
		}
		return r
	}

	check("app.msgRouter", reflect.ValueOf(c.app.msgRouter))
	check("x/gov", reflect.ValueOf(c.app.GovKeeper.Router()))
	check("x/authz", field(c.app.AuthzKeeper, "router"))
	check("x/group", field(c.app.ModuleManager.Modules[group.ModuleName], "keeper", "router"))
	check("ICA host", field(c.app.ICAHostKeeper, "msgRouter"))
	check("ICA controller", field(c.app.ICAControllerKeeper, "msgRouter"))
	check("IBC transfer", field(c.app.TransferKeeper, "msgRouter"))
}

type stubCapsKeeper struct{ seante.CapsKeeper }

func TestNewAnteHandlerRefusesAMissingCommissionKeeper(t *testing.T) {
	_, err := NewAnteHandler(HandlerOptions{
		HandlerOptions: ante.HandlerOptions{AccountKeeper: stubAccountKeeper{}, BankKeeper: stubBankKeeper{}},
		OwnStakeKeeper: stubOwnStakeKeeper{},
		CapsKeeper:     stubCapsKeeper{},
	})
	require.ErrorContains(t, err, "commission keeper is required")
}
