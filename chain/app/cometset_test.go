package app

import (
	"errors"
	"fmt"
	"sort"
	"testing"
	"time"

	"cosmossdk.io/math"
	abci "github.com/cometbft/cometbft/abci/types"
	cryptoenc "github.com/cometbft/cometbft/crypto/encoding"
	cmtprotocrypto "github.com/cometbft/cometbft/proto/tendermint/crypto"
	cmtproto "github.com/cometbft/cometbft/proto/tendermint/types"
	cmttypes "github.com/cometbft/cometbft/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	stakingtypes "github.com/cosmos/cosmos-sdk/x/staking/types"
	"github.com/stretchr/testify/require"

	selectiontypes "github.com/saicon-network/saicon/chain/x/selection/types"
)

// cometSet replays every block's validator updates into real CometBFT
// validator sets, as CometBFT's state execution does: the updates a block
// returns take effect two heights later, through ValidatorSet's
// UpdateWithChangeSet, which refuses what would halt a chain (a removal of a
// non-member, a duplicate, an empty set, an overflow). Every chain of the
// harness carries one, so every test checks that CometBFT accepts every
// update and that x/selection's mirror is exactly the set CometBFT will hold.
//
// Each block carries the last commit CometBFT would hand the app: a vote of
// every validator of the set in force at the previous height that x/slashing
// has a signing info for (every one with signing on), absent for the ones set
// offline, and shaped by the harness's shapeVotes (testChain.lastCommit). The
// commit is checked to carry more than 2/3 of the power once the validators
// set offline are taken out: a block with less could not have been committed,
// so a test that reaches it has found a chain that stalls.
//
// It keeps its own account of the validators that have not signed since they
// entered the set, from the CometBFT sets and the votes alone, and checks at
// every block that they hold at most max_power_change of the power CometBFT
// will hold (S11 design R5). A set none of whose validators has signed is
// allowed only after a step that reported seating its targets in full
// (selection_set_replaced), in the block in which the last validator that had
// signed left, and until one of the new set signs; while it lasts, such a set
// must not lose a validator x/staking still bonds (bonded, not jailed, power
// above 0), as a stock chain would not (S11 W3d-F1).
//
// A chain a test builds by hand around another app (an import) carries none.
type cometSet struct {
	t *testing.T
	// sets are the sets in force at each height still needed.
	sets map[int64]*cmttypes.ValidatorSet
	last int64
	// signing: every validator of the set is in the commit, signing info or
	// not; otherwise only those x/slashing has a signing info for.
	signing bool
	offline map[string]bool
	// unwatched are the validators (address bytes) that entered and have not
	// signed since.
	unwatched map[string]bool
	// names give the log a readable name per address.
	names map[string]string
	log   []string
	// replaced: the set CometBFT will hold has no validator that has signed
	// since a step reported seating its targets in full.
	replaced bool
}

func newCometSet(t *testing.T, genesis []abci.ValidatorUpdate) *cometSet {
	t.Helper()
	vals, err := cmttypes.PB2TM.ValidatorUpdates(genesis)
	require.NoError(t, err)
	set := cmttypes.NewValidatorSet(vals)
	require.NoError(t, set.ValidateBasic(), "InitChain must give CometBFT a valid set")
	s := &cometSet{
		t:         t,
		sets:      map[int64]*cmttypes.ValidatorSet{1: set, 2: set.Copy()},
		offline:   map[string]bool{},
		unwatched: map[string]bool{},
		names:     map[string]string{},
	}
	for _, n := range []string{"A", "B", "C", "fourth"} {
		s.names[string(newConsKey(n).PubKey().Address())] = n
	}
	return s
}

// at is the set in force at height h.
func (s *cometSet) at(h int64) *cmttypes.ValidatorSet {
	s.t.Helper()
	set, ok := s.sets[h]
	require.True(s.t, ok, "no CometBFT set kept for height %d", h)
	return set
}

// next is the set CometBFT will hold two heights after the last block: the
// one x/selection's mirror describes.
func (s *cometSet) next() *cmttypes.ValidatorSet { return s.at(s.last + 2) }

