package keeper

import (
	"bytes"
	"context"
	"errors"
	"sort"
	"strings"
	"testing"

	"cosmossdk.io/core/address"
	"cosmossdk.io/math"
	storetypes "cosmossdk.io/store/types"
	abci "github.com/cometbft/cometbft/abci/types"
	cmtproto "github.com/cometbft/cometbft/proto/tendermint/types"
	addresscodec "github.com/cosmos/cosmos-sdk/codec/address"
	"github.com/cosmos/cosmos-sdk/crypto/keys/ed25519"
	"github.com/cosmos/cosmos-sdk/runtime"
	"github.com/cosmos/cosmos-sdk/testutil"
	sdk "github.com/cosmos/cosmos-sdk/types"
	moduletestutil "github.com/cosmos/cosmos-sdk/types/module/testutil"
	authtypes "github.com/cosmos/cosmos-sdk/x/auth/types"
	stakingtypes "github.com/cosmos/cosmos-sdk/x/staking/types"
	"github.com/stretchr/testify/require"

	compliancetypes "github.com/saicon-network/saicon/chain/x/compliance/types"
	entityregistrytypes "github.com/saicon-network/saicon/chain/x/entityregistry/types"
	participationtypes "github.com/saicon-network/saicon/chain/x/participation/types"
	"github.com/saicon-network/saicon/chain/x/selection/types"
	vrtypes "github.com/saicon-network/saicon/chain/x/validatorregistry/types"
)

// Unit tests of the keeper against fakes of the modules it reads (S11 W3-F11).
// The app tests run the same paths end to end.

type fakeStaking struct {
	vals map[string]stakingtypes.Validator
}

func (f *fakeStaking) ValidatorAddressCodec() address.Codec {
	return addresscodec.NewBech32Codec(sdk.GetConfig().GetBech32ValidatorAddrPrefix())
}

func (f *fakeStaking) ConsensusAddressCodec() address.Codec {
	return addresscodec.NewBech32Codec(sdk.GetConfig().GetBech32ConsensusAddrPrefix())
}

func (f *fakeStaking) GetValidator(_ context.Context, addr sdk.ValAddress) (stakingtypes.Validator, error) {
	v, ok := f.vals[string(addr)]
	if !ok {
		return stakingtypes.Validator{}, stakingtypes.ErrNoValidatorFound
	}
	return v, nil
}

func (f *fakeStaking) ops() []string {
	var out []string
	for op := range f.vals {
		out = append(out, op)
	}
	sort.Strings(out)
	return out
}

func (f *fakeStaking) IterateBondedValidatorsByPower(_ context.Context, fn func(int64, stakingtypes.ValidatorI) bool) error {
	for i, op := range f.ops() {
		if v := f.vals[op]; v.IsBonded() && fn(int64(i), v) {
			break
		}
	}
	return nil
}

func (f *fakeStaking) IterateLastValidatorPowers(_ context.Context, fn func(sdk.ValAddress, int64) bool) error {
	for _, op := range f.ops() {
		v := f.vals[op]
		if v.IsBonded() && !v.IsJailed() && fn(sdk.ValAddress(op), v.GetConsensusPower(sdk.DefaultPowerReduction)) {
			break
		}
	}
	return nil
}

func (f *fakeStaking) PowerReduction(context.Context) math.Int { return sdk.DefaultPowerReduction }

type fakeParticipation struct{}

func (fakeParticipation) GetWarp(context.Context, sdk.ValAddress) (participationtypes.WarpState, bool, error) {
	return participationtypes.WarpState{}, false, nil
}

func (fakeParticipation) WarpParams(context.Context) (participationtypes.WarpParams, error) {
	return participationtypes.WarpParams{
		Fall: math.LegacyNewDec(10), Rise: math.LegacyNewDec(1),
		Initial: math.LegacyNewDec(100), Threshold: math.LegacyNewDec(66),
	}, nil
}

type fakeStakeengine struct{}

func (fakeStakeengine) ValidatorCap(context.Context) (math.Int, error) {
	return math.NewInt(1_000_000_000_000_000), nil
}

func (fakeStakeengine) EntityCap(context.Context) (math.Int, error) {
	return math.NewInt(1_000_000_000_000_000), nil
}

type fakeEntities struct{}

func (fakeEntities) EntityOf(context.Context, sdk.ValAddress) (entityregistrytypes.Member, bool, error) {
	return entityregistrytypes.Member{}, false, nil
}

func (fakeEntities) FrozenSeatOf(context.Context, sdk.ValAddress) (entityregistrytypes.FrozenSeat, bool, error) {
	return entityregistrytypes.FrozenSeat{}, false, nil
}

func (fakeEntities) MaxActiveSeats(context.Context) (uint32, error) { return 75, nil }

type fakeRegistry struct{ status map[string]vrtypes.Status }

func (f *fakeRegistry) GetValidatorStatus(_ context.Context, addr sdk.ValAddress) (vrtypes.Status, bool, error) {
	if s, ok := f.status[string(addr)]; ok {
		return s, true, nil
	}
	return vrtypes.Status_STATUS_ACTIVE, true, nil
}

type fakeCompliance struct{ flagged map[string]bool }

func (f *fakeCompliance) GetCompliance(_ context.Context, addr sdk.ValAddress) (compliancetypes.ComplianceState, bool, error) {
	if f.flagged[string(addr)] {
		return compliancetypes.ComplianceState{Compliant: false}, true, nil
	}
	return compliancetypes.ComplianceState{}, false, nil
}

type fakeRandomness struct{ panicOnRead bool }

func (f *fakeRandomness) LatestClosedRound(context.Context) (uint64, bool, error) {
	if f.panicOnRead {
		panic("randomness store corrupted")
	}
	return 0, false, nil
}

func (f *fakeRandomness) ClosedRoundSeed(context.Context, uint64) ([]byte, bool, bool, error) {
	return nil, false, false, nil
}

func (f *fakeRandomness) FreshWindow(context.Context) (uint64, bool, error) { return 0, false, nil }

type fakeExits struct{ filed map[string]bool }

func (f *fakeExits) HasExit(_ context.Context, val sdk.ValAddress) (bool, error) {
	return f.filed[string(val)], nil
}

