package keeper_test

import (
	"context"
	"testing"
	"time"

	"cosmossdk.io/math"
	"github.com/cosmos/cosmos-sdk/crypto/keys/ed25519"
	sdk "github.com/cosmos/cosmos-sdk/types"
	stakingtypes "github.com/cosmos/cosmos-sdk/x/staking/types"
	"github.com/stretchr/testify/require"
)

// scn is one SCN in nscn.
const scn = int64(100_000_000)

// fakeStaking is a stateful x/staking double for the exit tests: validators with
// tokens, shares, a minimum self-delegation, a bond status and a jail flag; the
// operator's own delegation as shares; and a record of every Undelegate and Jail.
type fakeStaking struct {
	stubStakingKeeper

	vals       map[string]*stakingtypes.Validator // by operator bytes
	own        map[string]math.LegacyDec          // operator's own shares, by operator bytes
	maxEntries map[string]bool
	consToVal  map[string]string

	undelegateErr error
	completion    time.Time
	// onUndelegate runs after a successful Undelegate (e.g. to model x/staking
	// removing a fully-unbonded validator and firing AfterValidatorRemoved).
	onUndelegate func(ctx context.Context, val sdk.ValAddress)

	undelegated []string
	jailed      []string

	// The operator's own unbonding entries, by validator bytes, with x/staking's
	// id index and counter, so the 50-day hold (v0.12.0) runs against them:
	// Undelegate creates one entry and fires afterUnbonding as x/staking fires
	// AfterUnbondingInitiated (an error is only recorded, as x/staking only logs
	// it); UnbondingCanComplete pays a matured, released entry into paid.
	ubds           map[string]*stakingtypes.UnbondingDelegation
	index          map[uint64]string
	lastID         uint64
	afterUnbonding func(ctx context.Context, id uint64) error
	hookErr        error
	paid           map[string]math.Int
}

func newFakeStaking() *fakeStaking {
	return &fakeStaking{
		vals: map[string]*stakingtypes.Validator{}, own: map[string]math.LegacyDec{},
		maxEntries: map[string]bool{}, consToVal: map[string]string{},
		completion: time.Date(2026, 12, 31, 0, 0, 0, 0, time.UTC),
		ubds:       map[string]*stakingtypes.UnbondingDelegation{}, index: map[uint64]string{},
		paid: map[string]math.Int{},
	}
}

// addValidator creates a staking validator holding ownSCN of the operator's own
// stake plus otherSCN delegated by others, bonded or not.
func (f *fakeStaking) addValidator(t *testing.T, val sdk.ValAddress, ownSCN, otherSCN int64, bonded bool) *stakingtypes.Validator {
	t.Helper()
	pk := ed25519.GenPrivKeyFromSecret(val.Bytes()).PubKey()
	v, err := stakingtypes.NewValidator(val.String(), pk, stakingtypes.Description{})
	require.NoError(t, err)
	total := math.NewInt((ownSCN + otherSCN) * scn)
	v.Tokens = total
	v.DelegatorShares = math.LegacyNewDecFromInt(total)
	v.MinSelfDelegation = math.OneInt()
	if bonded {
		v.Status = stakingtypes.Bonded
	}
	f.vals[string(val)] = &v
	if ownSCN > 0 {
		f.own[string(val)] = math.LegacyNewDec(ownSCN * scn)
	}
	f.consToVal[string(pk.Address())] = string(val)
	return &v
}

func (f *fakeStaking) GetValidator(_ context.Context, addr sdk.ValAddress) (stakingtypes.Validator, error) {
	v, ok := f.vals[string(addr)]
	if !ok {
		return stakingtypes.Validator{}, stakingtypes.ErrNoValidatorFound
	}
	return *v, nil
}

func (f *fakeStaking) GetDelegation(_ context.Context, del sdk.AccAddress, val sdk.ValAddress) (stakingtypes.Delegation, error) {
	sh, ok := f.own[string(val)]
	if !ok || string(del) != string(val) {
		return stakingtypes.Delegation{}, stakingtypes.ErrNoDelegation
	}
	return stakingtypes.Delegation{DelegatorAddress: del.String(), ValidatorAddress: val.String(), Shares: sh}, nil
}

func (f *fakeStaking) HasMaxUnbondingDelegationEntries(_ context.Context, _ sdk.AccAddress, val sdk.ValAddress) (bool, error) {
	return f.maxEntries[string(val)], nil
}

func (f *fakeStaking) Undelegate(ctx context.Context, del sdk.AccAddress, val sdk.ValAddress, shares math.LegacyDec) (time.Time, math.Int, error) {
	if f.undelegateErr != nil {
		return time.Time{}, math.Int{}, f.undelegateErr
	}
	v := f.vals[string(val)]
	amt := v.TokensFromShares(shares).TruncateInt()
	v.Tokens = v.Tokens.Sub(amt)
	v.DelegatorShares = v.DelegatorShares.Sub(shares)
	delete(f.own, string(val))
	if v.IsBonded() {
		v.Jailed = true // below MinSelfDelegation, as x/staking's Unbond does
	}
	f.undelegated = append(f.undelegated, val.String())
	if f.onUndelegate != nil {
		f.onUndelegate(ctx, val)
	}
	f.lastID++
	id := f.lastID
	ubd, ok := f.ubds[string(val)]
	if !ok {
		ubd = &stakingtypes.UnbondingDelegation{DelegatorAddress: del.String(), ValidatorAddress: val.String()}
		f.ubds[string(val)] = ubd
	}
	ubd.Entries = append(ubd.Entries, stakingtypes.NewUnbondingDelegationEntry(
		sdk.UnwrapSDKContext(ctx).BlockHeight(), f.completion, amt, id))
	f.index[id] = string(val)
	if f.afterUnbonding != nil {
		if err := f.afterUnbonding(ctx, id); err != nil {
			f.hookErr = err
		}
	}
	return f.completion, amt, nil
}

