package keeper_test

import (
	"bytes"
	"context"
	"strconv"
	"testing"

	"cosmossdk.io/collections"
	"cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"
	stakingtypes "github.com/cosmos/cosmos-sdk/x/staking/types"
	"github.com/stretchr/testify/require"

	"github.com/saicon-network/saicon/chain/x/participation/types"
	vrtypes "github.com/saicon-network/saicon/chain/x/validatorregistry/types"
)

// WARP recovery outside the consensus set (ADR-0009 Implementation (S11),
// "Recovery outside the consensus set"): at each epoch close a bonded, ACTIVE
// validator that x/selection holds outside the consensus set, with a stored
// WARP below warp_threshold, steps toward warp_initial by
// max(warp_rise × (warp_initial − WARP), 1), capped at warp_initial. Its
// last_epoch, snapshot and EP stay as they were.

// consensusSet is a fake x/selection ledger: a validator it lists as true is in
// the consensus set, any other is not. Tests change it between closes.
type consensusSet map[string]bool

func (s consensusSet) InConsensusSet(_ context.Context, v sdk.ValAddress) (bool, error) {
	return s[v.String()], nil
}

// recoveryFixture bonds vals, gives the registry statuses listed (ACTIVE for
// any other) and reads the consensus set from set.
func recoveryFixture(t *testing.T, vals []stakingtypes.ValidatorI, statuses map[string]vrtypes.Status, set consensusSet) *fixture {
	t.Helper()
	f := initEpochFixtureWithVR(t, mockStakingKeeper{validators: vals}, mockVRKeeper{statuses: statuses})
	f.keeper = f.keeper.WithConsensusSet(set)
	return f
}

// unseat scores the validators of scored in epoch, each in the set and
// signing every block, then takes out out of the set and stores value as its
// WARP, keeping the epoch it was last measured in: a validator whose WARP
// degraded and that lost its seat at the rotation.
func unseat(t *testing.T, f *fixture, set consensusSet, epoch uint64, out sdk.ValAddress, value string, scored ...sdk.ValAddress) {
	t.Helper()
	for _, v := range scored {
		set[v.String()] = true
		seedCounters(t, f, v, 100, 0)
	}
	require.NoError(t, f.keeper.ComputeEpoch(f.ctx, epoch))
	set[out.String()] = false
	setWarpValue(t, f, out, value)
	requireWarp(t, f, out, value, epoch)
}

// setWarpValue overwrites a stored row's value and keeps its last_epoch, and
// gives the snapshot of that epoch the same warp, as a close that measured the
// validator at that value leaves them.
func setWarpValue(t *testing.T, f *fixture, v sdk.ValAddress, value string) {
	t.Helper()
	w, found, err := f.keeper.GetWarp(f.ctx, v)
	require.NoError(t, err)
	require.True(t, found, "no WARP row for %s", v)
	w.Value = math.LegacyMustNewDecFromStr(value)
	require.NoError(t, f.keeper.Warp.Set(f.ctx, v.Bytes(), w))
	snap := snapOf(t, f, w.LastEpoch, v)
	pinned := w.Value
	snap.Warp = &pinned
	require.NoError(t, f.keeper.SetSnapshot(f.ctx, w.LastEpoch, v, snap))
}

// closeEpoch closes epoch with the listed validators signing every block and
// returns the close's events.
func closeEpoch(t *testing.T, f *fixture, epoch uint64, signing ...sdk.ValAddress) *sdk.EventManager {
	t.Helper()
	em := freshEvents(f)
	for _, v := range signing {
		seedCounters(t, f, v, 100, 0)
	}
	require.NoError(t, f.keeper.ComputeEpoch(f.ctx, epoch), "the close of epoch %d", epoch)
	return em
}

// attrsOf is an event's attributes by key.
func attrsOf(ev sdk.Event) map[string]string {
	out := map[string]string{}
	for _, a := range ev.Attributes {
		out[a.Key] = a.Value
	}
	return out
}

// eventsFor is the events of one type that name the validator.
func eventsFor(em *sdk.EventManager, typ string, v sdk.ValAddress) []sdk.Event {
	var out []sdk.Event
	for _, ev := range eventsOf(em, typ) {
		if hasAttr(ev, types.AttributeKeyValidator, v.String()) {
			out = append(out, ev)
		}
	}
	return out
}