type fixture struct {
	t     *testing.T
	ctx   sdk.Context
	k     Keeper
	st    *fakeStaking
	reg   *fakeRegistry
	comp  *fakeCompliance
	rnd   *fakeRandomness
	exits *fakeExits
	vals  []sdk.ValAddress
}

// newFixture: n bonded validators, 100 SCN of power each, the module in
// stock mode with the default parameters (min_seats 1) and an empty mirror.
func newFixture(t *testing.T, n int) *fixture {
	t.Helper()
	key := storetypes.NewKVStoreKey(types.StoreKey)
	ctx := testutil.DefaultContextWithDB(t, key, storetypes.NewTransientStoreKey("transient_test")).Ctx.WithBlockHeight(10)
	cdc := moduletestutil.MakeTestEncodingConfig().Codec
	ss := runtime.NewKVStoreService(key)
	f := &fixture{
		t: t, ctx: ctx,
		st:    &fakeStaking{vals: map[string]stakingtypes.Validator{}},
		reg:   &fakeRegistry{status: map[string]vrtypes.Status{}},
		comp:  &fakeCompliance{flagged: map[string]bool{}},
		rnd:   &fakeRandomness{},
		exits: &fakeExits{filed: map[string]bool{}},
	}
	for i := 0; i < n; i++ {
		op := sdk.ValAddress(bytes.Repeat([]byte{byte(i + 1)}, 20))
		pk := ed25519.GenPrivKeyFromSecret([]byte{byte(i + 1)}).PubKey()
		v, err := stakingtypes.NewValidator(op.String(), pk, stakingtypes.Description{})
		require.NoError(t, err)
		v.Status = stakingtypes.Bonded
		v.Tokens = sdk.TokensFromConsensusPower(100, sdk.DefaultPowerReduction)
		v.DelegatorShares = math.LegacyNewDecFromInt(v.Tokens)
		f.st.vals[string(op)] = v
		f.vals = append(f.vals, op)
	}
	ledger := NewLedger(ss, cdc, f.st)
	f.k = NewKeeper(ss, cdc, addresscodec.NewBech32Codec(sdk.GetConfig().GetBech32AccountAddrPrefix()),
		authtypes.NewModuleAddress(types.GovModuleName), ledger, f.st,
		fakeParticipation{}, fakeStakeengine{}, fakeEntities{}, f.reg, f.comp, f.rnd).WithExits(f.exits)
	params := types.DefaultParams()
	params.MinSeats = 1
	require.NoError(t, f.k.Params.Set(ctx, params))
	require.NoError(t, f.k.State.Set(ctx, types.State{Mode: types.Mode_MODE_STOCK, ModeReason: reasonGenesis}))
	return f
}

func (f *fixture) member(i int, power int64) member {
	f.t.Helper()
	m, err := f.k.ledger.memberOf(f.ctx, f.vals[i], power)
	require.NoError(f.t, err)
	return m
}

func (f *fixture) cons(i int) []byte {
	f.t.Helper()
	c, err := consAddress(f.member(i, 1).pubKey)
	require.NoError(f.t, err)
	return c
}

func attr(ev sdk.Event, key string) string {
	for _, a := range ev.Attributes {
		if a.Key == key {
			return a.Value
		}
	}
	return ""
}

// powers is the update of each validator index in updates.
func (f *fixture) powers(updates []abci.ValidatorUpdate) map[int]int64 {
	f.t.Helper()
	out := map[int]int64{}
	for _, u := range updates {
		for i := range f.vals {
			pk := f.member(i, 1).pubKey
			if bytes.Equal(pk.GetEd25519(), u.PubKey.GetEd25519()) {
				out[i] = u.Power
			}
		}
	}
	require.Len(f.t, out, len(updates))
	return out
}

func (f *fixture) unwatched(i int) bool {
	f.t.Helper()
	has, err := f.k.ledger.Unwatched.Has(f.ctx, f.cons(i))
	require.NoError(f.t, err)
	return has
}

func (f *fixture) vote(i int, flag cmtproto.BlockIDFlag) abci.VoteInfo {
	return abci.VoteInfo{Validator: abci.Validator{Address: f.cons(i), Power: 1}, BlockIdFlag: flag}
}

func dec(s string) math.LegacyDec { return math.LegacyMustNewDecFromStr(s) }

// apply diffs against the mirror, counts an entrant as not yet signed, and
// limits the power of those that have not signed to the cap's share of the
// total.
func TestApplyTracksAndLimitsValidatorsThatHaveNotSigned(t *testing.T) {
	f := newFixture(t, 3)
	l := f.k.ledger

	// Nobody has signed yet: nothing to compare with, the powers stand.
	updates, err := l.apply(f.ctx, []member{f.member(0, 100), f.member(1, 100)}, dec("0.25"))
	require.NoError(t, err)
	require.Equal(t, map[int]int64{0: 100, 1: 100}, f.powers(updates))
	require.True(t, f.unwatched(0))
	require.True(t, f.unwatched(1))

	// 0 signs, 1 is absent.
	require.NoError(t, l.MarkSigned(f.ctx, []abci.VoteInfo{f.vote(0, cmtproto.BlockIDFlagCommit), f.vote(1, cmtproto.BlockIDFlagAbsent)}))
	require.False(t, f.unwatched(0))
	require.True(t, f.unwatched(1))

	// 2 enters: 1 and 2 have not signed and hold 200 of 300; they are
	// scaled to 33 together (a quarter), 16 each.
	updates, err = l.apply(f.ctx, []member{f.member(0, 100), f.member(1, 100), f.member(2, 100)}, dec("0.25"))
	require.NoError(t, err)
	require.Equal(t, map[int]int64{1: 16, 2: 16}, f.powers(updates))
	require.True(t, f.unwatched(2))

	// A nil vote is a signed block, as x/slashing counts it; 1 gets its
	// power back.
	require.NoError(t, l.MarkSigned(f.ctx, []abci.VoteInfo{f.vote(1, cmtproto.BlockIDFlagNil)}))
	updates, err = l.apply(f.ctx, []member{f.member(0, 100), f.member(1, 100), f.member(2, 100)}, dec("0.25"))
	require.NoError(t, err)
	require.Equal(t, map[int]int64{1: 100, 2: 66}, f.powers(updates), "2 alone: 66 of 266, at most a quarter")

	// 2 leaves: removed, and forgotten.
	updates, err = l.apply(f.ctx, []member{f.member(0, 100), f.member(1, 100)}, dec("0.25"))
	require.NoError(t, err)
	require.Equal(t, map[int]int64{2: 0}, f.powers(updates))
	require.False(t, f.unwatched(2))

	// What CometBFT must never be given.
	_, err = l.apply(f.ctx, nil, dec("0.25"))
	require.ErrorContains(t, err, "empty consensus set")
	_, err = l.apply(f.ctx, []member{f.member(0, 0)}, dec("0.25"))
	require.ErrorContains(t, err, "power 0")
	_, err = l.apply(f.ctx, []member{f.member(0, 1), f.member(0, 2)}, dec("0.25"))
	require.ErrorContains(t, err, "twice")
}

