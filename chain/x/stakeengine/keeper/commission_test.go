package keeper_test

import (
	"testing"

	"cosmossdk.io/math"
	abci "github.com/cometbft/cometbft/abci/types"
	"github.com/cosmos/cosmos-sdk/baseapp"
	sdk "github.com/cosmos/cosmos-sdk/types"
	banktypes "github.com/cosmos/cosmos-sdk/x/bank/types"
	stakingtypes "github.com/cosmos/cosmos-sdk/x/staking/types"
	"github.com/stretchr/testify/require"

	"github.com/saicon-network/saicon/chain/x/stakeengine/keeper"
	"github.com/saicon-network/saicon/chain/x/stakeengine/types"
)

func pct(n int64) math.LegacyDec { return math.LegacyNewDecWithPrec(n, 2) }

// setCommission gives the stub validator v the commission (rate, max, change).
func (f *fixture) setCommission(v sdk.ValAddress, rate, maxRate, change math.LegacyDec) {
	cur := f.staking.validators[string(v)]
	cur.Commission = stakingtypes.NewCommission(rate, maxRate, change)
	f.staking.validators[string(v)] = cur
}

func (f *fixture) commission(v sdk.ValAddress) stakingtypes.Commission {
	return f.staking.validators[string(v)].Commission
}

// AfterValidatorCreated reads the stored validator, as x/staking calls it after
// storing it, and applies the ceiling to its rate and its max rate.
func TestCommissionHookOnCreation(t *testing.T) {
	f := newFixture(t)
	h := f.k.Hooks()
	f.staking.addValidator(val(2), nscn(2_000))

	f.setCommission(val(2), pct(20), pct(20), pct(1))
	require.NoError(t, h.AfterValidatorCreated(f.ctx, val(2)), "at the ceiling")

	f.setCommission(val(2), pct(10), pct(30), pct(1))
	require.ErrorIs(t, h.AfterValidatorCreated(f.ctx, val(2)), types.ErrMaxCommissionAboveCeiling)

	f.setCommission(val(2), pct(21), pct(25), pct(1))
	require.ErrorIs(t, h.AfterValidatorCreated(f.ctx, val(2)), types.ErrCommissionAboveCeiling)

	// Gentxs: at height 0, or before this module's params exist.
	require.NoError(t, h.AfterValidatorCreated(f.ctx.WithBlockHeight(0), val(2)))
	require.NoError(t, f.k.Params.Remove(f.ctx))
	require.NoError(t, h.AfterValidatorCreated(f.ctx, val(2)))
}

// A stored ceiling outside its bounds (no write path allows one) fails every
// check closed, and no clamp runs against it: a zero ceiling must never take
// every rate to zero. Params stored before v0.12.0, with no ceiling at all, are
// covered in app/commission_test.go, which writes their raw bytes.
func TestAStoredCeilingOutsideItsBoundsFailsClosed(t *testing.T) {
	f := newFixture(t)
	p, err := f.k.Params.Get(f.ctx)
	require.NoError(t, err)
	p.MaxCommissionRate = math.LegacyZeroDec()
	require.NoError(t, f.k.Params.Set(f.ctx, p))

	r := pct(10)
	edit := stakingtypes.NewMsgEditValidator(val(1).String(), stakingtypes.Description{Moniker: "v"}, &r, nil)
	const want = "stored max_commission_rate must be within [0.050000000000000000, 0.250000000000000000], got 0.000000000000000000"
	require.ErrorContains(t, f.k.CheckCommissionMsg(f.ctx, edit), want)
	require.ErrorContains(t, f.k.Hooks().AfterValidatorCreated(f.ctx, val(1)), want)
	_, err = f.k.ClampCommissions(f.ctx, types.ClampReasonUpgrade)
	require.ErrorContains(t, err, want)
	require.True(t, f.commission(val(1)).Rate.Equal(pct(10)), "nothing clamped")
	// A message that moves no commission reads nothing and passes.
	require.NoError(t, f.k.CheckCommissionMsg(f.ctx, &banktypes.MsgSend{}))
}

func clampEvents(evs sdk.Events) []sdk.Event {
	var out []sdk.Event
	for _, e := range evs {
		if e.Type == types.EventTypeCommissionClamped {
			out = append(out, e)
		}
	}
	return out
}

