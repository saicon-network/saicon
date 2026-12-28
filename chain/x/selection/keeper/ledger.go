package keeper

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"sort"
	"time"

	"cosmossdk.io/collections"
	corestore "cosmossdk.io/core/store"
	"cosmossdk.io/math"
	abci "github.com/cometbft/cometbft/abci/types"
	cmtprotocrypto "github.com/cometbft/cometbft/proto/tendermint/crypto"
	cmtproto "github.com/cometbft/cometbft/proto/tendermint/types"
	"github.com/cosmos/cosmos-sdk/codec"
	cryptocodec "github.com/cosmos/cosmos-sdk/crypto/codec"
	sdk "github.com/cosmos/cosmos-sdk/types"
	stakingkeeper "github.com/cosmos/cosmos-sdk/x/staking/keeper"
	stakingtypes "github.com/cosmos/cosmos-sdk/x/staking/types"

	"github.com/saicon-network/saicon/chain/x/selection/types"
)

// LedgerStakingKeeper is what the ledger reads of x/staking.
type LedgerStakingKeeper interface {
	GetValidator(ctx context.Context, addr sdk.ValAddress) (stakingtypes.Validator, error)
	IterateLastValidatorPowers(ctx context.Context, handler func(operator sdk.ValAddress, power int64) (stop bool)) error
}

// Ledger is the part of x/selection other modules read: the mirror of what
// CometBFT holds and the stock-power history. It depends on x/staking only, so
// x/participation, x/rewards, x/compliance and x/slashing can take it without
// a dependency cycle (the selection keeper itself reads those modules).
type Ledger struct {
	// Mirror is what CometBFT holds once the updates returned so far take
	// effect, by operator address bytes. Only validators with power > 0.
	Mirror collections.Map[[]byte, types.ConsensusValidator]
	// Stock is the stock-power history, by (consensus address, effective
	// height): every update x/staking produced.
	Stock collections.Map[collections.Pair[[]byte, int64], types.StockRecord]
	// Pending lists the stock records written at its height, which the next
	// block stamps.
	Pending collections.Item[types.PendingStamp]
	// Unwatched holds the consensus addresses of the validators in the mirror
	// that have not signed a block since they entered it (S11 design R5): a
	// validator is added when it enters the mirror and removed once a
	// block's last commit carries its vote, or when it leaves.
	Unwatched collections.KeySet[[]byte]

	staking LedgerStakingKeeper
}

// NewLedger builds the ledger over the selection store.
func NewLedger(storeService corestore.KVStoreService, cdc codec.Codec, staking LedgerStakingKeeper) Ledger {
	sb := collections.NewSchemaBuilder(storeService)
	l := Ledger{
		Mirror: collections.NewMap(sb, types.MirrorKey, "mirror",
			collections.BytesKey, codec.CollValue[types.ConsensusValidator](cdc)),
		Stock: collections.NewMap(sb, types.StockKey, "stock",
			collections.PairKeyCodec(collections.BytesKey, collections.Int64Key), codec.CollValue[types.StockRecord](cdc)),
		Pending:   collections.NewItem(sb, types.PendingKey, "pending", codec.CollValue[types.PendingStamp](cdc)),
		Unwatched: collections.NewKeySet(sb, types.UnwatchedKey, "unwatched", collections.BytesKey),
		staking:   staking,
	}
	if _, err := sb.Build(); err != nil {
		panic(err)
	}
	return l
}

// ConsensusPowers returns the post-update mirror by operator. An empty
// result lets callers distinguish bootstrap from a validator without a seat.
func (l Ledger) ConsensusPowers(ctx context.Context) (map[string]int64, error) {
	powers := make(map[string]int64)
	err := l.Mirror.Walk(ctx, nil, func(op []byte, v types.ConsensusValidator) (bool, error) {
		powers[string(op)] = v.Power
		return false, nil
	})
	return powers, err
}