// requireUntouched requires that the close wrote nothing for v but what the
// recovery may write: no snapshot, no EP change, no warp_updated.
func requireUntouched(t *testing.T, f *fixture, em *sdk.EventManager, epoch uint64, v sdk.ValAddress, ep types.EmpiricalPointsState) {
	t.Helper()
	_, found, err := f.keeper.GetSnapshot(f.ctx, epoch, v)
	require.NoError(t, err)
	require.False(t, found, "epoch %d: no snapshot for a validator outside the set", epoch)
	after, found, err := f.keeper.GetEP(f.ctx, v)
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, ep, after, "epoch %d: EP is untouched", epoch)
	require.Empty(t, eventsFor(em, types.EventTypeWarpUpdated, v), "epoch %d: no warp_updated", epoch)
	require.Empty(t, eventsFor(em, types.EventTypeScoreComputed, v), "epoch %d: no score", epoch)
}

func requireInvariants(t *testing.T, f *fixture, epoch uint64) {
	t.Helper()
	msg, broken := f.keeper.WarpInvariant(f.ctx)
	require.False(t, broken, msg)
	msg, broken = f.keeper.PSActiveOnlyInvariant(f.ctx, epoch)
	require.False(t, broken, msg)
	msg, broken = f.keeper.PSv2Invariant(f.ctx, epoch)
	require.False(t, broken, msg)
}

func decStr(s string) string { return math.LegacyMustNewDecFromStr(s).String() }

// Test 1. An unseated, ACTIVE, bonded validator at 55 recovers at the defaults
// (80 / 65 / 0.10) through 57.5, 59.75, 61.775, 63.5975 and 65.23775, the
// sequence computed by script, one warp_recovered per step, and is frozen from
// the sixth close on, once it is at or above the threshold. last_epoch stays 3
// throughout; the validator in the set is scored as before.
func TestWarpRecovery_UnseatedValidatorRecoversFrom55AndThenFreezes(t *testing.T) {
	h, fh := valFor("warp-rcv-op-seated-aaa", "warp-rcv-cons-seated-a")
	u, fu := valFor("warp-rcv-op-unseated-a", "warp-rcv-cons-unseated")
	set := consensusSet{}
	f := recoveryFixture(t, []stakingtypes.ValidatorI{fh, fu}, nil, set)
	unseat(t, f, set, 3, u, "55", h, u)
	ep, found, err := f.keeper.GetEP(f.ctx, u)
	require.NoError(t, err)
	require.True(t, found)

	steps := []struct {
		before, after string
		eligible      bool
	}{
		{"55", "57.5", false},
		{"57.5", "59.75", false},
		{"59.75", "61.775", false},
		{"61.775", "63.5975", false},
		{"63.5975", "65.23775", true},
	}
	for i, s := range steps {
		epoch := uint64(4 + i)
		em := closeEpoch(t, f, epoch, h)
		requireWarp(t, f, u, s.after, 3)
		evs := eventsOf(em, types.EventTypeWarpRecovered)
		require.Len(t, evs, 1, "epoch %d: one warp_recovered", epoch)
		require.Equal(t, map[string]string{
			types.AttributeKeyValidator:  u.String(),
			types.AttributeKeyEpochID:    strconv.FormatUint(epoch, 10),
			types.AttributeKeyWarpBefore: decStr(s.before),
			types.AttributeKeyWarpAfter:  decStr(s.after),
			types.AttributeKeyEligible:   strconv.FormatBool(s.eligible),
		}, attrsOf(evs[0]), "epoch %d", epoch)
		requireUntouched(t, f, em, epoch, u, ep)
		require.Len(t, eventsFor(em, types.EventTypeWarpUpdated, h), 1, "epoch %d: the seated validator is scored", epoch)
		requireWarp(t, f, h, warpOf(t, f, h), epoch)
		requireInvariants(t, f, epoch)
	}

	for epoch := uint64(9); epoch <= 10; epoch++ {
		em := closeEpoch(t, f, epoch, h)
		requireWarp(t, f, u, "65.23775", 3)
		require.Empty(t, eventsOf(em, types.EventTypeWarpRecovered), "epoch %d: frozen at or above the threshold", epoch)
		requireUntouched(t, f, em, epoch, u, ep)
		requireInvariants(t, f, epoch)
	}
}