// The step's writes are kept only if it neither fails nor panics.
func TestRunCachedKeepsNoPartialWrite(t *testing.T) {
	f := newFixture(t, 1)
	write := func(ctx sdk.Context) error { return f.k.Snapshot.Set(ctx, types.Snapshot{Round: 7}) }

	_, err := runCached(f.ctx, func(ctx sdk.Context) ([]abci.ValidatorUpdate, error) {
		require.NoError(t, write(ctx))
		return nil, errors.New("late failure")
	})
	require.ErrorContains(t, err, "late failure")
	_, err = runCached(f.ctx, func(ctx sdk.Context) ([]abci.ValidatorUpdate, error) {
		require.NoError(t, write(ctx))
		panic("late panic")
	})
	require.ErrorContains(t, err, "panic: late panic")
	_, err = f.k.Snapshot.Get(f.ctx)
	require.Error(t, err, "neither write reached the store")

	_, err = runCached(f.ctx, func(ctx sdk.Context) ([]abci.ValidatorUpdate, error) { return nil, write(ctx) })
	require.NoError(t, err)
	_, err = f.k.Snapshot.Get(f.ctx)
	require.NoError(t, err)
}

// A panic in the step is recovered: EndBlock returns no error, reports the
// failure in an event, keeps the set, and the step's own writes (here the
// vote it had recorded) are gone.
func TestEndBlockRecoversAPanicAndKeepsTheSet(t *testing.T) {
	f := newFixture(t, 2)
	_, err := f.k.ledger.apply(f.ctx, []member{f.member(0, 100), f.member(1, 100)}, dec("0.25"))
	require.NoError(t, err)
	f.rnd.panicOnRead = true
	ctx := f.ctx.WithVoteInfos([]abci.VoteInfo{f.vote(0, cmtproto.BlockIDFlagCommit)}).WithEventManager(sdk.NewEventManager())

	updates, err := f.k.EndBlock(ctx)
	require.NoError(t, err)
	require.Empty(t, updates)
	var failed []string
	for _, ev := range ctx.EventManager().Events() {
		if ev.Type == types.EventTypeStepFailed {
			failed = append(failed, attr(ev, types.AttributeKeyError))
		}
	}
	require.Equal(t, []string{"panic: randomness store corrupted"}, failed)
	require.True(t, f.unwatched(0), "the step's MarkSigned was discarded with it")
	n := 0
	require.NoError(t, f.k.ledger.Mirror.Walk(f.ctx, nil, func([]byte, types.ConsensusValidator) (bool, error) { n++; return false, nil }))
	require.Equal(t, 2, n)
}

// The eject-only step removes the validators x/staking has jailed, unbonded,
// removed or left at power 0, with their seats, and nothing else. When
// x/staking bonds no validator at all, it removes every one, as a stock chain
// does (S11 W3b-F2).
func TestEjectOnlyFollowsStakingFactsOnly(t *testing.T) {
	f := newFixture(t, 4)
	_, err := f.k.ledger.apply(f.ctx, []member{f.member(0, 100), f.member(1, 100), f.member(2, 100), f.member(3, 100)}, dec("0.25"))
	require.NoError(t, err)
	var votes []abci.VoteInfo
	for i := range f.vals {
		require.NoError(t, f.k.Seats.Set(f.ctx, f.vals[i], types.Seat{OperatorAddress: f.vals[i].String()}))
		votes = append(votes, f.vote(i, cmtproto.BlockIDFlagCommit))
	}
	// All four have signed, so validators that have signed stay.
	require.NoError(t, f.k.ledger.MarkSigned(f.ctx, votes))
	// 1 is jailed, 2 has power 0, 3 is non-compliant and out of the registry's
	// ACTIVE: only the first two are staking facts.
	v := f.st.vals[string(f.vals[1])]
	v.Jailed = true
	f.st.vals[string(f.vals[1])] = v
	v = f.st.vals[string(f.vals[2])]
	v.Tokens = math.NewInt(10)
	f.st.vals[string(f.vals[2])] = v
	f.comp.flagged[string(f.vals[3])] = true
	f.reg.status[string(f.vals[3])] = vrtypes.Status_STATUS_QUARANTINED

	ctx := f.ctx.WithEventManager(sdk.NewEventManager())
	updates, err := f.k.ejectOnly(ctx)
	require.NoError(t, err)
	require.Equal(t, map[int]int64{1: 0, 2: 0}, f.powers(updates))
	reasons := map[string]string{}
	for _, ev := range ctx.EventManager().Events() {
		if ev.Type == types.EventTypeSeatEjected {
			reasons[attr(ev, types.AttributeKeyValidator)] = attr(ev, types.AttributeKeyReason)
		}
	}
	require.Equal(t, map[string]string{f.vals[1].String(): types.ReasonJailed, f.vals[2].String(): types.ReasonNotBonded}, reasons)
	for i, want := range []bool{true, false, false, true} {
		has, err := f.k.Seats.Has(f.ctx, f.vals[i])
		require.NoError(t, err)
		require.Equal(t, want, has, "seat %d", i)
	}

	// x/staking bonds no validator any more: every validator CometBFT holds
	// is removed, which CometBFT refuses and the chain stops at, as a stock
	// chain stops.
	for _, i := range []int{0, 3} {
		v := f.st.vals[string(f.vals[i])]
		v.Jailed = true
		f.st.vals[string(f.vals[i])] = v
	}
	ctx = f.ctx.WithEventManager(sdk.NewEventManager())
	updates, err = f.k.ejectOnly(ctx)
	require.NoError(t, err)
	require.Equal(t, map[int]int64{0: 0, 3: 0}, f.powers(updates))
	f.requireNoBondedValidator(ctx, 0, 3)
}