// InConsensusSet reports whether CometBFT holds the validator (or will, two
// blocks after the last update). An empty mirror is a store not yet
// initialised: every validator counts as in the set, as in stock CometBFT.
func (l Ledger) InConsensusSet(ctx context.Context, val sdk.ValAddress) (bool, error) {
	has, err := l.Mirror.Has(ctx, val)
	if err != nil || has {
		return has, err
	}
	it, err := l.Mirror.Iterate(ctx, nil)
	if err != nil {
		return false, err
	}
	defer func() { _ = it.Close() }()
	return !it.Valid(), nil
}

// StockPowerAt is the power stock CometBFT gave the validator at height h:
// the newest stock record effective at or before h. With no record the
// reported power is returned: before the upgrade CometBFT power was stock
// power.
func (l Ledger) StockPowerAt(ctx context.Context, cons sdk.ConsAddress, h, reported int64) (int64, error) {
	rng := collections.NewPrefixedPairRange[[]byte, int64](cons).EndInclusive(h).Descending()
	it, err := l.Stock.Iterate(ctx, rng)
	if err != nil {
		return 0, err
	}
	defer func() { _ = it.Close() }()
	if !it.Valid() {
		return reported, nil
	}
	rec, err := it.Value()
	if err != nil {
		return 0, err
	}
	return rec.Power, nil
}

// RecordStockUpdates writes the updates x/staking produced in this block into
// the stock-power history, effective two blocks later, except an update whose
// power equals the validator's newest record; stamps the records the previous
// block wrote with this block's time; and prunes, for each validator updated,
// the oldest records no admissible evidence can need.
func (l Ledger) RecordStockUpdates(ctx context.Context, updates []abci.ValidatorUpdate) error {
	sdkCtx := sdk.UnwrapSDKContext(ctx)
	h := sdkCtx.BlockHeight()

	pending, err := l.stampPending(ctx, h, sdkCtx.BlockTime())
	if err != nil {
		return err
	}
	for _, u := range updates {
		cons, err := consAddress(u.PubKey)
		if err != nil {
			return err
		}
		newest, found, err := l.newestStock(ctx, cons)
		if err != nil {
			return err
		}
		if !found || newest.Power != u.Power {
			if err := l.writeStock(ctx, cons, h+2, u.Power, &pending); err != nil {
				return err
			}
		}
		if err := l.prune(ctx, cons); err != nil {
			return err
		}
	}
	return l.savePending(ctx, pending)
}

// newestStock is a validator's newest stock record.
func (l Ledger) newestStock(ctx context.Context, cons sdk.ConsAddress) (types.StockRecord, bool, error) {
	it, err := l.Stock.Iterate(ctx, collections.NewPrefixedPairRange[[]byte, int64](cons).Descending())
	if err != nil {
		return types.StockRecord{}, false, err
	}
	defer func() { _ = it.Close() }()
	if !it.Valid() {
		return types.StockRecord{}, false, nil
	}
	rec, err := it.Value()
	if err != nil {
		return types.StockRecord{}, false, err
	}
	return rec, true, nil
}

// stampPending stamps the records listed by a pending stamp of height h-1 and
// returns the pending stamp to extend at h.
func (l Ledger) stampPending(ctx context.Context, h int64, now time.Time) (types.PendingStamp, error) {
	p, err := l.Pending.Get(ctx)
	if errors.Is(err, collections.ErrNotFound) {
		return types.PendingStamp{Height: h}, nil
	}
	if err != nil {
		return types.PendingStamp{}, err
	}
	if p.Height == h {
		return p, nil
	}
	if p.Height == h-1 {
		for _, s := range p.ConsensusAddresses {
			cons, err := sdk.ConsAddressFromBech32(s)
			if err != nil {
				return types.PendingStamp{}, err
			}
			key := collections.Join([]byte(cons), p.Height+2)
			rec, err := l.Stock.Get(ctx, key)
			if errors.Is(err, collections.ErrNotFound) {
				continue // pruned already
			}
			if err != nil {
				return types.PendingStamp{}, err
			}
			rec.Stamped, rec.TimeBeforeEffective = true, now
			if err := l.Stock.Set(ctx, key, rec); err != nil {
				return types.PendingStamp{}, err
			}
		}
	}
	return types.PendingStamp{Height: h}, nil
}

