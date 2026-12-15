package app

import (
	"encoding/json"
	"fmt"
	"math/rand"
	"testing"

	"cosmossdk.io/math"
	cmtproto "github.com/cometbft/cometbft/proto/tendermint/types"
	"github.com/cosmos/cosmos-sdk/codec"
	simtestutil "github.com/cosmos/cosmos-sdk/testutil/sims"
	sdk "github.com/cosmos/cosmos-sdk/types"
	authtypes "github.com/cosmos/cosmos-sdk/x/auth/types"
	banktypes "github.com/cosmos/cosmos-sdk/x/bank/types"
	genutiltypes "github.com/cosmos/cosmos-sdk/x/genutil/types"
	stakingtypes "github.com/cosmos/cosmos-sdk/x/staking/types"
	"github.com/stretchr/testify/require"
	protov2 "google.golang.org/protobuf/proto"

	entitytypes "github.com/saicon-network/saicon/chain/x/entityregistry/types"
	participationtypes "github.com/saicon-network/saicon/chain/x/participation/types"
	seante "github.com/saicon-network/saicon/chain/x/stakeengine/ante"
	vrtypes "github.com/saicon-network/saicon/chain/x/validatorregistry/types"
)

// testInitialHeight is the initial_height newTestChainAtGenesis boots with;
// bootWithGentx sets it for one boot and restores it.
var testInitialHeight int64 = 1

func gentxMutator(t *testing.T, txCfgOf func() *App, initialHeight int64, rate, maxRate, maxChange math.LegacyDec) func(cdc codec.Codec, gen map[string]json.RawMessage) {
	return func(cdc codec.Codec, gen map[string]json.RawMessage) {
		app := txCfgOf()
		fourth := newAcct("fourth")
		msg, err := stakingtypes.NewMsgCreateValidator(
			fourth.val.String(), newConsKey("fourth").PubKey(), scnCoin(10_000),
			stakingtypes.Description{Moniker: "D"},
			stakingtypes.NewCommissionRates(rate, maxRate, maxChange), math.OneInt())
		require.NoError(t, err)
		// The SDK's sig verification uses account number 0 only at height 0.
		accNum := uint64(0)
		if initialHeight > 1 {
			accNum = 3 // the harness numbers accounts in order: 3 validators, then "fourth"
		}
		tx, err := simtestutil.GenSignedMockTx(rand.New(rand.NewSource(1)), app.TxConfig(), []sdk.Msg{msg},
			sdk.NewCoins(), 3_000_000, testChainID, []uint64{accNum}, []uint64{0}, fourth.priv)
		require.NoError(t, err)
		bz, err := app.TxConfig().TxJSONEncoder()(tx)
		require.NoError(t, err)
		// Only gentx validators: drop the harness's three staking-genesis
		// validators and everything that names them (x/staking and x/genutil may
		// not both return validator updates).
		var st stakingtypes.GenesisState
		cdc.MustUnmarshalJSON(gen[stakingtypes.ModuleName], &st)
		st.Validators, st.Delegations = nil, nil
		gen[stakingtypes.ModuleName] = cdc.MustMarshalJSON(&st)
		var bank banktypes.GenesisState
		cdc.MustUnmarshalJSON(gen[banktypes.ModuleName], &bank)
		pool := authtypes.NewModuleAddress(stakingtypes.BondedPoolName).String()
		var kept []banktypes.Balance
		for _, b := range bank.Balances {
			if b.Address == pool {
				bank.Supply = bank.Supply.Sub(b.Coins...)
				continue
			}
			kept = append(kept, b)
		}
		bank.Balances = kept
		gen[banktypes.ModuleName] = cdc.MustMarshalJSON(&bank)
		var vr vrtypes.GenesisState
		cdc.MustUnmarshalJSON(gen[vrtypes.ModuleName], &vr)
		vr.Validators = nil
		gen[vrtypes.ModuleName] = cdc.MustMarshalJSON(&vr)
		var er entitytypes.GenesisState
		cdc.MustUnmarshalJSON(gen[entitytypes.ModuleName], &er)
		er.Entities, er.Members, er.VrfKeyOwners = er.Entities[:1], er.Members[:1], er.VrfKeyOwners[:1]
		er.Members[0].Validator = fourth.val.String()
		er.VrfKeyOwners[0].Validator = fourth.val.String()
		gen[entitytypes.ModuleName] = cdc.MustMarshalJSON(&er)
		var pg participationtypes.GenesisState
		cdc.MustUnmarshalJSON(gen[participationtypes.ModuleName], &pg)
		pg.Scores, pg.EmpiricalPoints = nil, nil
		gen[participationtypes.ModuleName] = cdc.MustMarshalJSON(&pg)

		var gu genutiltypes.GenesisState
		cdc.MustUnmarshalJSON(gen[genutiltypes.ModuleName], &gu)
		gu.GenTxs = append(gu.GenTxs, bz)
		gen[genutiltypes.ModuleName] = cdc.MustMarshalJSON(&gu)
	}
}

