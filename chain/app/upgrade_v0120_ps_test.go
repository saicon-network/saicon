package app

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"cosmossdk.io/collections"
	"cosmossdk.io/log"
	"cosmossdk.io/math"
	"github.com/cosmos/cosmos-sdk/codec"
	sdk "github.com/cosmos/cosmos-sdk/types"
	govtypes "github.com/cosmos/cosmos-sdk/x/gov/types"
	govv1 "github.com/cosmos/cosmos-sdk/x/gov/types/v1"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/encoding/protowire"

	participationtypes "github.com/saicon-network/saicon/chain/x/participation/types"
)

// openProposalWithVotes submits a proposal (the next id) that changes nothing,
// and has the given accounts vote YES in the next block. It returns the id; the
// proposal stays in its voting period for the harness's 10 seconds.
func (c *testChain) openProposalWithVotes(voters ...acct) uint64 {
	c.t.Helper()
	id, err := c.app.GovKeeper.ProposalID.Peek(c.ctx())
	require.NoError(c.t, err)
	gp, err := c.app.GovKeeper.Params.Get(c.ctx())
	require.NoError(c.t, err)
	pp, err := c.app.ParticipationKeeper.Params.Get(c.ctx())
	require.NoError(c.t, err)
	msg := &participationtypes.MsgUpdateParams{Authority: c.govAddr().String(), Params: pp}
	submit, err := govv1.NewMsgSubmitProposal([]sdk.Msg{msg}, gp.MinDeposit, c.delegators[0].addr.String(),
		"", "S11 test proposal", "S11 test proposal", false)
	require.NoError(c.t, err)
	c.deliverOK(c.delegators[0], submit)
	var votes [][]byte
	for _, v := range voters {
		votes = append(votes, c.signedTx(v, govv1.NewMsgVote(v.addr, id, govv1.OptionYes, "")))
	}
	res := c.nextBlock(time.Second, votes...)
	for _, r := range res.TxResults {
		require.Equal(c.t, uint32(0), r.Code, r.Log)
	}
	open, err := c.app.GovKeeper.VotingPeriodProposals.Has(c.ctx(), id)
	require.NoError(c.t, err)
	require.True(c.t, open)
	return id
}

// preS11Participation puts x/participation back where v0.11.1 leaves it:
// consensus version 2, params without the three PS v2 fields (they read back as
// zeros), and no governance record, since the hooks that write it did not
// exist.
func preS11Participation(t *testing.T, c *testChain) {
	t.Helper()
	ctx := c.ctx()
	pk := c.app.ParticipationKeeper
	p, err := pk.Params.Get(ctx)
	require.NoError(t, err)
	p.EpochLengthBlocks = 37
	p.OutageUptimeFloor, p.OutageShareThreshold, p.BlockQualityMinExpected = math.LegacyDec{}, math.LegacyDec{}, math.LegacyDec{}
	require.NoError(t, pk.Params.Set(ctx, p))
	require.NoError(t, pk.EpochGovProposals.Clear(ctx, nil))
	require.NoError(t, pk.GovVotes.Clear(ctx, nil))
	require.NoError(t, pk.EpochBlocksProposed.Clear(ctx, nil))
	require.NoError(t, pk.EpochProposerTurns.Clear(ctx, nil))
	vm, err := c.app.UpgradeKeeper.GetModuleVersionMap(ctx)
	require.NoError(t, err)
	vm[participationtypes.ModuleName] = 2
	require.NoError(t, c.app.UpgradeKeeper.SetModuleVersionMap(ctx, vm))

	got, err := pk.Params.Get(ctx)
	require.NoError(t, err)
	require.NoError(t, got.ValidateWarp())
	require.Error(t, got.ValidatePSv2(), "a v0.11.1 store has no PS v2 parameters")
}