func (l Ledger) savePending(ctx context.Context, p types.PendingStamp) error {
	if len(p.ConsensusAddresses) == 0 {
		return l.Pending.Remove(ctx)
	}
	return l.Pending.Set(ctx, p)
}

// writeStock writes one stock record and lists it for stamping.
func (l Ledger) writeStock(ctx context.Context, cons sdk.ConsAddress, effective, power int64, pending *types.PendingStamp) error {
	addr := cons.String()
	if err := l.Stock.Set(ctx, collections.Join([]byte(cons), effective), types.StockRecord{
		ConsensusAddress: addr,
		EffectiveHeight:  effective,
		Power:            power,
	}); err != nil {
		return err
	}
	for _, s := range pending.ConsensusAddresses {
		if s == addr {
			return nil
		}
	}
	pending.ConsensusAddresses = append(pending.ConsensusAddresses, addr)
	return nil
}

// prune removes a validator's oldest records that no admissible evidence can
// need: a record whose successor is stamped and whose successor's effective
// height and the time of the block before it are both beyond the evidence
// limits. Evidence older than both is refused by x/evidence, and every
// younger infraction falls at or after the successor's effective height. It
// walks the records from the oldest and stops at the first that must stay, so
// its cost is the records it removes (at most MaxPrunePerUpdate) plus two
// reads, whatever the length of the history.
func (l Ledger) prune(ctx context.Context, cons sdk.ConsAddress) error {
	sdkCtx := sdk.UnwrapSDKContext(ctx)
	ev := sdkCtx.ConsensusParams().Evidence
	if ev == nil || ev.MaxAgeNumBlocks <= 0 {
		return nil
	}
	minHeight := sdkCtx.BlockHeight() - ev.MaxAgeNumBlocks
	minTime := sdkCtx.BlockTime().Add(-ev.MaxAgeDuration)

	it, err := l.Stock.Iterate(ctx, collections.NewPrefixedPairRange[[]byte, int64](cons))
	if err != nil {
		return err
	}
	var (
		drop []int64
		prev *types.StockRecord
	)
	for ; it.Valid() && len(drop) < types.MaxPrunePerUpdate; it.Next() {
		v, err := it.Value()
		if err != nil {
			_ = it.Close()
			return err
		}
		if prev != nil {
			if !v.Stamped || v.EffectiveHeight > minHeight || !v.TimeBeforeEffective.Before(minTime) {
				break
			}
			drop = append(drop, prev.EffectiveHeight)
		}
		prev = &v
	}
	_ = it.Close()
	for _, h := range drop {
		if err := l.Stock.Remove(ctx, collections.Join([]byte(cons), h)); err != nil {
			return err
		}
	}
	return nil
}

// ResetToStock sets the mirror to x/staking's set: the set CometBFT holds in
// stock mode. It is called at genesis and at the upgrade, both while CometBFT
// holds the stock set, and counts every validator of it as watched (the
// chain is signing with that set); with seed, the history is seeded with
// that set, effective two blocks later, and the next block stamps the
// records.
func (l Ledger) ResetToStock(ctx context.Context, seed bool) error {
	sdkCtx := sdk.UnwrapSDKContext(ctx)
	h := sdkCtx.BlockHeight()
	if err := l.Mirror.Clear(ctx, nil); err != nil {
		return err
	}
	// The set CometBFT runs with is the watched set to start from.
	if err := l.Unwatched.Clear(ctx, nil); err != nil {
		return err
	}
	set, err := l.stockSet(ctx)
	if err != nil {
		return err
	}
	var pending types.PendingStamp
	if seed {
		if pending, err = l.stampPending(ctx, h, sdkCtx.BlockTime()); err != nil {
			return err
		}
	}
	for _, d := range set {
		bz, err := d.pubKey.Marshal()
		if err != nil {
			return err
		}
		if err := l.Mirror.Set(ctx, d.operator, types.ConsensusValidator{
			OperatorAddress: d.operator.String(),
			PubKey:          bz,
			Power:           d.power,
		}); err != nil {
			return err
		}
		if !seed {
			continue
		}
		cons, err := consAddress(d.pubKey)
		if err != nil {
			return err
		}
		if err := l.writeStock(ctx, cons, h+2, d.power, &pending); err != nil {
			return err
		}
	}
	if !seed {
		return nil
	}
	return l.savePending(ctx, pending)
}