// requireNoBondedValidator: the step reported that x/staking bonds no
// validator, naming the removed ones, and the mirror, the unwatched set and
// the seats are empty.
func (f *fixture) requireNoBondedValidator(ctx sdk.Context, removed ...int) {
	f.t.Helper()
	var ops []string
	for _, i := range removed {
		ops = append(ops, f.vals[i].String())
	}
	var got []string
	for _, ev := range ctx.EventManager().Events() {
		if ev.Type == types.EventTypeNoBondedValidator {
			got = append(got, attr(ev, types.AttributeKeyRemoved))
		}
	}
	require.Equal(f.t, []string{strings.Join(ops, ",")}, got)
	for name, walk := range map[string]func() int{
		"mirror": func() int {
			n := 0
			require.NoError(f.t, f.k.ledger.Mirror.Walk(f.ctx, nil, func([]byte, types.ConsensusValidator) (bool, error) { n++; return false, nil }))
			return n
		},
		"unwatched": func() int {
			n := 0
			require.NoError(f.t, f.k.ledger.Unwatched.Walk(f.ctx, nil, func([]byte) (bool, error) { n++; return false, nil }))
			return n
		},
		"seats": func() int {
			n := 0
			require.NoError(f.t, f.k.Seats.Walk(f.ctx, nil, func([]byte, types.Seat) (bool, error) { n++; return false, nil }))
			return n
		},
	} {
		require.Zero(f.t, walk(), name)
	}
}

// S11 W3b-F1: the eject-only step limits the validators that have not signed
// since they entered, from the powers the mirror holds, as the full step
// would; with the params unreadable it uses the default limit.
func TestEjectOnlyLimitsTheValidatorsThatHaveNotSigned(t *testing.T) {
	f := newFixture(t, 3)
	l := f.k.ledger
	all := []member{f.member(0, 100), f.member(1, 100), f.member(2, 100)}
	_, err := l.apply(f.ctx, all, dec("0.25"))
	require.NoError(t, err)
	require.NoError(t, l.MarkSigned(f.ctx, []abci.VoteInfo{f.vote(0, cmtproto.BlockIDFlagCommit), f.vote(1, cmtproto.BlockIDFlagCommit)}))
	updates, err := l.apply(f.ctx, all, dec("0.25"))
	require.NoError(t, err)
	require.Equal(t, map[int]int64{2: 66}, f.powers(updates), "2 alone has not signed: 66 of 266")

	// 1 is jailed: it leaves, and 2 may hold a quarter of what remains,
	// 33 of 133.
	v := f.st.vals[string(f.vals[1])]
	v.Jailed = true
	f.st.vals[string(f.vals[1])] = v
	updates, err = f.k.ejectOnly(f.ctx)
	require.NoError(t, err)
	require.Equal(t, map[int]int64{1: 0, 2: 33}, f.powers(updates))
	require.True(t, f.unwatched(2))

	// Nothing more leaves: nothing changes.
	updates, err = f.k.ejectOnly(f.ctx)
	require.NoError(t, err)
	require.Empty(t, updates)

	// A tighter limit in the params applies once something leaves; with the
	// params unreadable, the default (a quarter).
	require.NoError(t, f.k.Params.Remove(f.ctx))
	require.True(t, f.k.shareLimit(f.ctx).Equal(types.DefaultMaxPowerChange()))
	params := types.DefaultParams()
	params.MinSeats = 1
	params.MaxPowerChange = dec("0.10")
	require.NoError(t, f.k.Params.Set(f.ctx, params))
	require.True(t, f.k.shareLimit(f.ctx).Equal(dec("0.10")))
}

// S11 W3b-F1/F3: when x/staking has ended the duty of every validator
// CometBFT holds but still bonds others, the eject-only step writes
// x/staking's bonded set in full, as a stock chain writes it.
func TestEjectOnlyWritesTheStakingSetWhenNoHeldValidatorStays(t *testing.T) {
	f := newFixture(t, 4)
	_, err := f.k.ledger.apply(f.ctx, []member{f.member(0, 100), f.member(1, 100)}, dec("0.25"))
	require.NoError(t, err)
	require.NoError(t, f.k.ledger.MarkSigned(f.ctx, []abci.VoteInfo{f.vote(0, cmtproto.BlockIDFlagCommit), f.vote(1, cmtproto.BlockIDFlagCommit)}))
	for _, i := range []int{0, 1} {
		require.NoError(t, f.k.Seats.Set(f.ctx, f.vals[i], types.Seat{OperatorAddress: f.vals[i].String()}))
		v := f.st.vals[string(f.vals[i])]
		v.Jailed = true
		f.st.vals[string(f.vals[i])] = v
	}

	ctx := f.ctx.WithEventManager(sdk.NewEventManager())
	updates, err := f.k.ejectOnly(ctx)
	require.NoError(t, err)
	require.Equal(t, map[int]int64{0: 0, 1: 0, 2: 100, 3: 100}, f.powers(updates))
	require.True(t, f.unwatched(2))
	require.True(t, f.unwatched(3))
	ejected := 0
	for _, ev := range ctx.EventManager().Events() {
		switch ev.Type {
		case types.EventTypeSeatEjected:
			ejected++
		case types.EventTypeNoBondedValidator:
			t.Fatal("x/staking still bonds validators")
		}
	}
	require.Equal(t, 2, ejected)
	require.Equal(t, []string{f.vals[2].String() + "," + f.vals[3].String()}, f.replaced(ctx, "eject-only"))
}

// replaced is the seats of each selection_set_replaced event of the given
// step.
func (f *fixture) replaced(ctx sdk.Context, step string) []string {
	f.t.Helper()
	var out []string
	for _, ev := range ctx.EventManager().Events() {
		if ev.Type == types.EventTypeSetReplaced {
			require.Equal(f.t, step, attr(ev, types.AttributeKeyStep))
			out = append(out, attr(ev, types.AttributeKeySeats))
		}
	}
	return out
}

