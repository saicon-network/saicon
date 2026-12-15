package app

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"cosmossdk.io/math"
	abci "github.com/cometbft/cometbft/abci/types"
	"github.com/cosmos/cosmos-sdk/codec"
	sdk "github.com/cosmos/cosmos-sdk/types"
	stakingtypes "github.com/cosmos/cosmos-sdk/x/staking/types"
	"github.com/stretchr/testify/require"

	routertypes "github.com/saicon-network/saicon/chain/x/delegationrouter/types"
	entitytypes "github.com/saicon-network/saicon/chain/x/entityregistry/types"
	participationtypes "github.com/saicon-network/saicon/chain/x/participation/types"
	stakeenginetypes "github.com/saicon-network/saicon/chain/x/stakeengine/types"
)

// The delegation router, end to end: a signed MsgDelegateRouted through
// FinalizeBlock on the real app (ante handler, message router, staking hooks,
// EndBlock queue fill).

// withStakeParams edits x/stakeengine's genesis params.
func withStakeParams(edit func(p *stakeenginetypes.Params)) func(codec.Codec, map[string]json.RawMessage) {
	return func(cdc codec.Codec, gen map[string]json.RawMessage) {
		var gs stakeenginetypes.GenesisState
		cdc.MustUnmarshalJSON(gen[stakeenginetypes.ModuleName], &gs)
		edit(&gs.Params)
		gen[stakeenginetypes.ModuleName] = cdc.MustMarshalJSON(&gs)
	}
}

// fivePercent lowers the global cap to 5% of max supply: 1,050,000 SCN against
// the 900,000 bonded at genesis, so 150,000 SCN of headroom.
var fivePercent = withStakeParams(func(p *stakeenginetypes.Params) {
	p.MaxSupplyFraction = math.LegacyNewDecWithPrec(5, 2)
})

func (c *testChain) routed(d acct, to sdk.ValAddress, amountSCN int64) *routertypes.MsgDelegateRouted {
	return &routertypes.MsgDelegateRouted{Delegator: d.addr.String(), Validator: to.String(), Amount: scnCoin(amountSCN)}
}

// queryRoute asks Query/Route through the app's gRPC query router.
func (c *testChain) queryRoute(d acct, to sdk.ValAddress, amountSCN int64) *routertypes.QueryRouteResponse {
	c.t.Helper()
	req := &routertypes.QueryRouteRequest{
		Delegator: d.addr.String(), Validator: to.String(), Amount: scnInt(amountSCN).String(),
	}
	bz, err := c.app.AppCodec().Marshal(req)
	require.NoError(c.t, err)
	handler := c.app.GRPCQueryRouter().Route("/chain.delegationrouter.v1.Query/Route")
	require.NotNil(c.t, handler)
	res, err := handler(c.ctx(), &abci.RequestQuery{Data: bz})
	require.NoError(c.t, err)
	var out routertypes.QueryRouteResponse
	require.NoError(c.t, c.app.AppCodec().Unmarshal(res.Value, &out))
	return &out
}

// staked is what d has delegated to v, in tokens (0 if nothing).
func (c *testChain) staked(d sdk.AccAddress, v sdk.ValAddress) math.Int {
	ctx := c.ctx()
	del, err := c.app.StakingKeeper.GetDelegation(ctx, d, v)
	if err != nil {
		return math.ZeroInt()
	}
	val, err := c.app.StakingKeeper.GetValidator(ctx, v)
	require.NoError(c.t, err)
	return val.TokensFromShares(del.Shares).TruncateInt()
}

type queued struct {
	validator string
	amount    math.Int
}

func (c *testChain) queue() []queued {
	var out []queued
	err := c.app.StakeengineKeeper.Queue.Walk(c.ctx(), nil, func(_ uint64, e stakeenginetypes.QueueEntry) (bool, error) {
		out = append(out, queued{e.Validator, e.Amount})
		return false, nil
	})
	require.NoError(c.t, err)
	return out
}