// entry returns the entry carrying id in the unbonding the index names.
func (f *fakeStaking) entry(id uint64) (*stakingtypes.UnbondingDelegation, int, error) {
	v, ok := f.index[id]
	if !ok {
		return nil, -1, stakingtypes.ErrNoUnbondingDelegation
	}
	ubd := f.ubds[v]
	for i, e := range ubd.Entries {
		if e.UnbondingId == id {
			return ubd, i, nil
		}
	}
	return nil, -1, stakingtypes.ErrUnbondingNotFound
}

func (f *fakeStaking) GetUnbondingDelegation(_ context.Context, _ sdk.AccAddress, val sdk.ValAddress) (stakingtypes.UnbondingDelegation, error) {
	ubd, ok := f.ubds[string(val)]
	if !ok || len(ubd.Entries) == 0 {
		return stakingtypes.UnbondingDelegation{}, stakingtypes.ErrNoUnbondingDelegation
	}
	out := *ubd
	out.Entries = append([]stakingtypes.UnbondingDelegationEntry(nil), ubd.Entries...)
	return out, nil
}

func (f *fakeStaking) GetUnbondingType(_ context.Context, id uint64) (stakingtypes.UnbondingType, error) {
	if _, ok := f.index[id]; !ok {
		return 0, stakingtypes.ErrNoUnbondingType
	}
	return stakingtypes.UnbondingType_UnbondingDelegation, nil
}

func (f *fakeStaking) GetUnbondingDelegationByUnbondingID(ctx context.Context, id uint64) (stakingtypes.UnbondingDelegation, error) {
	v, ok := f.index[id]
	if !ok {
		return stakingtypes.UnbondingDelegation{}, stakingtypes.ErrNoUnbondingDelegation
	}
	return f.GetUnbondingDelegation(ctx, nil, sdk.ValAddress(v))
}

func (f *fakeStaking) PutUnbondingOnHold(_ context.Context, id uint64) error {
	ubd, i, err := f.entry(id)
	if err != nil {
		return err
	}
	ubd.Entries[i].UnbondingOnHoldRefCount++
	return nil
}

func (f *fakeStaking) UnbondingCanComplete(ctx context.Context, id uint64) error {
	ubd, i, err := f.entry(id)
	if err != nil {
		return err
	}
	if !ubd.Entries[i].OnHold() {
		return stakingtypes.ErrUnbondingOnHoldRefCountNegative
	}
	ubd.Entries[i].UnbondingOnHoldRefCount--
	if !ubd.Entries[i].OnHold() && ubd.Entries[i].IsMature(sdk.UnwrapSDKContext(ctx).BlockTime()) {
		v := f.index[id]
		prev, ok := f.paid[v]
		if !ok {
			prev = math.ZeroInt()
		}
		f.paid[v] = prev.Add(ubd.Entries[i].Balance)
		ubd.RemoveEntry(int64(i))
		delete(f.index, id)
	}
	return nil
}

func (f *fakeStaking) IncrementUnbondingID(context.Context) (uint64, error) {
	f.lastID++
	return f.lastID, nil
}

func (f *fakeStaking) SetUnbondingDelegation(_ context.Context, ubd stakingtypes.UnbondingDelegation) error {
	v, err := sdk.ValAddressFromBech32(ubd.ValidatorAddress)
	if err != nil {
		return err
	}
	cp := ubd
	cp.Entries = append([]stakingtypes.UnbondingDelegationEntry(nil), ubd.Entries...)
	f.ubds[string(v)] = &cp
	return nil
}

func (f *fakeStaking) SetUnbondingDelegationByUnbondingID(_ context.Context, ubd stakingtypes.UnbondingDelegation, id uint64) error {
	v, err := sdk.ValAddressFromBech32(ubd.ValidatorAddress)
	if err != nil {
		return err
	}
	f.index[id] = string(v)
	return nil
}

func (f *fakeStaking) GetBondedValidatorsByPower(context.Context) ([]stakingtypes.Validator, error) {
	var out []stakingtypes.Validator
	for _, v := range f.vals {
		if v.IsBonded() {
			out = append(out, *v)
		}
	}
	return out, nil
}

func (f *fakeStaking) Jail(_ context.Context, cons sdk.ConsAddress) error {
	op := f.consToVal[string(cons)]
	f.vals[op].Jailed = true
	f.jailed = append(f.jailed, sdk.ValAddress(op).String())
	return nil
}