// warpOf is v's stored WARP value as a string.
func warpOf(t *testing.T, f *fixture, v sdk.ValAddress) string {
	t.Helper()
	w, found, err := f.keeper.GetWarp(f.ctx, v)
	require.NoError(t, err)
	require.True(t, found)
	return w.Value.String()
}

// Test 2. The one-point minimum: params allow warp_threshold == warp_initial,
// and there a step of warp_rise × 0.5 = 0.05 from 79.5 would stall under 80 at
// decimal precision. With the minimum one step reaches 80, which is eligible,
// and the next close leaves it there.
func TestWarpRecovery_MinimumStepCrossesWhenTheThresholdIsTheInitialValue(t *testing.T) {
	h, fh := valFor("warp-rcv-op-min-seated", "warp-rcv-cons-min-seat")
	u, fu := valFor("warp-rcv-op-min-unseat", "warp-rcv-cons-min-unse")
	set := consensusSet{}
	f := recoveryFixture(t, []stakingtypes.ValidatorI{fh, fu}, nil, set)
	p := types.DefaultParams()
	p.WarpThreshold = p.WarpInitial
	require.NoError(t, p.Validate())
	require.NoError(t, f.keeper.Params.Set(f.ctx, p))
	unseat(t, f, set, 3, u, "79.5", h, u)

	em := closeEpoch(t, f, 4, h)
	requireWarp(t, f, u, "80", 3)
	evs := eventsOf(em, types.EventTypeWarpRecovered)
	require.Len(t, evs, 1)
	a := attrsOf(evs[0])
	require.Equal(t, decStr("79.5"), a[types.AttributeKeyWarpBefore])
	require.Equal(t, decStr("80"), a[types.AttributeKeyWarpAfter])
	require.Equal(t, "true", a[types.AttributeKeyEligible])
	requireInvariants(t, f, 4)

	em = closeEpoch(t, f, 5, h)
	requireWarp(t, f, u, "80", 3)
	require.Empty(t, eventsOf(em, types.EventTypeWarpRecovered))
}

// Test 3. No step in each case the rule leaves alone. Each case starts from a
// validator scored in epoch 3 (or, for the punished one, never scored) and
// closes epoch 4.
func TestWarpRecovery_NoStepOutsideTheRule(t *testing.T) {
	type setup struct {
		f   *fixture
		h   sdk.ValAddress
		u   sdk.ValAddress
		set consensusSet
		st  map[string]vrtypes.Status
	}
	newSetup := func(t *testing.T) setup {
		t.Helper()
		h, fh := valFor("warp-rcv-op-none-seated", "warp-rcv-cons-none-seat")
		u, fu := valFor("warp-rcv-op-none-other", "warp-rcv-cons-none-othe")
		set := consensusSet{}
		st := map[string]vrtypes.Status{}
		return setup{f: recoveryFixture(t, []stakingtypes.ValidatorI{fh, fu}, st, set), h: h, u: u, set: set, st: st}
	}

	t.Run("in the set it is scored through warp_updated", func(t *testing.T) {
		s := newSetup(t)
		unseat(t, s.f, s.set, 3, s.u, "55", s.h, s.u)
		s.set[s.u.String()] = true
		em := closeEpoch(t, s.f, 4, s.h, s.u)
		requireWarp(t, s.f, s.u, "59.5", 4) // 55 + 0.10·(100 − 55)
		require.Len(t, eventsFor(em, types.EventTypeWarpUpdated, s.u), 1)
		require.Empty(t, eventsOf(em, types.EventTypeWarpRecovered))
		requireInvariants(t, s.f, 4)
	})

	for _, value := range []string{"65", "70"} {
		t.Run("out of the set at "+value+" it is frozen", func(t *testing.T) {
			s := newSetup(t)
			unseat(t, s.f, s.set, 3, s.u, value, s.h, s.u)
			em := closeEpoch(t, s.f, 4, s.h)
			requireWarp(t, s.f, s.u, value, 3)
			require.Empty(t, eventsOf(em, types.EventTypeWarpRecovered))
			requireInvariants(t, s.f, 4)
		})
	}

	for _, status := range []vrtypes.Status{
		vrtypes.Status_STATUS_JAILED, vrtypes.Status_STATUS_QUARANTINED, vrtypes.Status_STATUS_UNBONDING,
	} {
		t.Run("not ACTIVE: "+status.String(), func(t *testing.T) {
			s := newSetup(t)
			unseat(t, s.f, s.set, 3, s.u, "55", s.h, s.u)
			s.st[s.u.String()] = status
			em := closeEpoch(t, s.f, 4, s.h)
			requireWarp(t, s.f, s.u, "55", 3)
			require.Empty(t, eventsOf(em, types.EventTypeWarpRecovered))
			requireInvariants(t, s.f, 4)
		})
	}

	t.Run("no row: it reads as warp_initial and nothing is written", func(t *testing.T) {
		s := newSetup(t)
		s.set[s.h.String()] = true
		em := closeEpoch(t, s.f, 4, s.h)
		_, found, err := s.f.keeper.GetWarp(s.f.ctx, s.u)
		require.NoError(t, err)
		require.False(t, found, "no row is written")
		require.Empty(t, eventsOf(em, types.EventTypeWarpRecovered))
		requireInvariants(t, s.f, 4)
	})

	t.Run("a last_epoch 0 row is punishment and stays 0", func(t *testing.T) {
		s := newSetup(t)
		s.set[s.h.String()] = true
		require.NoError(t, s.f.keeper.ZeroReputation(s.f.ctx, s.u, 3))
		requireWarp(t, s.f, s.u, "0", 0)
		em := closeEpoch(t, s.f, 4, s.h)
		requireWarp(t, s.f, s.u, "0", 0)
		require.Empty(t, eventsOf(em, types.EventTypeWarpRecovered))
		requireInvariants(t, s.f, 4)
	})
}