func attr(e sdk.Event, key string) string {
	for _, a := range e.Attributes {
		if a.Key == key {
			return a.Value
		}
	}
	return ""
}

// Lowering the ceiling takes every validator above it down to it, max rate
// included, in the same message; a ceiling below the floor is refused and
// changes nothing.
func TestUpdateParamsKeepsTheCeilingAboveTheFloorAndClamps(t *testing.T) {
	f := newFixture(t)
	ms := keeper.NewMsgServerImpl(f.k)
	gov := sdk.AccAddress(f.k.GetAuthority()).String()
	f.staking.addValidator(val(2), nscn(2_000))
	f.setCommission(val(1), pct(15), pct(20), pct(20))
	f.setCommission(val(2), pct(8), pct(9), pct(1))
	f.staking.minCommission = pct(8)

	p := types.DefaultParams()
	p.MinQueueEntry = math.NewInt(1e8)
	p.MaxCommissionRate = pct(7)
	_, err := ms.UpdateParams(f.ctx, &types.MsgUpdateParams{Authority: gov, Params: p})
	require.ErrorIs(t, err, types.ErrCommissionFloorAboveCeiling)
	require.ErrorContains(t, err, "max_commission_rate 0.070000000000000000 is below the commission floor 0.080000000000000000")
	stored, err := f.k.Params.Get(f.ctx)
	require.NoError(t, err)
	require.Equal(t, types.DefaultMaxCommissionRate(), stored.MaxCommissionRate, "nothing written")

	ctx := f.ctx.WithEventManager(sdk.NewEventManager())
	p.MaxCommissionRate = pct(10)
	_, err = ms.UpdateParams(ctx, &types.MsgUpdateParams{Authority: gov, Params: p})
	require.NoError(t, err)
	c1 := f.commission(val(1))
	require.True(t, c1.Rate.Equal(pct(10)) && c1.MaxRate.Equal(pct(10)) && c1.MaxChangeRate.Equal(pct(10)), "%v", c1)
	c2 := f.commission(val(2))
	require.True(t, c2.Rate.Equal(pct(8)) && c2.MaxRate.Equal(pct(9)) && c2.MaxChangeRate.Equal(pct(1)), "inside: untouched %v", c2)

	evs := clampEvents(ctx.EventManager().Events())
	require.Len(t, evs, 1)
	require.Equal(t, val(1).String(), attr(evs[0], types.AttributeKeyValidator))
	require.Equal(t, types.ClampReasonGovernance, attr(evs[0], types.AttributeKeyReason))
	require.Equal(t, pct(15).String(), attr(evs[0], types.AttributeKeyRateBefore))
	require.Equal(t, pct(10).String(), attr(evs[0], types.AttributeKeyRate))
	require.Equal(t, pct(20).String(), attr(evs[0], types.AttributeKeyMaxRateBefore))
	require.Equal(t, pct(10).String(), attr(evs[0], types.AttributeKeyMaxRate))

	msg, broken := f.k.CommissionInvariant(f.ctx)
	require.False(t, broken, msg)
}

func TestCommissionInvariantNamesTheBreak(t *testing.T) {
	f := newFixture(t)
	msg, broken := f.k.CommissionInvariant(f.ctx)
	require.False(t, broken, msg)

	f.setCommission(val(1), pct(10), pct(30), pct(1))
	msg, broken = f.k.CommissionInvariant(f.ctx)
	require.True(t, broken)
	require.Contains(t, msg, "max rate 0.300000000000000000")

	f.setCommission(val(1), pct(10), pct(20), pct(1))
	f.staking.minCommission = pct(16)
	msg, broken = f.k.CommissionInvariant(f.ctx)
	require.True(t, broken)
	require.Contains(t, msg, "min_commission_rate must be within")
}

// ---- the router guard ---------------------------------------------------------

// fakeRouter records the handlers it is asked for and the messages they run.
type fakeRouter struct {
	ran []string
	// onRun mutates the stub's state, standing for the real handler's effect.
	onRun func(msg sdk.Msg)
}

func (r *fakeRouter) Handler(msg sdk.Msg) baseapp.MsgServiceHandler {
	return r.HandlerByTypeURL(sdk.MsgTypeURL(msg))
}