// S11 W3c2-F1: a held validator that has not signed does not count as
// staying. 0 has signed and is jailed; 1 is held and has not signed; x/staking
// also bonds 2. The eject-only step writes x/staking's set in full, 1 and 2,
// not 1 alone.
func TestEjectOnlyWritesTheStakingSetWhenNoSignedValidatorStays(t *testing.T) {
	f := newFixture(t, 3)
	_, err := f.k.ledger.apply(f.ctx, []member{f.member(0, 100), f.member(1, 100)}, dec("0.25"))
	require.NoError(t, err)
	require.NoError(t, f.k.ledger.MarkSigned(f.ctx, []abci.VoteInfo{f.vote(0, cmtproto.BlockIDFlagCommit), f.vote(1, cmtproto.BlockIDFlagAbsent)}))
	v := f.st.vals[string(f.vals[0])]
	v.Jailed = true
	f.st.vals[string(f.vals[0])] = v

	ctx := f.ctx.WithEventManager(sdk.NewEventManager())
	updates, err := f.k.ejectOnly(ctx)
	require.NoError(t, err)
	require.Equal(t, map[int]int64{0: 0, 2: 100}, f.powers(updates))
	require.True(t, f.unwatched(1))
	require.True(t, f.unwatched(2))
	require.Equal(t, []string{f.vals[1].String() + "," + f.vals[2].String()}, f.replaced(ctx, "eject-only"))

	// Nobody held has signed (the blocks right after): another departure
	// writes x/staking's set again, and it is not a new replacement.
	v = f.st.vals[string(f.vals[2])]
	v.Jailed = true
	f.st.vals[string(f.vals[2])] = v
	ctx = f.ctx.WithEventManager(sdk.NewEventManager())
	updates, err = f.k.ejectOnly(ctx)
	require.NoError(t, err)
	require.Equal(t, map[int]int64{2: 0}, f.powers(updates))
	require.Empty(t, f.replaced(ctx, "eject-only"))
}

// S11 W3d-F1: in selected mode, the eject-only step that writes x/staking's
// set in full also moves the module to stock mode, the end state of the full
// step's fallback: the seats are cleared and the mode reason is "no signed
// seat stays", so the next full step keeps x/staking's set instead of writing
// the seat left alone. If the state cannot be read, the seats are cleared and
// the mode is left to the next full step.
func TestEjectOnlyReplacementMovesToTheStockSet(t *testing.T) {
	setup := func() *fixture {
		f := newFixture(t, 3)
		_, err := f.k.ledger.apply(f.ctx, []member{f.member(0, 100), f.member(1, 100)}, dec("0.25"))
		require.NoError(t, err)
		require.NoError(t, f.k.ledger.MarkSigned(f.ctx, []abci.VoteInfo{f.vote(0, cmtproto.BlockIDFlagCommit)}))
		for _, i := range []int{0, 1} {
			require.NoError(t, f.k.Seats.Set(f.ctx, f.vals[i], types.Seat{OperatorAddress: f.vals[i].String(), Kind: types.SeatKind_SEAT_KIND_RANKING}))
		}
		require.NoError(t, f.k.State.Set(f.ctx, types.State{Mode: types.Mode_MODE_SELECTED, LastRound: 7}))
		v := f.st.vals[string(f.vals[0])]
		v.Jailed = true
		f.st.vals[string(f.vals[0])] = v
		return f
	}
	seats := func(f *fixture) int {
		n := 0
		require.NoError(t, f.k.Seats.Walk(f.ctx, nil, func([]byte, types.Seat) (bool, error) { n++; return false, nil }))
		return n
	}

	f := setup()
	ctx := f.ctx.WithEventManager(sdk.NewEventManager())
	updates, err := f.k.ejectOnly(ctx)
	require.NoError(t, err)
	require.Equal(t, map[int]int64{0: 0, 2: 100}, f.powers(updates))
	require.Equal(t, []string{f.vals[1].String() + "," + f.vals[2].String()}, f.replaced(ctx, "eject-only"))
	st, err := f.k.State.Get(f.ctx)
	require.NoError(t, err)
	require.Equal(t, types.Mode_MODE_STOCK, st.Mode)
	require.Equal(t, reasonNoSignedSeat, st.ModeReason)
	require.Equal(t, uint64(7), st.LastRound, "the state's other fields are kept")
	require.Zero(t, seats(f))
	var fallback []string
	for _, ev := range ctx.EventManager().Events() {
		if ev.Type == types.EventTypeFallback {
			fallback = append(fallback, attr(ev, types.AttributeKeyReason))
		}
	}
	require.Equal(t, []string{reasonNoSignedSeat}, fallback)

	// The next full step is a stock step on a set none of which has signed:
	// x/staking's set again, unchanged, and no new replacement.
	ctx = f.ctx.WithEventManager(sdk.NewEventManager())
	updates, err = f.k.EndBlock(ctx)
	require.NoError(t, err)
	require.Empty(t, updates)
	require.Empty(t, f.replaced(ctx, "stock step"))
	st, err = f.k.State.Get(f.ctx)
	require.NoError(t, err)
	require.Equal(t, types.Mode_MODE_STOCK, st.Mode)

	// The state cannot be read (the full step may have failed on it): the
	// set is written and the seats cleared all the same; the mode is left.
	f = setup()
	require.NoError(t, f.k.State.Remove(f.ctx))
	ctx = f.ctx.WithEventManager(sdk.NewEventManager())
	updates, err = f.k.ejectOnly(ctx)
	require.NoError(t, err)
	require.Equal(t, map[int]int64{0: 0, 2: 100}, f.powers(updates))
	require.Zero(t, seats(f))
	has, err := f.k.State.Has(f.ctx)
	require.NoError(t, err)
	require.False(t, has)
}