func govRecord(t *testing.T, c *testChain, ctx sdk.Context) (ids []uint64, votes []collections.Pair[uint64, []byte]) {
	t.Helper()
	pk := c.app.ParticipationKeeper
	require.NoError(t, pk.EpochGovProposals.Walk(ctx, nil, func(id uint64) (bool, error) {
		ids = append(ids, id)
		return false, nil
	}))
	require.NoError(t, pk.GovVotes.Walk(ctx, nil, func(k collections.Pair[uint64, []byte]) (bool, error) {
		votes = append(votes, k)
		return false, nil
	}))
	return ids, votes
}

// upgradeV0120PS on a v0.11.1-shaped state, called directly, then with
// x/participation's 2 -> 3 migration after it (the handler's order is W1's):
// the DevNet values are in force and validate, the stored epoch length and
// WARP params are kept, the proposal still in its voting period and the vote
// validator A's operator cast on it before the upgrade are seeded, the vote of
// an account that is no validator is not, and the handler logs what it did.
func TestUpgradeV0120PS_OnV0111State(t *testing.T) {
	c := newTestChain(t)
	id := c.openProposalWithVotes(c.vals[0], c.delegators[1])
	preS11Participation(t, c)

	var logs strings.Builder
	ctx := c.ctx().WithLogger(log.NewLogger(&logs, log.ColorOption(false)))
	require.NoError(t, upgradeV0120PS(ctx, c.app))

	p, err := c.app.ParticipationKeeper.Params.Get(ctx)
	require.NoError(t, err)
	require.NoError(t, p.Validate())
	require.Equal(t, "0.500000000000000000", p.OutageUptimeFloor.String())
	require.Equal(t, "0.333333333333333333", p.OutageShareThreshold.String())
	require.Equal(t, "3.000000000000000000", p.BlockQualityMinExpected.String())
	require.Equal(t, uint64(37), p.EpochLengthBlocks, "the stored epoch length is kept")
	require.Equal(t, participationtypes.DefaultWarpFall(), p.WarpFall)
	require.True(t, p.Equal(withPSv2(p, participationtypes.DefaultParams())), "the DevNet values are the defaults")

	ids, votes := govRecord(t, c, ctx)
	require.Equal(t, []uint64{id}, ids)
	require.Len(t, votes, 1, "only the operator's vote is recorded")
	require.Equal(t, id, votes[0].K1())
	require.Equal(t, c.vals[0].val.Bytes(), votes[0].K2())

	out := logs.String()
	require.Contains(t, out, "v0.12.0: PS v2 params in force")
	require.Contains(t, out, "open_proposals=1")
	require.Contains(t, out, "operator_votes_seeded=1")
	require.NotContains(t, out, "not seeded")

	vm, err := c.app.UpgradeKeeper.GetModuleVersionMap(ctx)
	require.NoError(t, err)
	after, err := c.app.ModuleManager.RunMigrations(ctx, c.app.Configurator(), vm)
	require.NoError(t, err)
	require.Equal(t, uint64(3), after[participationtypes.ModuleName])
	p2, err := c.app.ParticipationKeeper.Params.Get(ctx)
	require.NoError(t, err)
	require.True(t, p.Equal(p2), "the migration writes the same values")
}