func (r *fakeRouter) HandlerByTypeURL(typeURL string) baseapp.MsgServiceHandler {
	if typeURL == "/unknown" {
		return nil
	}
	return func(ctx sdk.Context, msg sdk.Msg) (*sdk.Result, error) {
		r.ran = append(r.ran, sdk.MsgTypeURL(msg))
		if r.onRun != nil {
			r.onRun(msg)
		}
		return &sdk.Result{Events: []abci.Event{{Type: "inner"}}}, nil
	}
}

func TestCommissionRouterChecksBeforeTheHandler(t *testing.T) {
	f := newFixture(t)
	inner := &fakeRouter{}
	r := keeper.NewCommissionRouter(inner, f.k)

	require.Nil(t, r.HandlerByTypeURL("/unknown"), "no route stays no route: x/gov refuses such a proposal at submission")

	high := pct(21)
	edit := stakingtypes.NewMsgEditValidator(val(1).String(), stakingtypes.Description{Moniker: "v"}, &high, nil)
	_, err := r.Handler(edit)(f.ctx, edit)
	require.ErrorIs(t, err, types.ErrCommissionAboveCeiling)
	require.Empty(t, inner.ran, "a refused message never reaches its handler")

	ok := pct(20)
	edit = stakingtypes.NewMsgEditValidator(val(1).String(), stakingtypes.Description{Moniker: "v"}, &ok, nil)
	_, err = r.HandlerByTypeURL(sdk.MsgTypeURL(edit))(f.ctx, edit)
	require.NoError(t, err)

	create := &stakingtypes.MsgCreateValidator{ValidatorAddress: val(3).String(),
		Commission: stakingtypes.NewCommissionRates(pct(10), pct(21), pct(1))}
	_, err = r.Handler(create)(f.ctx, create)
	require.ErrorIs(t, err, types.ErrMaxCommissionAboveCeiling)

	send := &banktypes.MsgSend{}
	_, err = r.Handler(send)(f.ctx, send)
	require.NoError(t, err, "other messages pass untouched")
	require.Equal(t, []string{sdk.MsgTypeURL(edit), sdk.MsgTypeURL(send)}, inner.ran)
}

// x/staking's MsgUpdateParams: the floor's bounds before the handler, and every
// validator clamped into the new range after it, the events returned with the
// handler's own.
func TestCommissionRouterGuardsTheFloorAndClampsAfterIt(t *testing.T) {
	f := newFixture(t)
	f.setCommission(val(1), pct(5), pct(20), pct(1))
	inner := &fakeRouter{onRun: func(msg sdk.Msg) {
		f.staking.minCommission = msg.(*stakingtypes.MsgUpdateParams).Params.MinCommissionRate
	}}
	r := keeper.NewCommissionRouter(inner, f.k)
	update := func(floor math.LegacyDec) *stakingtypes.MsgUpdateParams {
		p := stakingtypes.DefaultParams()
		p.MinCommissionRate = floor
		return &stakingtypes.MsgUpdateParams{Authority: acc(9).String(), Params: p}
	}

	for _, bad := range []struct {
		floor math.LegacyDec
		want  error
	}{
		{pct(16), types.ErrCommissionFloorOutOfBounds},
		{math.LegacyNewDecWithPrec(-1, 2), types.ErrCommissionFloorOutOfBounds},
	} {
		m := update(bad.floor)
		_, err := r.Handler(m)(f.ctx, m)
		require.ErrorIs(t, err, bad.want, bad.floor.String())
	}
	p, err := f.k.Params.Get(f.ctx)
	require.NoError(t, err)
	p.MaxCommissionRate = pct(10)
	require.NoError(t, f.k.Params.Set(f.ctx, p))
	m := update(pct(12))
	_, err = r.Handler(m)(f.ctx, m)
	require.ErrorIs(t, err, types.ErrCommissionFloorAboveCeiling)
	require.Empty(t, inner.ran)
	require.True(t, f.staking.minCommission.IsZero())

	m = update(pct(8))
	res, err := r.Handler(m)(f.ctx, m)
	require.NoError(t, err)
	c := f.commission(val(1))
	require.True(t, c.Rate.Equal(pct(8)), "raised to the new floor: %s", c.Rate)
	require.True(t, c.MaxRate.Equal(pct(10)), "down to the ceiling: %s", c.MaxRate)
	require.Equal(t, "inner", res.Events[0].Type, "the handler's own events come first")
	require.Len(t, res.Events, 2)
	require.Equal(t, types.EventTypeCommissionClamped, res.Events[1].Type)
}