// S11 W3d-F1 between rotations: right after a rotation seated its targets in
// full, no seat has signed yet, and a seat x/staking still bonds is ejected
// (here non-compliant). Keeping the seat left would drop a validator a stock
// chain holds from a set none of which has signed; the module moves to the
// stock set instead, and its stock step writes x/staking's set in full.
func TestSeatEjectedRightAfterAFullReplacementMovesToTheStockSet(t *testing.T) {
	f := newFixture(t, 3)
	_, err := f.k.ledger.apply(f.ctx, []member{f.member(1, 100), f.member(2, 100)}, dec("0.25"))
	require.NoError(t, err)
	require.True(t, f.unwatched(1))
	require.True(t, f.unwatched(2))
	for _, i := range []int{1, 2} {
		require.NoError(t, f.k.Seats.Set(f.ctx, f.vals[i], types.Seat{OperatorAddress: f.vals[i].String(), Kind: types.SeatKind_SEAT_KIND_RANKING}))
	}
	require.NoError(t, f.k.State.Set(f.ctx, types.State{Mode: types.Mode_MODE_SELECTED}))

	// Nothing leaves: the seats stay, selected.
	ctx := f.ctx.WithEventManager(sdk.NewEventManager())
	_, err = f.k.EndBlock(ctx)
	require.NoError(t, err)
	st, err := f.k.State.Get(f.ctx)
	require.NoError(t, err)
	require.Equal(t, types.Mode_MODE_SELECTED, st.Mode)

	f.comp.flagged[string(f.vals[1])] = true
	ctx = f.ctx.WithEventManager(sdk.NewEventManager())
	updates, err := f.k.EndBlock(ctx)
	require.NoError(t, err)
	st, err = f.k.State.Get(f.ctx)
	require.NoError(t, err)
	require.Equal(t, types.Mode_MODE_STOCK, st.Mode)
	require.Equal(t, reasonNoSignedSeat, st.ModeReason)
	require.Equal(t, map[int]int64{0: 100}, f.powers(updates), "x/staking's set in full: 1 stays, 0 enters")
	require.Empty(t, f.replaced(ctx, "stock step"), "no validator that has signed was held")
}

// roundOneClosed closes round 1, drawn, and opens no window.
type roundOneClosed struct{}

func (roundOneClosed) LatestClosedRound(context.Context) (uint64, bool, error) { return 1, true, nil }
func (roundOneClosed) ClosedRoundSeed(context.Context, uint64) ([]byte, bool, bool, error) {
	return bytes.Repeat([]byte{7}, 32), true, true, nil
}
func (roundOneClosed) FreshWindow(context.Context) (uint64, bool, error) { return 0, false, nil }

// groupedEntities puts validators in entities by operator.
type groupedEntities struct{ group map[string]string }

func (e groupedEntities) EntityOf(_ context.Context, v sdk.ValAddress) (entityregistrytypes.Member, bool, error) {
	if g, ok := e.group[string(v)]; ok {
		return entityregistrytypes.Member{EntityId: g}, true, nil
	}
	return entityregistrytypes.Member{}, false, nil
}
func (groupedEntities) FrozenSeatOf(context.Context, sdk.ValAddress) (entityregistrytypes.FrozenSeat, bool, error) {
	return entityregistrytypes.FrozenSeat{}, false, nil
}
func (groupedEntities) MaxActiveSeats(context.Context) (uint32, error) { return 75, nil }

// entityCapEngine caps each entity at entityCap.
type entityCapEngine struct{ entityCap math.Int }

func (entityCapEngine) ValidatorCap(context.Context) (math.Int, error) {
	return math.NewInt(1_000_000_000_000_000), nil
}
func (s entityCapEngine) EntityCap(context.Context) (math.Int, error) { return s.entityCap, nil }

// S11 W3e-F1, the reviewer's probe: CometBFT holds 0, which has signed and is
// non-compliant (neither a target nor a leaver). Round 1's targets are 1 and
// 2, of one entity whose stake cap the first takes whole, so the second would
// sit at power 0: seated, it was ejected by refresh in the same block, the
// module fell back to the stock set, which keeps 0, and the block still
// reported a full replacement. The rotation drops that target; the
// replacement it does make is reported after refresh has kept its seats.
func TestRotationDropsAZeroPowerTargetAndReportsTheReplacementAfterRefresh(t *testing.T) {
	f := newFixture(t, 3)
	f.k.randomness = roundOneClosed{}
	f.k.entities = groupedEntities{group: map[string]string{string(f.vals[1]): "G", string(f.vals[2]): "G"}}
	f.k.stakeengine = entityCapEngine{entityCap: sdk.TokensFromConsensusPower(100, sdk.DefaultPowerReduction)}
	_, err := f.k.ledger.apply(f.ctx, []member{f.member(0, 100)}, dec("0.25"))
	require.NoError(t, err)
	require.NoError(t, f.k.ledger.MarkSigned(f.ctx, []abci.VoteInfo{f.vote(0, cmtproto.BlockIDFlagCommit)}))
	require.False(t, f.unwatched(0))
	f.comp.flagged[string(f.vals[0])] = true
	require.NoError(t, f.k.Snapshot.Set(f.ctx, types.Snapshot{Round: 1, Ranking: []string{f.vals[1].String(), f.vals[2].String()}}))

	ctx := f.ctx.WithEventManager(sdk.NewEventManager())
	updates, err := f.k.EndBlock(ctx)
	require.NoError(t, err)
	rotationAt, replacedAt := -1, -1
	for i, ev := range ctx.EventManager().Events() {
		switch ev.Type {
		case types.EventTypeRotation:
			rotationAt = i
		case types.EventTypeSetReplaced:
			replacedAt = i
		case types.EventTypeStepFailed, types.EventTypeFallback, types.EventTypeSeatEjected:
			t.Fatalf("unexpected %s", ev.Type)
		}
	}
	rec, err := f.k.Rotations.Get(f.ctx, 1)
	require.NoError(t, err)
	require.Equal(t, types.RotationOutcome_ROTATION_OUTCOME_APPLIED, rec.Outcome)
	require.Equal(t, rotationReplaced, rec.Reason)
	require.Len(t, rec.Seats, 1)
	seated := rec.Seats[0].OperatorAddress
	require.Contains(t, []string{f.vals[1].String(), f.vals[2].String()}, seated)
	require.Len(t, rec.Dropped, 1, "the target at power 0")
	require.NotEqual(t, seated, rec.Dropped[0])
	st, err := f.k.State.Get(f.ctx)
	require.NoError(t, err)
	require.Equal(t, types.Mode_MODE_SELECTED, st.Mode)
	require.Equal(t, []string{seated}, f.replaced(ctx, "rotation"))
	require.Greater(t, replacedAt, rotationAt, "reported after the rotation, once refresh kept the seats")
	in := 1
	if seated == f.vals[2].String() {
		in = 2
	}
	require.Equal(t, map[int]int64{0: 0, in: 100}, f.powers(updates))
}