// member is one validator of a set CometBFT should hold.
type member struct {
	operator sdk.ValAddress
	pubKey   cmtprotocrypto.PublicKey
	power    int64
}

// stockSet is x/staking's set with its powers, by operator bytes.
func (l Ledger) stockSet(ctx context.Context) ([]member, error) {
	var (
		out     []member
		iterErr error
	)
	err := l.staking.IterateLastValidatorPowers(ctx, func(op sdk.ValAddress, power int64) bool {
		if power <= 0 {
			return false
		}
		m, err := l.memberOf(ctx, op, power)
		if err != nil {
			iterErr = err
			return true
		}
		out = append(out, m)
		return false
	})
	if err != nil {
		return nil, err
	}
	if iterErr != nil {
		return nil, iterErr
	}
	sort.Slice(out, func(i, j int) bool { return bytes.Compare(out[i].operator, out[j].operator) < 0 })
	return out, nil
}

// memberOf reads a validator's consensus key.
func (l Ledger) memberOf(ctx context.Context, op sdk.ValAddress, power int64) (member, error) {
	v, err := l.staking.GetValidator(ctx, op)
	if err != nil {
		return member{}, fmt.Errorf("validator %s: %w", op, err)
	}
	pk, err := v.CmtConsPublicKey()
	if err != nil {
		return member{}, fmt.Errorf("validator %s consensus key: %w", op, err)
	}
	return member{operator: op, pubKey: pk, power: power}, nil
}

// apply diffs the set CometBFT should hold against the mirror, writes it into
// the mirror and returns the updates, sorted by operator bytes. A validator
// that enters the mirror is unwatched until it signs; one that leaves is
// forgotten. The unwatched validators' powers are limited to the share limit
// of the total (LimitUnwatched), so that the validators that have signed since
// they entered keep the rest. An empty set is refused: CometBFT must never be
// left without validators.
func (l Ledger) apply(ctx context.Context, set []member, limit math.LegacyDec) ([]abci.ValidatorUpdate, error) {
	if len(set) == 0 {
		return nil, errors.New("refusing to write an empty consensus set")
	}
	want := make(map[string]member, len(set))
	for _, m := range set {
		if m.power <= 0 {
			return nil, fmt.Errorf("validator %s: power %d in a consensus set", m.operator, m.power)
		}
		if _, dup := want[string(m.operator)]; dup {
			return nil, fmt.Errorf("validator %s twice in a consensus set", m.operator)
		}
		want[string(m.operator)] = m
	}
	set, err := l.limitUnwatched(ctx, set, limit)
	if err != nil {
		return nil, err
	}
	for _, m := range set {
		want[string(m.operator)] = m
	}

	type keyed struct {
		op []byte
		u  abci.ValidatorUpdate
	}
	var out []keyed
	held := map[string]bool{}
	it, err := l.Mirror.Iterate(ctx, nil)
	if err != nil {
		return nil, err
	}
	var mirror []collections.KeyValue[[]byte, types.ConsensusValidator]
	for ; it.Valid(); it.Next() {
		kv, err := it.KeyValue()
		if err != nil {
			_ = it.Close()
			return nil, err
		}
		mirror = append(mirror, kv)
	}
	_ = it.Close()

	for _, kv := range mirror {
		var oldPK cmtprotocrypto.PublicKey
		if err := oldPK.Unmarshal(kv.Value.PubKey); err != nil {
			return nil, fmt.Errorf("mirror key of %s: %w", kv.Value.OperatorAddress, err)
		}
		m, ok := want[string(kv.Key)]
		if ok {
			newBz, err := m.pubKey.Marshal()
			if err != nil {
				return nil, err
			}
			if bytes.Equal(newBz, kv.Value.PubKey) {
				held[string(kv.Key)] = true
				if m.power != kv.Value.Power {
					out = append(out, keyed{kv.Key, abci.ValidatorUpdate{PubKey: m.pubKey, Power: m.power}})
					kv.Value.Power = m.power
					if err := l.Mirror.Set(ctx, kv.Key, kv.Value); err != nil {
						return nil, err
					}
				}
				continue
			}
		}
		out = append(out, keyed{kv.Key, abci.ValidatorUpdate{PubKey: oldPK, Power: 0}})
		if err := l.Mirror.Remove(ctx, kv.Key); err != nil {
			return nil, err
		}
		oldCons, err := consAddress(oldPK)
		if err != nil {
			return nil, err
		}
		if err := l.Unwatched.Remove(ctx, oldCons); err != nil {
			return nil, err
		}
	}
	for _, m := range set {
		if held[string(m.operator)] {
			continue
		}
		bz, err := m.pubKey.Marshal()
		if err != nil {
			return nil, err
		}
		out = append(out, keyed{m.operator, abci.ValidatorUpdate{PubKey: m.pubKey, Power: m.power}})
		if err := l.Mirror.Set(ctx, m.operator, types.ConsensusValidator{
			OperatorAddress: m.operator.String(),
			PubKey:          bz,
			Power:           m.power,
		}); err != nil {
			return nil, err
		}
		cons, err := consAddress(m.pubKey)
		if err != nil {
			return nil, err
		}
		if err := l.Unwatched.Set(ctx, cons); err != nil {
			return nil, err
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return bytes.Compare(out[i].op, out[j].op) < 0 })
	updates := make([]abci.ValidatorUpdate, len(out))
	for i, k := range out {
		updates[i] = k.u
	}
	return updates, nil
}