// The participation params exactly as the DevNet's v0.11.1 stores them, fields
// 1-6 only (epoch_length_blocks 100, ep_decay 0, warp_fall 0.65, warp_rise
// 0.10, warp_initial 80, warp_threshold 65; read from the public REST on
// 2026-12-03), upgraded in both orders the handler could use: the PS v2
// values are in force and validate, and the stored fields are kept.
func TestUpgradeV0120PS_OnByteExactV0111Params(t *testing.T) {
	for _, order := range []string{"migrations then upgradeV0120PS", "upgradeV0120PS then migrations"} {
		t.Run(order, func(t *testing.T) {
			c := newTestChain(t)
			ctx := c.ctx()
			var raw []byte
			raw = protowire.AppendTag(raw, 1, protowire.VarintType)
			raw = protowire.AppendVarint(raw, 100)
			for i, v := range []string{"0", "0.65", "0.10", "80", "65"} {
				b, err := math.LegacyMustNewDecFromStr(v).Marshal()
				require.NoError(t, err)
				raw = protowire.AppendTag(raw, protowire.Number(i+2), protowire.BytesType)
				raw = protowire.AppendBytes(raw, b)
			}
			ctx.KVStore(c.app.GetKey(participationtypes.StoreKey)).Set(participationtypes.ParamsKey, raw)
			old, err := c.app.ParticipationKeeper.Params.Get(ctx)
			require.NoError(t, err)
			require.True(t, old.OutageUptimeFloor.IsNil(), "no PS v2 field is stored")
			require.NoError(t, old.ValidateWarp())
			require.Error(t, old.ValidatePSv2())

			vm, err := c.app.UpgradeKeeper.GetModuleVersionMap(ctx)
			require.NoError(t, err)
			vm[participationtypes.ModuleName] = 2
			migrate := func() {
				after, err := c.app.ModuleManager.RunMigrations(ctx, c.app.Configurator(), vm)
				require.NoError(t, err)
				require.Equal(t, uint64(3), after[participationtypes.ModuleName])
			}
			if strings.HasPrefix(order, "migrations") {
				migrate()
				require.NoError(t, upgradeV0120PS(ctx, c.app))
			} else {
				require.NoError(t, upgradeV0120PS(ctx, c.app))
				migrate()
			}

			p, err := c.app.ParticipationKeeper.Params.Get(ctx)
			require.NoError(t, err)
			require.NoError(t, p.Validate())
			require.Equal(t, uint64(100), p.EpochLengthBlocks)
			require.Equal(t, "0.000000000000000000", p.EpDecay.String())
			require.Equal(t, "0.650000000000000000", p.WarpFall.String())
			require.Equal(t, "0.100000000000000000", p.WarpRise.String())
			require.Equal(t, "80.000000000000000000", p.WarpInitial.String())
			require.Equal(t, "65.000000000000000000", p.WarpThreshold.String())
			require.Equal(t, "0.500000000000000000", p.OutageUptimeFloor.String())
			require.Equal(t, "0.333333333333333333", p.OutageShareThreshold.String())
			require.Equal(t, "3.000000000000000000", p.BlockQualityMinExpected.String())
		})
	}
}

// withPSv2 is p with the PS v2 fields of from.
func withPSv2(p, from participationtypes.Params) participationtypes.Params {
	p.OutageUptimeFloor = from.OutageUptimeFloor
	p.OutageShareThreshold = from.OutageShareThreshold
	p.BlockQualityMinExpected = from.BlockQualityMinExpected
	return p
}

// A seed that cannot run is logged and dropped; the params are still written
// and the upgrade goes on. Params that do not validate stop it.
func TestUpgradeV0120PS_SeedFailureIsNotFatalButBadParamsAre(t *testing.T) {
	c := newTestChain(t)
	c.openProposalWithVotes(c.vals[0])
	preS11Participation(t, c)

	var logs strings.Builder
	ctx := c.ctx().WithLogger(log.NewLogger(&logs, log.ColorOption(false)))
	gk := c.app.GovKeeper
	c.app.GovKeeper = nil
	err := upgradeV0120PS(ctx, c.app)
	c.app.GovKeeper = gk
	require.NoError(t, err)
	require.Contains(t, logs.String(), "governance record not seeded")
	require.Contains(t, logs.String(), "open_proposals=0")
	p, err := c.app.ParticipationKeeper.Params.Get(ctx)
	require.NoError(t, err)
	require.NoError(t, p.Validate())
	ids, votes := govRecord(t, c, ctx)
	require.Empty(t, ids)
	require.Empty(t, votes)

	p.EpDecay = math.LegacyOneDec()
	require.NoError(t, c.app.ParticipationKeeper.Params.Set(ctx, p))
	require.ErrorContains(t, upgradeV0120PS(ctx, c.app), "ep_decay")
}