// bootWithGentx boots a chain whose only validator comes from a gentx with the
// given commission, at the given initial_height. A boot that panics (InitChain
// refusing the gentx) is returned as failure.
func bootWithGentx(t *testing.T, initialHeight int64, rate, maxRate, maxChange math.LegacyDec) (c *testChain, failure string) {
	defer func() { testInitialHeight = 1 }()
	defer func() {
		if r := recover(); r != nil {
			failure = fmt.Sprint(r)
		}
	}()
	// newTestChainAtGenesis builds the app before it calls the mutators; reach
	// the tx config through a throwaway chain (same codec).
	helper := newTestChainAtGenesis(t)
	testInitialHeight = initialHeight
	c = newTestChainAtGenesis(t, gentxMutator(t, func() *App { return helper.app }, initialHeight, rate, maxRate, maxChange))
	return c, ""
}

// A gentx inside the bounds boots at initial_height 1. At initial_height 5 the
// existing stake-caps decorator refuses it (its own params are not stored yet);
// the commission decorator is not the refuser.
func TestCommissionGentxAtInitialHeight(t *testing.T) {
	c, failure := bootWithGentx(t, 1, pct(10), pct(20), pct(1))
	require.Empty(t, failure)
	ctx := c.app.GetContextForFinalizeBlock(nil)
	v, err := c.app.StakingKeeper.GetValidator(ctx, c.fourth.val)
	require.NoError(t, err)
	requireCommission(t, v.Commission, pct(10), pct(20), pct(1))

	_, failure = bootWithGentx(t, 5, pct(10), pct(20), pct(1))
	require.Contains(t, failure, "stake caps have not been computed")
	require.NotContains(t, failure, "not found")
	require.NotContains(t, failure, "commission ceiling")
}

// A gentx outside the bounds (the testnet command's 100/100/100) is clamped into
// them at genesis, not refused.
func TestCommissionGentxOutsideBoundsIsClamped(t *testing.T) {
	c, failure := bootWithGentx(t, 1, pct(100), pct(100), pct(100))
	require.Empty(t, failure)
	ctx := c.app.GetContextForFinalizeBlock(nil)
	v, err := c.app.StakingKeeper.GetValidator(ctx, c.fourth.val)
	require.NoError(t, err)
	requireCommission(t, v.Commission, pct(20), pct(20), pct(20))
}

// The commission decorator and the validator-created hook at a non-zero height
// before x/stakeengine's params exist (a gentx in a genesis with initial_height
// > 1): both pass, since InitGenesis clamps those validators instead. With the
// params stored the same decorator refuses the same message.
func TestCommissionAnteBeforeParamsExist(t *testing.T) {
	c := commissionChain(t)
	ctx := c.app.NewUncachedContext(false, cmtproto.Header{Height: 5})
	e := c.delegators[1]
	bad := createValidatorMsg(t, e, "E", pct(10), pct(50), pct(1)) // max rate above the 20% ceiling
	dec := seante.NewCommissionDecorator(c.app.StakeengineKeeper)
	run := func() error {
		_, err := dec.AnteHandle(ctx, ante5Tx{msgs: []sdk.Msg{bad}}, false,
			func(ctx sdk.Context, _ sdk.Tx, _ bool) (sdk.Context, error) { return ctx, nil })
		return err
	}
	require.Error(t, run())

	require.NoError(t, c.app.StakeengineKeeper.Params.Remove(ctx))
	require.NoError(t, run())
	require.NoError(t, c.app.StakeengineKeeper.CheckCommissionMsg(ctx, bad))
	require.NoError(t, c.app.StakeengineKeeper.Hooks().AfterValidatorCreated(ctx, sdk.ValAddress(c.vals[0].val)))
}

type ante5Tx struct{ msgs []sdk.Msg }

func (t ante5Tx) GetMsgs() []sdk.Msg                    { return t.msgs }
func (t ante5Tx) GetMsgsV2() ([]protov2.Message, error) { return nil, nil }