// lastCommit is the commit of block h-1 that block h carries, and block h's
// proposer (nil without a signer).
func (s *cometSet) lastCommit(c *testChain, h int64) (abci.CommitInfo, []byte) {
	s.t.Helper()
	if h < 2 {
		return abci.CommitInfo{}, nil
	}
	set := s.at(h - 1)
	ctx := c.ctx()
	var b commitBuilder
	var online int64
	for _, v := range set.Validators {
		addr := sdk.ConsAddress(v.Address)
		if s.offline[string(v.Address)] {
			b.add(addr, v.VotingPower, voteAbsent)
			continue
		}
		online += v.VotingPower
		if s.signing || c.app.SlashingKeeper.HasValidatorSigningInfo(ctx, addr) {
			b.add(addr, v.VotingPower, c.shapeOf(addr))
		}
	}
	require.Greater(s.t, 3*online, 2*set.TotalVotingPower(),
		"block %d cannot be committed: the validators online hold %d of %d (%s); the chain stalls",
		h-1, online, set.TotalVotingPower(), s.describe(set))
	return b.result(h - 1)
}

// endBlock replays block h: the votes it carried, then its updates.
func (s *cometSet) endBlock(c *testChain, req abci.CommitInfo, res *abci.ResponseFinalizeBlock) {
	s.t.Helper()
	h := c.height
	require.Equal(s.t, s.last+1, h, "the replay saw every block")
	s.last = h
	for _, v := range req.Votes {
		if v.BlockIdFlag != cmtproto.BlockIDFlagAbsent && v.BlockIdFlag != cmtproto.BlockIDFlagUnknown {
			delete(s.unwatched, string(v.Validator.Address))
		}
	}
	before := s.at(h + 1)
	signedBefore := s.anySigned(before)
	set := before.Copy()
	if len(res.ValidatorUpdates) > 0 {
		vals, err := cmttypes.PB2TM.ValidatorUpdates(res.ValidatorUpdates)
		require.NoError(s.t, err, "height %d", h)
		require.NoError(s.t, set.UpdateWithChangeSet(vals),
			"height %d: CometBFT refuses these updates and halts", h)
		s.log = append(s.log, fmt.Sprintf("h=%d: %d updates, in force at %d: %s", h, len(vals), h+2, s.describe(set)))
	}
	s.sets[h+2] = set
	delete(s.sets, h-2)
	for a := range s.unwatched {
		if !set.HasAddress([]byte(a)) {
			delete(s.unwatched, a)
		}
	}
	for _, v := range set.Validators {
		if !before.HasAddress(v.Address) {
			s.unwatched[string(v.Address)] = true
		}
	}
	reported := eventsOf(res, selectiontypes.EventTypeSetReplaced)
	if s.replaced && !s.anySigned(set) {
		s.requireNoBondedValidatorLost(c, before, set)
	}
	if _, err := c.app.SelectionKeeper.Params.Get(c.ctx()); err != nil {
		// A chain shaped as v0.11.1 leaves it, before the upgrade: no
		// x/selection to report anything.
		signedBefore = false
	}
	switch signedAfter := s.anySigned(set); {
	case signedBefore && !signedAfter:
		require.Len(s.t, reported, 1,
			"height %d: no validator that has signed stays, and no step reported seating its targets in full: %s",
			h, s.describe(set))
		s.replaced = true
		if step := attrOf(reported[0], selectiontypes.AttributeKeyStep); step == "stock step" || step == "eject-only" {
			s.requireStakingSet(c, set, step)
		}
	case signedAfter:
		require.Empty(s.t, reported, "height %d: a full replacement reported, yet a validator that has signed stays: %s", h, s.describe(set))
		s.replaced = false
	default:
		require.Empty(s.t, reported, "height %d: a full replacement reported, yet no validator that has signed was held", h)
	}
	s.requireMirror(c)
	s.requireUnwatchedWithinTheCap(c)
}