func sumQueued(q []queued) math.Int {
	total := math.ZeroInt()
	for _, e := range q {
		total = total.Add(e.amount)
	}
	return total
}

func eventAttr(events []abci.Event, typ, key string) (string, bool) {
	for _, e := range events {
		if e.Type != typ {
			continue
		}
		for _, a := range e.Attributes {
			if a.Key == key {
				return a.Value, true
			}
		}
	}
	return "", false
}

func TestRouterSpillsAnOversizedDelegationOverTheOtherValidators(t *testing.T) {
	c := newTestChain(t)
	d := c.delegators[0]
	a, b, cc := c.vals[0].val, c.vals[1].val, c.vals[2].val
	balance := c.balance(d.addr)

	// Query/Route before the message names the legs the message then executes.
	preview := c.queryRoute(d, a, 250_000)
	require.True(t, preview.Fits.Equal(scnInt(250_000)), "fits %s", preview.Fits)
	require.Empty(t, preview.Queued)
	require.Len(t, preview.Legs, 3)

	res := c.deliverTx(d, c.routed(d, a, 250_000))
	require.Equal(t, uint32(0), res.Code, res.Log)

	// A has room for 100,000; B and C share the other 150,000.
	require.Equal(t, scnInt(100_000), c.staked(d.addr, a))
	require.Equal(t, scnInt(75_000), c.staked(d.addr, b))
	require.Equal(t, scnInt(75_000), c.staked(d.addr, cc))
	require.Equal(t, scnInt(validatorSelfSCN+100_000), c.tokens(c.ctx(), a))
	require.Equal(t, balance.Sub(scnInt(250_000)), c.balance(d.addr))
	require.Empty(t, c.queue())

	// The preview was the execution.
	for _, leg := range preview.Legs {
		v, err := sdk.ValAddressFromBech32(leg.Validator)
		require.NoError(t, err)
		require.Equal(t, leg.Amount, c.staked(d.addr, v), "leg %s", leg.Validator)
	}

	// The event names the legs.
	legs, ok := eventAttr(res.Events, routertypes.EventTypeDelegationRouted, routertypes.AttributeKeyLegs)
	require.True(t, ok, "no %s event", routertypes.EventTypeDelegationRouted)
	require.Contains(t, legs, a.String()+":"+scnInt(100_000).String())
	require.Contains(t, legs, b.String()+":"+scnInt(75_000).String())
	amount, _ := eventAttr(res.Events, routertypes.EventTypeDelegationRouted, routertypes.AttributeKeyAmount)
	require.Equal(t, scnInt(250_000).String(), amount)
}

func TestPlainDelegationOfTheSameAmountIsRefusedWithTheRouterHint(t *testing.T) {
	c := newTestChain(t)
	d := c.delegators[0]
	balance := c.balance(d.addr)

	res := c.deliverTx(d, msgDelegate(d.addr.String(), c.vals[0].val.String(), scnInt(250_000)))
	require.Equal(t, stakeenginetypes.ErrValidatorCapReached.ABCICode(), res.Code, res.Log)
	require.Contains(t, res.Log, "MsgDelegateRouted (saicond tx delegationrouter delegate)")
	require.Equal(t, balance, c.balance(d.addr))
}