// removeAll removes every validator of the mirror, with a power-0 update
// for each in operator-byte order, and forgets them all. It is the step of a
// block in which x/staking bonds no validator: CometBFT refuses the empty set
// these updates leave, as it refuses x/staking's own on a stock chain.
func (l Ledger) removeAll(ctx context.Context) ([]abci.ValidatorUpdate, error) {
	var updates []abci.ValidatorUpdate
	if err := l.Mirror.Walk(ctx, nil, func(_ []byte, cv types.ConsensusValidator) (bool, error) {
		var pk cmtprotocrypto.PublicKey
		if err := pk.Unmarshal(cv.PubKey); err != nil {
			return true, fmt.Errorf("mirror key of %s: %w", cv.OperatorAddress, err)
		}
		updates = append(updates, abci.ValidatorUpdate{PubKey: pk, Power: 0})
		return false, nil
	}); err != nil {
		return nil, err
	}
	if err := l.Mirror.Clear(ctx, nil); err != nil {
		return nil, err
	}
	if err := l.Unwatched.Clear(ctx, nil); err != nil {
		return nil, err
	}
	return updates, nil
}

// limitUnwatched returns the set with the powers CometBFT is given: a member
// the mirror does not hold under the same key, or holds unwatched, is
// unwatched, and LimitUnwatched bounds their share.
func (l Ledger) limitUnwatched(ctx context.Context, set []member, limit math.LegacyDec) ([]member, error) {
	powers := make([]int64, len(set))
	unwatched := make([]bool, len(set))
	for i, m := range set {
		powers[i] = m.power
		cv, err := l.Mirror.Get(ctx, m.operator)
		if errors.Is(err, collections.ErrNotFound) {
			unwatched[i] = true
			continue
		}
		if err != nil {
			return nil, err
		}
		bz, err := m.pubKey.Marshal()
		if err != nil {
			return nil, err
		}
		if !bytes.Equal(bz, cv.PubKey) {
			unwatched[i] = true
			continue
		}
		cons, err := consAddress(m.pubKey)
		if err != nil {
			return nil, err
		}
		if unwatched[i], err = l.Unwatched.Has(ctx, cons); err != nil {
			return nil, err
		}
	}
	limited := types.LimitUnwatched(powers, unwatched, limit)
	out := make([]member, len(set))
	for i, m := range set {
		m.power = limited[i]
		out[i] = m
	}
	return out, nil
}

