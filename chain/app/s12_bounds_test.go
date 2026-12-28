package app

import (
	"fmt"
	"testing"
	"time"

	errorsmod "cosmossdk.io/errors"
	sdk "github.com/cosmos/cosmos-sdk/types"
	gov "github.com/cosmos/cosmos-sdk/x/gov/types/v1"
	"github.com/cosmos/cosmos-sdk/x/group"
	staking "github.com/cosmos/cosmos-sdk/x/staking/types"
	"github.com/cosmos/gogoproto/proto"
	ica "github.com/cosmos/ibc-go/v10/modules/apps/27-interchain-accounts/types"
	channel "github.com/cosmos/ibc-go/v10/modules/core/04-channel/types"
	pt "github.com/saicon-network/saicon/chain/x/participation/types"
	vr "github.com/saicon-network/saicon/chain/x/validatorregistry/types"
	"github.com/stretchr/testify/require"
)

const dayS12 = 24 * time.Hour

func TestNonDecreasingUnbonding(t *testing.T) {
	c := commissionChain(t)
	c.fundGov()
	for _, depth := range []int{0, 8} {
		m := c.stakingFloorMsg(pct(5))
		m.Params.UnbondingTime = 20 * dayS12
		var msg sdk.Msg = m
		if depth > 0 {
			msg = nestExec(c.govAddr(), m, depth)
		}
		status, reason, _ := c.runGovProposal(msg)
		require.Equal(t, gov.StatusFailed, status)
		require.Contains(t, reason, "unbonding_time")
		require.Contains(t, reason, "504h")
		require.Contains(t, reason, "480h")
	}
	for step, days := range []int{21, 22, 21} {
		m := c.stakingFloorMsg(pct(6))
		m.Params.UnbondingTime = time.Duration(days) * dayS12
		m.Params.MaxEntries++
		status, reason, _ := c.runGovProposal(m)
		if step == 2 {
			require.Equal(t, gov.StatusFailed, status)
			continue
		}
		require.Equal(t, gov.StatusPassed, status, reason)
		got, err := c.app.StakingKeeper.GetParams(c.ctx())
		require.NoError(t, err)
		require.Equal(t, m.Params, got)
	}
}

func TestUnbondingBeforeCommissionInit(t *testing.T) {
	c := commissionChain(t)
	m := c.stakingFloorMsg(pct(5))
	m.Params.UnbondingTime--
	ctx, _ := c.ctx().CacheContext()
	require.NoError(t, c.app.StakeengineKeeper.Params.Remove(ctx))
	err := c.app.StakeengineKeeper.CheckCommissionMsg(ctx, m)
	require.ErrorContains(t, err, "unbonding_time")
	space, code, _ := errorsmod.ABCIInfo(err, false)
	require.Equal(t, "stakeengine", space)
	require.Equal(t, uint32(1120), code)
}

func TestUnbondingGroup(t *testing.T) {
	c := commissionChain(t)
	ctx := c.ctx()
	a := c.delegators[0].addr.String()
	create, err := group.NewMsgCreateGroupWithPolicy(a, []group.MemberRequest{{Address: a, Weight: "1"}}, "", "", false, group.NewThresholdDecisionPolicy("1", time.Hour, 0))
	require.NoError(t, err)
	r, err := c.app.MsgServiceRouter().Handler(create)(ctx, create)
	require.NoError(t, err)
	var created group.MsgCreateGroupWithPolicyResponse
	require.NoError(t, created.Unmarshal(r.MsgResponses[0].Value))
	m := c.stakingFloorMsg(pct(5))
	m.Authority = created.GroupPolicyAddress
	m.Params.UnbondingTime--
	proposal, err := group.NewMsgSubmitProposal(m.Authority, []string{a}, []sdk.Msg{m}, "", group.Exec_EXEC_TRY, "term", "term")
	require.NoError(t, err)
	res, err := c.app.MsgServiceRouter().Handler(proposal)(ctx, proposal)
	require.NoError(t, err)
	require.Contains(t, fmt.Sprint(res.Events), "unbonding_time")
}

func TestUnbondingICA(t *testing.T) {
	c := commissionChain(t)
	ctx := c.ctx()
	const conn = "connection-0"
	const port = "icacontroller-test"
	const ch = "channel-0"
	m := c.stakingFloorMsg(pct(5))
	m.Authority = c.delegators[0].addr.String()
	m.Params.UnbondingTime--
	c.app.IBCKeeper.ChannelKeeper.SetChannel(ctx, ica.HostPortID, ch, channel.Channel{ConnectionHops: []string{conn}, Version: ica.NewDefaultMetadataString(conn, conn)})
	k := c.app.ICAHostKeeper
	k.SetInterchainAccountAddress(ctx, conn, port, m.Authority)
	params := k.GetParams(ctx)
	params.AllowMessages = []string{sdk.MsgTypeURL(m)}
	k.SetParams(ctx, params)
	data, err := ica.SerializeCosmosTx(c.app.AppCodec(), []proto.Message{m}, ica.EncodingProtobuf)
	require.NoError(t, err)
	packet := ica.InterchainAccountPacketData{Type: ica.EXECUTE_TX, Data: data}
	_, err = k.OnRecvPacket(ctx, channel.Packet{SourcePort: port, DestinationPort: ica.HostPortID, DestinationChannel: ch, Data: packet.GetBytes()})
	require.ErrorContains(t, err, "unbonding_time")
}