// requireNoBondedValidatorLost checks a block that follows a full
// replacement, while no validator of the set has signed: every validator it
// removes is one x/staking no longer bonds (gone, unbonded, jailed or at
// power 0). Removing one that x/staking still bonds would leave the chain on
// a set a stock chain would not hold.
func (s *cometSet) requireNoBondedValidatorLost(c *testChain, before, after *cmttypes.ValidatorSet) {
	s.t.Helper()
	ctx := c.ctx()
	for _, v := range before.Validators {
		if after.HasAddress(v.Address) {
			continue
		}
		val, err := c.app.StakingKeeper.GetValidatorByConsAddr(ctx, sdk.ConsAddress(v.Address))
		if errors.Is(err, stakingtypes.ErrNoValidatorFound) {
			continue
		}
		require.NoError(s.t, err, "height %d", c.height)
		bonded := val.IsBonded() && !val.IsJailed() && val.GetConsensusPower(c.app.StakingKeeper.PowerReduction(ctx)) > 0
		require.False(s.t, bonded,
			"height %d: no validator of the set has signed since a full replacement, and %s, which x/staking still bonds, is removed: %s",
			c.height, s.nameOf(v.Address), s.describe(after))
	}
}

// requireStakingSet checks the block in which a stock or eject-only step
// seated its targets in full: the set CometBFT will hold is x/staking's
// bonded set, validator by validator and power by power.
func (s *cometSet) requireStakingSet(c *testChain, set *cmttypes.ValidatorSet, step string) {
	s.t.Helper()
	ctx := c.ctx()
	bonded, err := c.app.StakingKeeper.GetBondedValidatorsByPower(ctx)
	require.NoError(s.t, err, "height %d", c.height)
	want := map[string]int64{}
	for _, v := range bonded {
		addr, err := v.GetConsAddr()
		require.NoError(s.t, err, "height %d", c.height)
		if p := v.GetConsensusPower(c.app.StakingKeeper.PowerReduction(ctx)); p > 0 && !v.IsJailed() {
			want[s.nameOf(addr)] = p
		}
	}
	got := map[string]int64{}
	for _, v := range set.Validators {
		got[s.nameOf(v.Address)] = v.VotingPower
	}
	require.Equal(s.t, want, got, "height %d: the %s step seated its targets in full, and the set is not x/staking's bonded set", c.height, step)
}

// anySigned says whether a validator of the set has signed since it entered,
// by the replay's own account.
func (s *cometSet) anySigned(set *cmttypes.ValidatorSet) bool {
	for _, v := range set.Validators {
		if !s.unwatched[string(v.Address)] {
			return true
		}
	}
	return false
}

// haltingBlock runs one block whose updates CometBFT is expected to refuse,
// and returns the block and CometBFT's error for its updates (nil if it
// accepts them). CometBFT's state execution stops on that error: the chain
// halts at this block, and the replay ends with it (c.comet is nil after).
func (c *testChain) haltingBlock(step time.Duration, txs ...[]byte) (*abci.ResponseFinalizeBlock, error) {
	c.t.Helper()
	return c.haltingBlockWith(step, nil, txs...)
}

// haltingBlockWith is haltingBlock with the block's misbehaviour list.
func (c *testChain) haltingBlockWith(step time.Duration, misbehavior []abci.Misbehavior, txs ...[]byte) (*abci.ResponseFinalizeBlock, error) {
	c.t.Helper()
	require.NotNil(c.t, c.comet, "the replay is what sees CometBFT refuse the updates")
	commit, proposer := c.lastCommit()
	c.height++
	c.time = c.time.Add(step)
	if proposer == nil {
		proposer = c.consKeys[0].PubKey().Address()
	}
	res, err := c.app.FinalizeBlock(&abci.RequestFinalizeBlock{
		Height:            c.height,
		Time:              c.time,
		Txs:               txs,
		Misbehavior:       misbehavior,
		DecidedLastCommit: commit,
		ProposerAddress:   proposer,
	})
	require.NoError(c.t, err)
	_, err = c.app.Commit()
	require.NoError(c.t, err)
	vals, err := cmttypes.PB2TM.ValidatorUpdates(res.ValidatorUpdates)
	require.NoError(c.t, err)
	refused := c.comet.at(c.height + 1).Copy().UpdateWithChangeSet(vals)
	c.comet = nil
	return res, refused
}