// consAddress is the consensus address of a CometBFT public key.
func consAddress(pk cmtprotocrypto.PublicKey) (sdk.ConsAddress, error) {
	k, err := cryptocodec.FromCmtProtoPublicKey(pk)
	if err != nil {
		return nil, err
	}
	return sdk.ConsAddress(k.Address()), nil
}

// MarkSigned records, from a block's last commit, that the validators whose
// vote it carries have signed since they entered the set: every vote but an
// absent one, as x/slashing counts a block signed. It reads nothing when
// every validator of the mirror is watched already.
func (l Ledger) MarkSigned(ctx context.Context, votes []abci.VoteInfo) error {
	it, err := l.Unwatched.Iterate(ctx, nil)
	if err != nil {
		return err
	}
	empty := !it.Valid()
	_ = it.Close()
	if empty {
		return nil
	}
	for _, v := range votes {
		if v.BlockIdFlag == cmtproto.BlockIDFlagAbsent || v.BlockIdFlag == cmtproto.BlockIDFlagUnknown {
			continue
		}
		if err := l.Unwatched.Remove(ctx, v.Validator.Address); err != nil {
			return err
		}
	}
	return nil
}

// current is what CometBFT holds, by operator bytes, each with whether it is
// watched.
func (l Ledger) current(ctx context.Context) ([]types.Held, error) {
	var out []types.Held
	err := l.Mirror.Walk(ctx, nil, func(key []byte, cv types.ConsensusValidator) (bool, error) {
		var pk cmtprotocrypto.PublicKey
		if err := pk.Unmarshal(cv.PubKey); err != nil {
			return true, fmt.Errorf("mirror key of %s: %w", cv.OperatorAddress, err)
		}
		cons, err := consAddress(pk)
		if err != nil {
			return true, err
		}
		unwatched, err := l.Unwatched.Has(ctx, cons)
		if err != nil {
			return true, err
		}
		out = append(out, types.Held{Operator: append([]byte(nil), key...), Power: cv.Power, Watched: !unwatched})
		return false, nil
	})
	return out, err
}

// SlashingAdapter is x/staking as x/slashing sees it, except that a slash
// uses the power stock CometBFT would have given the validator at the
// infraction, not the VP-derived power CometBFT reported (S11 design R4).
// x/slashing and x/evidence pass the infraction height minus
// ValidatorUpdateDelay, so the history is read at that height plus the delay.
type SlashingAdapter struct {
	*stakingkeeper.Keeper
	ledger Ledger
}

// NewSlashingAdapter wraps x/staking's keeper.
func NewSlashingAdapter(sk *stakingkeeper.Keeper, l Ledger) SlashingAdapter {
	return SlashingAdapter{Keeper: sk, ledger: l}
}

// Slash slashes with the stock power at the infraction.
func (a SlashingAdapter) Slash(ctx context.Context, cons sdk.ConsAddress, infractionHeight, power int64, fraction math.LegacyDec) (math.Int, error) {
	p, err := a.ledger.StockPowerAt(ctx, cons, infractionHeight+sdk.ValidatorUpdateDelay, power)
	if err != nil {
		return math.Int{}, err
	}
	return a.Keeper.Slash(ctx, cons, infractionHeight, p, fraction)
}

// SlashWithInfractionReason slashes with the stock power at the infraction.
func (a SlashingAdapter) SlashWithInfractionReason(ctx context.Context, cons sdk.ConsAddress, infractionHeight, power int64, fraction math.LegacyDec, reason stakingtypes.Infraction) (math.Int, error) {
	p, err := a.ledger.StockPowerAt(ctx, cons, infractionHeight+sdk.ValidatorUpdateDelay, power)
	if err != nil {
		return math.Int{}, err
	}
	return a.Keeper.SlashWithInfractionReason(ctx, cons, infractionHeight, p, fraction, reason)
}

var _ types.SlashingStakingKeeper = SlashingAdapter{}