func TestRouterQueuesWhatTheGlobalCapCannotTakeAndTheNextBlocksFillIt(t *testing.T) {
	c := newTestChain(t, fivePercent)
	d := c.delegators[0]
	a, b, cc := c.vals[0].val, c.vals[1].val, c.vals[2].val
	k := c.app.StakeengineKeeper
	balance := c.balance(d.addr)

	headroom, err := k.Headroom(c.ctx())
	require.NoError(t, err)
	require.Equal(t, scnInt(150_000), headroom)

	preview := c.queryRoute(d, a, 250_000)
	require.True(t, preview.Fits.Equal(scnInt(250_000)))
	require.NotEmpty(t, preview.Queued)

	res := c.deliverTx(d, c.routed(d, a, 250_000))
	require.Equal(t, uint32(0), res.Code, res.Log)

	// 150,000 went in at once, in leg order: A's 100,000, then the first of the
	// other two legs (75,000 each) as far as the headroom goes.
	require.Equal(t, scnInt(100_000), c.staked(d.addr, a))
	require.Equal(t, scnInt(50_000), c.staked(d.addr, b).Add(c.staked(d.addr, cc)))

	// The other 100,000 is queued, on its legs' validators, and left the account:
	// each of B and C holds 75,000 between its delegation and its queue entry.
	q := c.queue()
	require.Len(t, q, 2)
	require.Equal(t, scnInt(100_000), sumQueued(q))
	for _, e := range q {
		v, err := sdk.ValAddressFromBech32(e.validator)
		require.NoError(t, err)
		require.Equal(t, scnInt(75_000), c.staked(d.addr, v).Add(e.amount), "leg %s", e.validator)
	}
	require.Equal(t, balance.Sub(scnInt(250_000)), c.balance(d.addr))
	escrow := c.balance(k.EscrowAddress())
	require.Equal(t, scnInt(100_000), escrow)
	msg, broken := k.EscrowInvariant(c.ctx())
	require.False(t, broken, msg)

	// No room yet: empty blocks leave the queue as it is.
	c.nextBlock(time.Second)
	c.nextBlock(time.Second)
	require.Equal(t, scnInt(100_000), sumQueued(c.queue()))

	// The delegator takes its A leg out: 100,000 of headroom opens, and the block's
	// EndBlock fills the queue from it.
	undelegate := stakingtypes.NewMsgUndelegate(d.addr.String(), a.String(), scnCoin(100_000))
	res = c.deliverTx(d, undelegate)
	require.Equal(t, uint32(0), res.Code, res.Log)

	require.Empty(t, c.queue(), "the queue filled as room opened")
	require.True(t, c.balance(k.EscrowAddress()).IsZero())
	msg, broken = k.EscrowInvariant(c.ctx())
	require.False(t, broken, msg)
	require.Equal(t, scnInt(75_000), c.staked(d.addr, b))
	require.Equal(t, scnInt(75_000), c.staked(d.addr, cc))
	require.Equal(t, math.ZeroInt(), c.staked(d.addr, a))
}

// All or nothing: when a later leg fails, the legs that already went through
// are undone with it.
func TestRouterIsAllOrNothing(t *testing.T) {
	c := newTestChain(t, fivePercent, withStakeParams(func(p *stakeenginetypes.Params) {
		p.MaxQueueEntries = 1 // the second queued leg has nowhere to go
	}))
	d := c.delegators[0]
	a := c.vals[0].val
	balance := c.balance(d.addr)
	k := c.app.StakeengineKeeper

	// Precondition: the route has a direct leg first, then two queued legs.
	preview := c.queryRoute(d, a, 250_000)
	require.True(t, preview.Fits.Equal(scnInt(250_000)))
	require.NotEmpty(t, preview.Legs)
	require.Len(t, preview.Queued, 2)

	res := c.deliverTx(d, c.routed(d, a, 250_000))
	require.Equal(t, stakeenginetypes.ErrQueueFull.ABCICode(), res.Code, res.Log)
	require.Equal(t, stakeenginetypes.ErrQueueFull.Codespace(), res.Codespace)

	for _, v := range c.vals {
		require.True(t, c.staked(d.addr, v.val).IsZero(), "a delegation survived the failed message on %s", v.val)
	}
	require.Equal(t, balance, c.balance(d.addr))
	require.Empty(t, c.queue())
	require.True(t, c.balance(k.EscrowAddress()).IsZero())
	require.Equal(t, scnInt(3*validatorSelfSCN), c.app.BankKeeper.GetBalance(c.ctx(),
		c.app.AuthKeeper.GetModuleAddress(stakingtypes.BondedPoolName), stakeenginetypes.BondDenom).Amount)
}