// The governance signal through the real x/gov: validators A and B vote on a
// proposal, C does not; the voting period ends and x/gov tallies the proposal
// and deletes its votes before the epoch closes, and the record made at vote
// time still scores the epoch. The next epoch overlaps no proposal: no input,
// and the record is empty again.
func TestPSv2GovernanceOnTheRealApp(t *testing.T) {
	c := newTestChain(t, withFastRounds(), withDoubleSignReady())
	id := c.openProposalWithVotes(c.vals[0], c.vals[1]) // blocks 2 and 3
	c.nextBlock(tallyStep)                              // block 4: the voting period ends
	ctx := c.ctx()
	prop, err := c.app.GovKeeper.Proposals.Get(ctx, id)
	require.NoError(t, err)
	require.NotEqual(t, govv1.StatusVotingPeriod, prop.Status, "tallied")
	n := 0
	require.NoError(t, c.app.GovKeeper.Votes.Walk(ctx, collections.NewPrefixedPairRange[uint64, sdk.AccAddress](id),
		func(collections.Pair[uint64, sdk.AccAddress], govv1.Vote) (bool, error) {
			n++
			return false, nil
		}))
	require.Zero(t, n, "x/gov deletes the votes at tally")

	c.nextBlock(time.Second) // block 5 closes epoch 1
	ctx = c.ctx()
	pk := c.app.ParticipationKeeper
	for i, want := range []struct {
		voted  uint64
		signal string
		ps     string
	}{
		{1, "100.000000000000000000", "100.000000000000000000"},
		{1, "100.000000000000000000", "100.000000000000000000"},
		{0, "0.000000000000000000", "76.923076923076923077"},
	} {
		s, found, err := pk.GetSnapshot(ctx, 1, c.vals[i].val)
		require.NoError(t, err)
		require.True(t, found)
		require.Equal(t, uint64(1), s.GovProposals, "validator %d", i)
		require.Equal(t, want.voted, s.GovProposalsVoted, "validator %d", i)
		require.NotNil(t, s.GovernanceSignal)
		require.Equal(t, want.signal, s.GovernanceSignal.String(), "validator %d", i)
		require.Nil(t, s.BlockQualitySignal, "4 commits over 3 validators is below the turns floor")
		require.Equal(t, want.ps, s.Ps.String(), "validator %d", i)
		require.False(t, s.Outage)
		require.False(t, s.TelemetryMissing)
	}
	msg, broken := pk.PSv2Invariant(ctx, 1)
	require.False(t, broken, msg)

	for c.height < 10 {
		c.nextBlock(time.Second)
	}
	ctx = c.ctx()
	s, found, err := pk.GetSnapshot(ctx, 2, c.vals[0].val)
	require.NoError(t, err)
	require.True(t, found)
	require.Zero(t, s.GovProposals)
	require.Nil(t, s.GovernanceSignal)
	ids, votes := govRecord(t, c, ctx)
	require.Empty(t, ids)
	require.Empty(t, votes)
}

// The hooks are wired through depinject: the deposit that opens a proposal adds
// it to the epoch's governance record even when no operator votes on it, and a
// vote by an account that is no validator's operator is not recorded.
func TestPSv2GovHooksAreWiredOnTheRealApp(t *testing.T) {
	c := newTestChain(t)
	id := c.openProposalWithVotes(c.delegators[1])
	ids, votes := govRecord(t, c, c.ctx())
	require.Equal(t, []uint64{id}, ids, "AfterProposalDeposit records the proposal")
	require.Empty(t, votes, "a delegator's vote is not an operator's")
}