// Test 4. V-16 holds after recovery steps, and V-7 and V-16b still pass, on a
// set with a seated validator scored at every close, an unseated one
// recovering from 40, an unseated one frozen at 70 and an unseated one holding
// the punishment row (0, last_epoch 0).
func TestWarpRecovery_InvariantsHoldAcrossRecoverySteps(t *testing.T) {
	h, fh := valFor("warp-rcv-op-inv-seated", "warp-rcv-cons-inv-seat")
	r, fr := valFor("warp-rcv-op-inv-recover", "warp-rcv-cons-inv-reco")
	z, fz := valFor("warp-rcv-op-inv-frozen", "warp-rcv-cons-inv-froz")
	p, fp := valFor("warp-rcv-op-inv-punish", "warp-rcv-cons-inv-puni")
	set := consensusSet{}
	f := recoveryFixture(t, []stakingtypes.ValidatorI{fh, fr, fz, fp}, nil, set)
	unseat(t, f, set, 3, r, "40", h, r, z)
	set[z.String()] = false
	setWarpValue(t, f, z, "70")
	require.NoError(t, f.keeper.ZeroReputation(f.ctx, p, 3))
	requireInvariants(t, f, 3)

	prev := math.LegacyMustNewDecFromStr("40")
	for epoch := uint64(4); epoch <= 20; epoch++ {
		closeEpoch(t, f, epoch, h)
		requireInvariants(t, f, epoch)
		w, found, err := f.keeper.GetWarp(f.ctx, r)
		require.NoError(t, err)
		require.True(t, found)
		require.Equal(t, uint64(3), w.LastEpoch)
		require.True(t, w.Value.GTE(prev), "epoch %d: recovery never lowers WARP", epoch)
		prev = w.Value
	}
	require.True(t, prev.GTE(types.DefaultWarpThreshold()), "from 40 it has crossed by epoch 20, at %s", prev)
	requireWarp(t, f, z, "70", 3)
	requireWarp(t, f, p, "0", 0)
}