// requireMirror checks that x/selection's mirror is the set CometBFT will
// hold, validator by validator. A chain without x/selection's state (shaped
// as v0.11.1 leaves it, before the upgrade) is not checked.
func (s *cometSet) requireMirror(c *testChain) {
	s.t.Helper()
	ctx := c.ctx()
	if _, err := c.app.SelectionKeeper.Params.Get(ctx); err != nil {
		return
	}
	mirror := map[string]int64{}
	require.NoError(s.t, c.app.SelectionLedger.Mirror.Walk(ctx, nil, func(_ []byte, cv selectiontypes.ConsensusValidator) (bool, error) {
		var pk cmtprotocrypto.PublicKey
		if err := pk.Unmarshal(cv.PubKey); err != nil {
			return true, err
		}
		tm, err := cryptoenc.PubKeyFromProto(pk)
		if err != nil {
			return true, err
		}
		mirror[string(tm.Address())] = cv.Power
		return false, nil
	}))
	comet := map[string]int64{}
	for _, v := range s.next().Validators {
		comet[string(v.Address)] = v.VotingPower
	}
	require.Equal(s.t, comet, mirror, "height %d: the mirror is not the set CometBFT will hold", c.height)
}

// requireUnwatchedWithinTheCap checks that the validators that have not
// signed since they entered hold at most max_power_change of the power
// CometBFT will hold. A set with no validator that has signed is allowed only
// as the result of a reported full replacement, until one of it signs.
func (s *cometSet) requireUnwatchedWithinTheCap(c *testChain) {
	s.t.Helper()
	params, err := c.app.SelectionKeeper.Params.Get(c.ctx())
	if err != nil {
		return
	}
	share := s.unwatchedShare()
	if share.Equal(math.LegacyOneDec()) {
		require.True(s.t, s.replaced,
			"height %d: no validator that has signed is in the set, and no step replaced it in full: %s",
			c.height, s.describe(s.next()))
		s.log = append(s.log, fmt.Sprintf("h=%d: replaced in full, no validator of it has signed yet: %s", c.height, s.describe(s.next())))
		return
	}
	require.False(s.t, share.GT(params.MaxPowerChange),
		"height %d: validators that have not signed hold %s of the power, above the cap %s: %s",
		c.height, share, params.MaxPowerChange, s.describe(s.next()))
}

// unwatchedShare is the share of the power CometBFT will hold that the
// validators that have not signed since they entered hold.
func (s *cometSet) unwatchedShare() math.LegacyDec {
	set := s.next()
	var u int64
	for _, v := range set.Validators {
		if s.unwatched[string(v.Address)] {
			u += v.VotingPower
		}
	}
	return math.LegacyNewDec(u).QuoInt64(set.TotalVotingPower())
}

// setOffline makes a validator (by consensus key name) stop signing, or
// start again.
func (s *cometSet) setOffline(name string, off bool) {
	a := string(newConsKey(name).PubKey().Address())
	if off {
		s.offline[a] = true
	} else {
		delete(s.offline, a)
	}
}

// power is a validator's power (by consensus key name) in the set CometBFT
// will hold; 0 if it is not in it.
func (s *cometSet) power(name string) int64 {
	_, v := s.next().GetByAddress(newConsKey(name).PubKey().Address())
	if v == nil {
		return 0
	}
	return v.VotingPower
}

// isUnwatched says whether a validator (by consensus key name) entered and
// has not signed since, by the replay's own account.
func (s *cometSet) isUnwatched(name string) bool {
	return s.unwatched[string(newConsKey(name).PubKey().Address())]
}

func (s *cometSet) describe(set *cmttypes.ValidatorSet) string {
	var parts []string
	for _, v := range set.Validators {
		n := s.nameOf(v.Address)
		mark := ""
		if s.unwatched[string(v.Address)] {
			mark = "*"
		}
		parts = append(parts, fmt.Sprintf("%s%s:%d", n, mark, v.VotingPower))
	}
	sort.Strings(parts)
	return fmt.Sprint(parts)
}

// nameOf is a validator's name in the log, by consensus address.
func (s *cometSet) nameOf(addr []byte) string {
	if n, ok := s.names[string(addr)]; ok {
		return n
	}
	return fmt.Sprintf("%X", addr[:4])
}

// dump logs every change of the CometBFT set the replay saw.
func (s *cometSet) dump() {
	for _, l := range s.log {
		s.t.Log(l)
	}
}

// requireNames checks the names of the validators CometBFT will hold.
func (s *cometSet) requireNames(want ...string) {
	s.t.Helper()
	var got []string
	for _, v := range s.next().Validators {
		got = append(got, s.names[string(v.Address)])
	}
	sort.Strings(got)
	sort.Strings(want)
	require.Equal(s.t, want, got, s.describe(s.next()))
}