// A delegator already on three validators cannot route to a fourth.
func TestRouterRefusesAFourthValidator(t *testing.T) {
	c := newTestChain(t)
	d := c.delegators[0]

	for _, v := range c.vals {
		res := c.deliverTx(d, msgDelegate(d.addr.String(), v.val.String(), scnInt(10_000)))
		require.Equal(t, uint32(0), res.Code, res.Log)
	}

	// A fourth validator, created in a transaction; the next block bonds it and
	// the registry marks it ACTIVE, so it is a valid primary.
	create, err := stakingtypes.NewMsgCreateValidator(
		c.fourth.val.String(), newConsKey("fourth").PubKey(), scnCoin(5_000),
		stakingtypes.Description{Moniker: "D"},
		stakingtypes.NewCommissionRates(math.LegacyZeroDec(), testMaxCommission(), testMaxChangeCommission()),
		math.OneInt())
	require.NoError(t, err)
	res := c.deliverTx(c.fourth, create)
	require.Equal(t, uint32(0), res.Code, res.Log)
	// The bond hook found D in no entity and the activation gate held it at
	// BONDING (ADR-0014 D1); the gov authority attests it, and the entity
	// registry promotes it at the end of the next block.
	_, err = c.app.EntityregistryKeeper.Attest(c.ctx(), c.govAddr(), entitytypes.Attestation{
		EntityID:        "entity-d",
		DisplayName:     "Validator D",
		AttestationHash: strings.Repeat("0a", 32),
		Validators:      []sdk.ValAddress{c.fourth.val},
	})
	require.NoError(t, err)
	c.nextBlock(time.Second)

	preview := c.queryRoute(d, c.fourth.val, 1_000)
	require.Empty(t, preview.Legs)
	require.True(t, strings.Contains(preview.Reason, "maximum number of validators"), "reason: %q", preview.Reason)

	res = c.deliverTx(d, c.routed(d, c.fourth.val, 1_000))
	require.Equal(t, stakeenginetypes.ErrTooManyValidators.ABCICode(), res.Code, res.Log)
	require.True(t, c.staked(d.addr, c.fourth.val).IsZero())
}

// psSnapshot is validator v's participation snapshot of epoch e.
func (c *testChain) psSnapshot(e uint64, v sdk.ValAddress) participationtypes.ParticipationScoreSnapshot {
	c.t.Helper()
	s, found, err := c.app.ParticipationKeeper.GetSnapshot(c.ctx(), e, v)
	require.NoError(c.t, err)
	require.True(c.t, found, "no snapshot of %s in epoch %d", v, e)
	require.False(c.t, s.Outage, "epoch %d", e)
	return s
}

// The router acts on the PS v2 computed_score of real epoch closes. C is out
// of every commit of epoch 1 (a telemetry grace: no PS, computed_score 0),
// signs 3 of the 5 commits of epoch 2 (PS 60, 0.6, under min_route_score
// 0.75) and every commit of epoch 3 (PS 100). An oversized delegation to A
// spills over B alone while C is under the bar, and over B and C once C is
// back.
func TestRouterActsOnPSv2Scores(t *testing.T) {
	c := newTestChain(t, withFastRounds(), withDoubleSignReady())
	d := c.delegators[0]
	a, b, cc := c.vals[0].val.String(), c.vals[1].val.String(), c.vals[2].val.String()
	legs := func() []string {
		t.Helper()
		var out []string
		for _, l := range c.queryRoute(d, c.vals[0].val, 150_000).Legs {
			out = append(out, l.Validator)
		}
		return out
	}
	require.ElementsMatch(t, []string{a, b, cc}, legs(), "genesis scores every validator 1")

	c.shapeVotes(map[int]voteShape{2: voteOut})
	c.runTo(5) // epoch 1
	s := c.psSnapshot(1, c.vals[2].val)
	require.True(t, s.TelemetryGrace)
	require.Nil(t, s.Ps)
	require.True(t, s.ComputedScore.IsZero())
	require.Equal(t, "1.000000000000000000", c.psSnapshot(1, c.vals[1].val).ComputedScore.String())
	require.ElementsMatch(t, []string{a, b}, legs(), "a graced validator is not a candidate")

	c.shapeVotes(map[int]voteShape{2: voteAbsent})
	c.runTo(7)
	c.shapeVotes(nil)
	c.runTo(10) // epoch 2
	s = c.psSnapshot(2, c.vals[2].val)
	require.Equal(t, uint64(3), s.BlocksSigned)
	require.Equal(t, uint64(2), s.BlocksMissed)
	require.Equal(t, "60.000000000000000000", s.Ps.String())
	require.Equal(t, "0.600000000000000000", s.ComputedScore.String())
	require.ElementsMatch(t, []string{a, b}, legs(), "0.6 is under min_route_score")

	c.runTo(15) // epoch 3
	require.Equal(t, "1.000000000000000000", c.psSnapshot(3, c.vals[2].val).ComputedScore.String())
	require.ElementsMatch(t, []string{a, b, cc}, legs(), "back over the bar")
}