// Test 5. WARP never gets in the epoch's way. Parameters that do not validate,
// a row that does not decode and a stored value outside [0, 100] each leave
// the close green, the row as it was and the seated validator scored.
func TestWarpRecovery_FailuresLeaveTheCloseGreenAndTheRowUntouched(t *testing.T) {
	setup := func(t *testing.T) (*fixture, consensusSet, sdk.ValAddress, sdk.ValAddress) {
		t.Helper()
		h, fh := valFor("warp-rcv-op-fail-seated", "warp-rcv-cons-fail-seat")
		u, fu := valFor("warp-rcv-op-fail-unseat", "warp-rcv-cons-fail-unse")
		set := consensusSet{}
		f := recoveryFixture(t, []stakingtypes.ValidatorI{fh, fu}, nil, set)
		unseat(t, f, set, 3, u, "55", h, u)
		return f, set, h, u
	}
	requireSeatedScored := func(t *testing.T, f *fixture, h sdk.ValAddress) {
		t.Helper()
		_, found, err := f.keeper.GetSnapshot(f.ctx, 4, h)
		require.NoError(t, err)
		require.True(t, found, "the seated validator still gets its snapshot")
		ep, found, err := f.keeper.GetEP(f.ctx, h)
		require.NoError(t, err)
		require.True(t, found)
		require.Equal(t, uint64(4), ep.LastEpochUpdate, "and its EP")
	}

	t.Run("WARP parameters that do not validate", func(t *testing.T) {
		f, _, h, u := setup(t)
		p := types.DefaultParams()
		p.WarpRise = math.LegacyZeroDec()
		require.Error(t, p.Validate())
		require.NoError(t, f.keeper.Params.Set(f.ctx, p))
		em := closeEpoch(t, f, 4, h)
		requireWarp(t, f, u, "55", 3)
		require.Empty(t, eventsOf(em, types.EventTypeWarpRecovered))
		requireSeatedScored(t, f, h)
	})

	t.Run("a row that does not decode", func(t *testing.T) {
		f, _, h, u := setup(t)
		key, err := collections.EncodeKeyWithPrefix(types.WarpKey.Bytes(), collections.BytesKey, u.Bytes())
		require.NoError(t, err)
		kv := f.storeService.OpenKVStore(f.ctx)
		garbage := []byte{0xff, 0xff, 0xff}
		require.NoError(t, kv.Set(key, garbage))
		_, _, err = f.keeper.GetWarp(f.ctx, u)
		require.Error(t, err, "the row is unreadable")

		em := closeEpoch(t, f, 4, h)
		raw, err := kv.Get(key)
		require.NoError(t, err)
		require.Equal(t, garbage, raw, "the row is left as it was")
		require.Empty(t, eventsOf(em, types.EventTypeWarpRecovered))
		requireSeatedScored(t, f, h)
	})

	t.Run("a stored value outside [0, 100]", func(t *testing.T) {
		f, _, h, u := setup(t)
		setWarpValue(t, f, u, "-5")
		em := closeEpoch(t, f, 4, h)
		requireWarp(t, f, u, "-5", 3)
		require.Empty(t, eventsOf(em, types.EventTypeWarpRecovered))
		requireSeatedScored(t, f, h)
	})
}

// The outage freeze holds the WARP of the scored validators, whose PS the
// outage distorts; a recovery reads no PS, so it runs in an outage epoch as in
// any other. h2, below the floor, holds half the power of the two scored
// validators, more than a third: epoch 4 is an outage.
func TestWarpRecovery_RunsInAnOutageEpochWhileScoredWarpsAreHeld(t *testing.T) {
	// valFor keeps the first 20 bytes of a seed: they differ early.
	h1, f1 := valFor("op1-rec-outage-seated", "cons1-rec-outage-seat")
	h2, f2 := valFor("op2-rec-outage-seated", "cons2-rec-outage-seat")
	u, fu := valFor("op3-rec-outage-unseat", "cons3-rec-outage-unse")
	set := consensusSet{}
	f := recoveryFixture(t, []stakingtypes.ValidatorI{f1, f2, fu}, nil, set)
	unseat(t, f, set, 3, u, "55", h1, h2, u)
	before1, before2 := warpOf(t, f, h1), warpOf(t, f, h2)

	em := freshEvents(f)
	seedCounters(t, f, h1, 100, 0)
	seedCounters(t, f, h2, 10, 90)
	require.NoError(t, f.keeper.EpochProposerTurns.Set(f.ctx, h1.Bytes(), math.LegacyNewDec(50)))
	require.NoError(t, f.keeper.EpochProposerTurns.Set(f.ctx, h2.Bytes(), math.LegacyNewDec(50)))
	require.NoError(t, f.keeper.ComputeEpoch(f.ctx, 4))

	require.Len(t, eventsOf(em, types.EventTypeOutage), 1, "the epoch is an outage")
	require.Len(t, eventsFor(em, types.EventTypeWarpHeld, h1), 1)
	require.Len(t, eventsFor(em, types.EventTypeWarpHeld, h2), 1)
	require.Empty(t, eventsOf(em, types.EventTypeWarpUpdated))
	requireWarp(t, f, h1, before1, 3)
	requireWarp(t, f, h2, before2, 3)

	requireWarp(t, f, u, "57.5", 3)
	rec := eventsFor(em, types.EventTypeWarpRecovered, u)
	require.Len(t, rec, 1)
	require.Equal(t, decStr("57.5"), attrsOf(rec[0])[types.AttributeKeyWarpAfter])
	require.Empty(t, eventsFor(em, types.EventTypeWarpHeld, u), "an unscored validator is not held")
	requireInvariants(t, f, 4)
}