// An expedited proposal that fails its expedited tally becomes a regular one
// and stays in its voting period; x/gov deleted every vote at that tally.
// Validator A's recorded vote no longer counts at the closes of epochs 1 and
// 2, and the record is dropped; A votes again in epoch 3, which counts.
func TestPSv2GovernanceDropsTheVoteAnExpeditedTallyDeletes(t *testing.T) {
	c := newTestChain(t, withFastRounds(), withDoubleSignReady(), func(cdc codec.Codec, gen map[string]json.RawMessage) {
		var g govv1.GenesisState
		cdc.MustUnmarshalJSON(gen[govtypes.ModuleName], &g)
		vp, ep := 100*time.Second, 5*time.Second
		g.Params.VotingPeriod, g.Params.ExpeditedVotingPeriod = &vp, &ep
		gen[govtypes.ModuleName] = cdc.MustMarshalJSON(&g)
	})
	gk, pk := c.app.GovKeeper, c.app.ParticipationKeeper
	gp, err := gk.Params.Get(c.ctx())
	require.NoError(t, err)
	id, err := gk.ProposalID.Peek(c.ctx())
	require.NoError(t, err)
	pp, err := pk.Params.Get(c.ctx())
	require.NoError(t, err)
	msg := &participationtypes.MsgUpdateParams{Authority: c.govAddr().String(), Params: pp}
	submit, err := govv1.NewMsgSubmitProposal([]sdk.Msg{msg}, gp.ExpeditedMinDeposit, c.delegators[0].addr.String(),
		"", "S11 expedited", "S11 expedited", true)
	require.NoError(t, err)
	c.deliverOK(c.delegators[0], submit)
	vote := func() {
		res := c.nextBlock(time.Millisecond, c.signedTx(c.vals[0], govv1.NewMsgVote(c.vals[0].addr, id, govv1.OptionYes, "")))
		require.Equal(t, uint32(0), res.TxResults[0].Code, res.TxResults[0].Log)
	}
	vote()
	recorded := func() bool {
		has, err := pk.GovVotes.Has(c.ctx(), collections.Join(id, c.vals[0].val.Bytes()))
		require.NoError(t, err)
		return has
	}
	require.True(t, recorded())

	// One validator of three: the expedited tally fails inside epoch 1.
	c.nextBlock(*gp.ExpeditedVotingPeriod + time.Second)
	require.Less(t, c.height, int64(5), "the tally falls inside epoch 1")
	prop, err := gk.Proposals.Get(c.ctx(), id)
	require.NoError(t, err)
	require.Equal(t, govv1.StatusVotingPeriod, prop.Status, "still in its voting period")
	require.False(t, prop.Expedited, "converted to a regular proposal")
	has, err := gk.Votes.Has(c.ctx(), collections.Join(id, c.vals[0].addr))
	require.NoError(t, err)
	require.False(t, has, "x/gov holds no vote of A after the expedited tally")

	for c.height < 10 {
		c.nextBlock(time.Millisecond)
	}
	require.False(t, recorded(), "the close drops a vote x/gov no longer holds")
	vote() // block 11, epoch 3
	for c.height < 15 {
		c.nextBlock(time.Millisecond)
	}
	ctx := c.ctx()
	prop, err = gk.Proposals.Get(ctx, id)
	require.NoError(t, err)
	require.Equal(t, govv1.StatusVotingPeriod, prop.Status)
	for e, want := range map[uint64]uint64{1: 0, 2: 0, 3: 1} {
		s, found, err := pk.GetSnapshot(ctx, e, c.vals[0].val)
		require.NoError(t, err)
		require.True(t, found)
		require.Equal(t, uint64(1), s.GovProposals, "epoch %d", e)
		require.Equal(t, want, s.GovProposalsVoted, "epoch %d", e)
		msg, broken := pk.PSv2Invariant(ctx, e)
		require.False(t, broken, msg)
	}
	require.True(t, recorded(), "a vote cast again stands")
}