// S11 W3f-1 at a rotation: CometBFT holds 1 (held, never signed, round 1's
// only target), 2 (signed, 900) and 3 (signed, 40); 1 and 2 are one entity
// whose stake cap 1 takes whole, so 2 would sit at power 0. Phase 2 held 2
// over at power 0, refresh ejected it in the same block, and the module fell
// back to the stock set. Now 2 is skipped and 3 is held over: a seat that has
// signed holds power, and the set stays selected.
func TestRotationHoldsOverASignedLeaverOnlyAtAPowerAboveZero(t *testing.T) {
	f := newFixture(t, 4)
	f.k.randomness = roundOneClosed{}
	f.k.entities = groupedEntities{group: map[string]string{string(f.vals[1]): "G", string(f.vals[2]): "G"}}
	f.k.stakeengine = entityCapEngine{entityCap: sdk.TokensFromConsensusPower(100, sdk.DefaultPowerReduction)}
	_, err := f.k.ledger.apply(f.ctx, []member{f.member(1, 50), f.member(2, 900), f.member(3, 40)}, dec("1"))
	require.NoError(t, err)
	require.NoError(t, f.k.ledger.MarkSigned(f.ctx, []abci.VoteInfo{f.vote(2, cmtproto.BlockIDFlagCommit), f.vote(3, cmtproto.BlockIDFlagCommit)}))
	require.True(t, f.unwatched(1))
	require.False(t, f.unwatched(2))
	require.False(t, f.unwatched(3))
	require.NoError(t, f.k.Snapshot.Set(f.ctx, types.Snapshot{Round: 1, Ranking: []string{f.vals[1].String()}}))

	ctx := f.ctx.WithEventManager(sdk.NewEventManager())
	updates, err := f.k.EndBlock(ctx)
	require.NoError(t, err)
	for _, ev := range ctx.EventManager().Events() {
		switch ev.Type {
		case types.EventTypeStepFailed, types.EventTypeFallback, types.EventTypeSeatEjected, types.EventTypeSetReplaced:
			t.Fatalf("unexpected %s", ev.Type)
		}
	}
	rec, err := f.k.Rotations.Get(f.ctx, 1)
	require.NoError(t, err)
	require.Equal(t, types.RotationOutcome_ROTATION_OUTCOME_APPLIED, rec.Outcome)
	require.Equal(t, rotationCapNotMet, rec.Reason, "2's 900 leaves")
	require.Equal(t, []string{f.vals[3].String()}, rec.HeldOver)
	var seats []string
	for _, s := range rec.Seats {
		seats = append(seats, s.OperatorAddress)
	}
	require.Equal(t, []string{f.vals[1].String(), f.vals[3].String()}, seats)
	st, err := f.k.State.Get(f.ctx)
	require.NoError(t, err)
	require.Equal(t, types.Mode_MODE_SELECTED, st.Mode)
	require.Equal(t, map[int]int64{1: 33, 2: 0, 3: 100}, f.powers(updates), "1 has not signed: the power limit gives it 33 next to 3's 100")
}

// S11 W3c2-F1 in selected mode: the seat that has signed is ejected and the
// one left has not signed. The module moves to the stock set in that block,
// and the stock step writes x/staking's set in full.
func TestLastSignedSeatEjectedMovesToTheStockSet(t *testing.T) {
	f := newFixture(t, 3)
	_, err := f.k.ledger.apply(f.ctx, []member{f.member(0, 100), f.member(1, 100)}, dec("0.25"))
	require.NoError(t, err)
	require.NoError(t, f.k.ledger.MarkSigned(f.ctx, []abci.VoteInfo{f.vote(0, cmtproto.BlockIDFlagCommit)}))
	for _, i := range []int{0, 1} {
		require.NoError(t, f.k.Seats.Set(f.ctx, f.vals[i], types.Seat{OperatorAddress: f.vals[i].String(), Kind: types.SeatKind_SEAT_KIND_RANKING}))
	}
	require.NoError(t, f.k.State.Set(f.ctx, types.State{Mode: types.Mode_MODE_SELECTED}))

	// Nothing leaves: the seats stay, selected.
	ctx := f.ctx.WithEventManager(sdk.NewEventManager())
	_, err = f.k.EndBlock(ctx)
	require.NoError(t, err)
	st, err := f.k.State.Get(f.ctx)
	require.NoError(t, err)
	require.Equal(t, types.Mode_MODE_SELECTED, st.Mode)

	v := f.st.vals[string(f.vals[0])]
	v.Jailed = true
	f.st.vals[string(f.vals[0])] = v
	ctx = f.ctx.WithEventManager(sdk.NewEventManager())
	updates, err := f.k.EndBlock(ctx)
	require.NoError(t, err)
	for _, ev := range ctx.EventManager().Events() {
		require.NotEqual(t, types.EventTypeStepFailed, ev.Type, attr(ev, types.AttributeKeyError))
	}
	st, err = f.k.State.Get(f.ctx)
	require.NoError(t, err)
	require.Equal(t, types.Mode_MODE_STOCK, st.Mode)
	require.Equal(t, reasonNoSignedSeat, st.ModeReason)
	// 1 was limited to a quarter while 0 had signed (33); with no validator
	// that has signed left, 1 and x/staking's other validator are at their
	// full power.
	require.Equal(t, map[int]int64{0: 0, 1: 100, 2: 100}, f.powers(updates))
	require.Equal(t, []string{f.vals[1].String() + "," + f.vals[2].String()}, f.replaced(ctx, "stock step"))
}

// S11 W3b-F2: in stock mode, when x/staking bonds no validator, the step
// removes every validator CometBFT holds, as x/staking does on a stock chain.
func TestStockStepRemovesEveryValidatorWhenNoneIsBonded(t *testing.T) {
	f := newFixture(t, 2)
	_, err := f.k.ledger.apply(f.ctx, []member{f.member(0, 100), f.member(1, 100)}, dec("0.25"))
	require.NoError(t, err)
	for i := range f.vals {
		v := f.st.vals[string(f.vals[i])]
		v.Status = stakingtypes.Unbonding
		f.st.vals[string(f.vals[i])] = v
	}

	ctx := f.ctx.WithEventManager(sdk.NewEventManager())
	updates, err := f.k.EndBlock(ctx)
	require.NoError(t, err)
	require.Equal(t, map[int]int64{0: 0, 1: 0}, f.powers(updates))
	for _, ev := range ctx.EventManager().Events() {
		require.NotEqual(t, types.EventTypeStepFailed, ev.Type, attr(ev, types.AttributeKeyError))
	}
	f.requireNoBondedValidator(ctx, 0, 1)
}