// The stake queue fills by the PS v2 computed_score of the last closed epoch,
// the grace epoch's 0 included. A route at genesis leaves entries queued on B
// and C. In epoch 1 B is out of every commit (grace: computed_score 0) and C
// signs every commit (1): the first 10,000 of headroom fills C's entry. In
// epoch 2 B signs every commit (1) and C 3 of 5 (0.6): the next 10,000 fills
// B's.
func TestQueueFillsByPSv2Score(t *testing.T) {
	c := newTestChain(t, withFastRounds(), withDoubleSignReady(), fivePercent)
	d := c.delegators[0]
	a, b, cc := c.vals[0].val, c.vals[1].val, c.vals[2].val
	c.shapeVotes(map[int]voteShape{1: voteOut})    // B, for every commit of epoch 1
	res := c.deliverTx(d, c.routed(d, a, 250_000)) // block 2, scored by genesis
	require.Equal(t, uint32(0), res.Code, res.Log)
	queuedOn := func(v sdk.ValAddress) math.Int {
		t.Helper()
		for _, e := range c.queue() {
			if e.validator == v.String() {
				return e.amount
			}
		}
		return math.ZeroInt()
	}
	onB, onC := queuedOn(b), queuedOn(cc)
	require.True(t, onB.IsPositive(), "queued on B: %s", onB)
	require.True(t, onC.IsPositive(), "queued on C: %s", onC)
	require.Equal(t, scnInt(100_000), onB.Add(onC))
	undelegate := func() {
		t.Helper()
		res := c.deliverTx(d, stakingtypes.NewMsgUndelegate(d.addr.String(), a.String(), scnCoin(10_000)))
		require.Equal(t, uint32(0), res.Code, res.Log)
	}

	c.runTo(5) // epoch 1
	require.True(t, c.psSnapshot(1, b).TelemetryGrace)
	require.True(t, c.psSnapshot(1, b).ComputedScore.IsZero())
	require.Equal(t, "1.000000000000000000", c.psSnapshot(1, cc).ComputedScore.String())
	require.Equal(t, onB, queuedOn(b), "no headroom yet")
	require.Equal(t, onC, queuedOn(cc))

	c.shapeVotes(map[int]voteShape{2: voteAbsent})
	undelegate() // block 6
	require.Equal(t, onB, queuedOn(b), "B, graced, waits")
	require.Equal(t, onC.Sub(scnInt(10_000)), queuedOn(cc), "C, at 1, fills first")
	c.runTo(7)
	c.shapeVotes(nil)
	c.runTo(10) // epoch 2
	require.Equal(t, "1.000000000000000000", c.psSnapshot(2, b).ComputedScore.String())
	require.Equal(t, "0.600000000000000000", c.psSnapshot(2, cc).ComputedScore.String())

	undelegate() // block 11
	require.Equal(t, onB.Sub(scnInt(10_000)), queuedOn(b), "B, at 1, fills first")
	require.Equal(t, onC.Sub(scnInt(10_000)), queuedOn(cc), "C, at 0.6, waits")
	msg, broken := c.app.StakeengineKeeper.EscrowInvariant(c.ctx())
	require.False(t, broken, msg)
}