// Only the WARP parameters gate the recovery. PS v2 parameters that do not
// validate switch off the outage rule and block quality for the close, and
// the seated validator is scored without them; the unseated one still takes
// its recovery step.
func TestWarpRecovery_InvalidPSv2ParamsDoNotStopTheRecovery(t *testing.T) {
	h, fh := valFor("op1-rec-psv2-seated-x", "cons1-rec-psv2-seated")
	u, fu := valFor("op2-rec-psv2-unseated", "cons2-rec-psv2-unseat")
	set := consensusSet{}
	f := recoveryFixture(t, []stakingtypes.ValidatorI{fh, fu}, nil, set)
	unseat(t, f, set, 3, u, "55", h, u)

	p, err := f.keeper.Params.Get(f.ctx)
	require.NoError(t, err)
	p.OutageUptimeFloor = math.LegacyMustNewDecFromStr("0.05")
	require.Error(t, p.ValidatePSv2(), "PS v2 parameters out of bounds")
	require.NoError(t, p.Warp().Validate(), "WARP parameters valid")
	require.NoError(t, f.keeper.Params.Set(f.ctx, p))

	em := closeEpoch(t, f, 4, h)
	require.Len(t, eventsFor(em, types.EventTypeWarpUpdated, h), 1, "the seated validator is scored")
	requireWarp(t, f, u, "57.5", 3)
	rec := eventsFor(em, types.EventTypeWarpRecovered, u)
	require.Len(t, rec, 1)
	require.Equal(t, decStr("55"), attrsOf(rec[0])[types.AttributeKeyWarpBefore])
	require.Equal(t, decStr("57.5"), attrsOf(rec[0])[types.AttributeKeyWarpAfter])
	requireInvariants(t, f, 4)
}

// Two unseated validators below the threshold recover in the same close, in
// the order x/staking's bonded iteration lists them (by power), which here is
// not their address order: the close's events are deterministic and follow
// that walk.
func TestWarpRecovery_SeveralUnseatedValidatorsRecoverInBondedOrder(t *testing.T) {
	h, fh := valFor("op1-rec-order-seated-", "cons1-rec-order-seate")
	uB, fB := valFor("op3-rec-order-second-", "cons3-rec-order-secon")
	uA, fA := valFor("op2-rec-order-first--", "cons2-rec-order-first")
	require.Positive(t, bytes.Compare(uB, uA), "the bonded order is not the address order")
	set := consensusSet{}
	f := recoveryFixture(t, []stakingtypes.ValidatorI{fh, fB, fA}, nil, set)
	unseat(t, f, set, 3, uB, "55", h, uB, uA)
	set[uA.String()] = false
	setWarpValue(t, f, uA, "40")

	em := closeEpoch(t, f, 4, h)
	rec := eventsOf(em, types.EventTypeWarpRecovered)
	require.Len(t, rec, 2)
	require.Equal(t, uB.String(), attrsOf(rec[0])[types.AttributeKeyValidator], "first in the bonded walk")
	require.Equal(t, decStr("57.5"), attrsOf(rec[0])[types.AttributeKeyWarpAfter])
	require.Equal(t, uA.String(), attrsOf(rec[1])[types.AttributeKeyValidator], "second in the bonded walk")
	require.Equal(t, decStr("44"), attrsOf(rec[1])[types.AttributeKeyWarpAfter])
	requireWarp(t, f, uB, "57.5", 3)
	requireWarp(t, f, uA, "44", 3)
	requireInvariants(t, f, 4)
}