// W3-F6: what ends a seat is a staking fact; an exit filed, a registry status
// and non-compliance only keep a validator out of the pool.
func TestProfileSeatReasonsAreStakingFacts(t *testing.T) {
	f := newFixture(t, 5)
	e, err := f.k.loadEnv(f.ctx)
	require.NoError(t, err)
	f.exits.filed[string(f.vals[1])] = true
	f.reg.status[string(f.vals[2])] = vrtypes.Status_STATUS_QUARANTINED
	f.comp.flagged[string(f.vals[3])] = true
	v := f.st.vals[string(f.vals[4])]
	v.Jailed = true
	f.st.vals[string(f.vals[4])] = v

	for i, want := range []struct{ seat, pool string }{
		{"", ""},
		{"", types.ReasonExitFiled},
		{"", types.ReasonNotActive},
		{"", types.ReasonNonCompliant},
		{types.ReasonJailed, types.ReasonJailed},
	} {
		_, seat, pool, err := f.k.profile(f.ctx, e, f.vals[i])
		require.NoError(t, err)
		require.Equal(t, want.seat, seat, "validator %d", i)
		require.Equal(t, want.pool, pool, "validator %d", i)
	}
	_, seat, _, err := f.k.profile(f.ctx, e, sdk.ValAddress(bytes.Repeat([]byte{99}, 20)))
	require.NoError(t, err)
	require.Equal(t, types.ReasonNotBonded, seat, "a validator x/staking does not know")
}

// SelectionInvariant breaks on an empty mirror, a seat outside the mirror, a
// mirror entry without a seat in selected mode, and seats in stock mode.
func TestSelectionInvariantBreaks(t *testing.T) {
	f := newFixture(t, 2)
	msg, broken := f.k.SelectionInvariant(f.ctx)
	require.True(t, broken)
	require.Contains(t, msg, "the consensus set is empty")

	_, err := f.k.ledger.apply(f.ctx, []member{f.member(0, 100)}, dec("0.25"))
	require.NoError(t, err)
	_, broken = f.k.SelectionInvariant(f.ctx)
	require.False(t, broken)

	require.NoError(t, f.k.Seats.Set(f.ctx, f.vals[1], types.Seat{OperatorAddress: f.vals[1].String()}))
	msg, broken = f.k.SelectionInvariant(f.ctx)
	require.True(t, broken)
	require.Contains(t, msg, "1 seats in stock mode")

	require.NoError(t, f.k.State.Set(f.ctx, types.State{Mode: types.Mode_MODE_SELECTED}))
	msg, broken = f.k.SelectionInvariant(f.ctx)
	require.True(t, broken)
	require.Contains(t, msg, "seat "+f.vals[1].String()+" not in the consensus set")
	require.Contains(t, msg, f.vals[0].String()+" in the consensus set without a seat")
}

// rotationInvariant breaks on each rule of a rotation's seats.
func TestRotationInvariantBreaks(t *testing.T) {
	op := func(i byte) string { return sdk.ValAddress(bytes.Repeat([]byte{i}, 20)).String() }
	snap := &types.Snapshot{Candidates: []types.Candidate{
		{OperatorAddress: op(1), Group: "g", Rank: 1},
		{OperatorAddress: op(2), Group: "g", Rank: 2},
		{OperatorAddress: op(3), Group: "h", Rank: 0},
	}}
	previous := []types.Held{{Operator: sdk.ValAddress(bytes.Repeat([]byte{4}, 20)), Power: 1}}
	seat := func(i byte, kind types.SeatKind) types.Seat {
		return types.Seat{OperatorAddress: op(i), Kind: kind}
	}
	good := types.Rotation{Snapshot: snap, CapMet: true, Seats: []types.Seat{
		seat(1, types.SeatKind_SEAT_KIND_RANKING), seat(4, types.SeatKind_SEAT_KIND_HELD_OVER),
	}}
	_, broken := rotationInvariant(good, previous, 1, 4)
	require.False(t, broken)

	for _, c := range []struct {
		name string
		edit func(*types.Rotation)
		max  uint32
		want string
	}{
		{"over the seat count", func(r *types.Rotation) {}, 1, "2 seats, more than the seat count 1"},
		{"outside the pool", func(r *types.Rotation) { r.Seats[0] = seat(3, types.SeatKind_SEAT_KIND_LOTTERY) }, 4, op(3) + " seated outside the pool"},
		{"group cap", func(r *types.Rotation) { r.Seats = append(r.Seats, seat(2, types.SeatKind_SEAT_KIND_RANKING)) }, 4, "group g holds more than 1 seats"},
		{"held over from outside", func(r *types.Rotation) { r.Seats[1] = seat(5, types.SeatKind_SEAT_KIND_HELD_OVER) }, 4, op(5) + " held over from outside the previous set"},
		{"stock kind", func(r *types.Rotation) { r.Seats[1] = seat(4, types.SeatKind_SEAT_KIND_STOCK) }, 4, "has seat kind SEAT_KIND_STOCK"},
		{"exempt with the cap met", func(r *types.Rotation) { r.Exempt = op(1) }, 4, "exempt entrant " + op(1) + " with the cap met"},
		{"exempt not seated", func(r *types.Rotation) { r.Exempt, r.CapMet = op(2), false }, 4, "exempt entrant " + op(2) + " not seated"},
		{"exempt already held", func(r *types.Rotation) { r.Exempt, r.CapMet = op(4), false }, 4, "exempt entrant " + op(4) + " was already in the set"},
	} {
		rec := good
		rec.Seats = append([]types.Seat(nil), good.Seats...)
		c.edit(&rec)
		msg, broken := rotationInvariant(rec, previous, 1, c.max)
		require.True(t, broken, c.name)
		require.Contains(t, msg, c.want, c.name)
	}
}