func TestEpochLengthAndRound(t *testing.T) {
	for _, fast := range []bool{true, false} {
		c := newTestChain(t)
		if fast {
			c = newTestChain(t, withFastRounds())
		}
		ctx := c.ctx()
		p, err := c.app.ParticipationKeeper.Params.Get(ctx)
		require.NoError(t, err)
		for _, l := range []uint64{0, 9, 10, 14, 15, 120960, 120961, p.EpochLengthBlocks} {
			m := &pt.MsgUpdateParams{Authority: c.govAddr().String(), Params: p}
			m.Params.EpochLengthBlocks = l
			m.Params.EpDecay = pct(1)
			cache, _ := ctx.CacheContext()
			err := c.deliverViaRouter(cache, m)
			if l == p.EpochLengthBlocks || (l >= 10 && l <= 120960 && (fast || l >= 15)) {
				require.NoError(t, err, "length %d", l)
				stored, err := c.app.ParticipationKeeper.Params.Get(cache)
				require.NoError(t, err)
				require.Equal(t, m.Params, stored)
			} else {
				require.ErrorContains(t, err, "epoch_length_blocks", "length %d", l)
			}
		}
	}
}

func TestEpochWindowMustOpenAfterRotation(t *testing.T) {
	c := newTestChain(t, withFastRounds())
	ctx := c.ctx()
	r, err := c.app.RandomnessKeeper.Params.Get(ctx)
	require.NoError(t, err)
	r.RotationEpochs = 1
	require.NoError(t, c.app.RandomnessKeeper.Params.Set(ctx, r))
	p, err := c.app.ParticipationKeeper.Params.Get(ctx)
	require.NoError(t, err)
	p.EpochLengthBlocks = 10
	require.ErrorContains(t, c.deliverViaRouter(ctx, &pt.MsgUpdateParams{Authority: c.govAddr().String(), Params: p}), "randomness window")
}

// The old path is replayed by writing the former governance value directly
// in the fixture. Production delivery must refuse that same proposal.
func TestRedelegationTerm(t *testing.T) {
	c := newTestChain(t, withFastRounds(), withDoubleSignReady())
	require.NoError(t, upgradeV0120Commission(c.ctx(), c.app))
	c.fundGov()
	c.nextBlock(61 * dayS12)
	d, a, b := c.delegators[0], c.vals[0], c.vals[2]
	c.deliverOK(d, msgDelegate(d.addr.String(), a.val.String(), scnInt(10000)))
	infraction := c.height
	c.deliverOK(d, staking.NewMsgBeginRedelegate(d.addr.String(), a.val.String(), b.val.String(), scnCoin(10000)))
	m := c.stakingFloorMsg(pct(5))
	m.Params.UnbondingTime = dayS12
	status, reason, _ := c.runGovProposal(m)
	sk := c.app.StakingKeeper
	require.NoError(t, sk.SetParams(c.ctx(), m.Params))
	c.deliverOK(d, staking.NewMsgUndelegate(d.addr.String(), b.val.String(), scnCoin(9000)))
	c.deliverOK(b, &vr.MsgRequestExit{Operator: b.addr.String()})
	c.runTo((c.height/fastEpoch+1)*fastEpoch + 4)
	c.nextBlock(2 * dayS12)
	ctx, _ := c.ctx().CacheContext()
	dst, err := sk.GetValidator(ctx, b.val)
	require.NoError(t, err)
	require.True(t, dst.IsUnbonded())
	src, err := sk.GetValidator(ctx, a.val)
	require.NoError(t, err)
	red, err := sk.GetRedelegation(ctx, d.addr, a.val, b.val)
	require.NoError(t, err)
	_, err = sk.SlashRedelegation(ctx, src, red, infraction, pct(10))
	require.ErrorIs(t, err, staking.ErrNoValidatorFound)
	require.Equal(t, gov.StatusFailed, status)
	require.Contains(t, reason, "unbonding_time")
}

func TestUnbondingTransaction(t *testing.T) {
	c := commissionChain(t)
	signer := c.delegators[0]
	for _, depth := range []int{0, 2} {
		m := c.stakingFloorMsg(pct(5))
		m.Authority = signer.addr.String()
		m.Params.UnbondingTime--
		var msg sdk.Msg = m
		if depth > 0 {
			msg = nestExec(signer.addr, m, depth)
		}
		r := c.deliverTx(signer, msg)
		require.Contains(t, r.Log, "unbonding_time")
		require.Equal(t, uint32(1120), r.Code)
	}
}
