package app

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"math/rand"
	"strings"
	"testing"
	"time"

	"cosmossdk.io/log"
	"cosmossdk.io/math"
	abci "github.com/cometbft/cometbft/abci/types"
	cmtproto "github.com/cometbft/cometbft/proto/tendermint/types"
	dbm "github.com/cosmos/cosmos-db"
	"github.com/cosmos/cosmos-sdk/baseapp"
	"github.com/cosmos/cosmos-sdk/client/flags"
	"github.com/cosmos/cosmos-sdk/codec"
	codectypes "github.com/cosmos/cosmos-sdk/codec/types"
	"github.com/cosmos/cosmos-sdk/crypto/keys/ed25519"
	"github.com/cosmos/cosmos-sdk/crypto/keys/secp256k1"
	cryptotypes "github.com/cosmos/cosmos-sdk/crypto/types"
	simtestutil "github.com/cosmos/cosmos-sdk/testutil/sims"
	sdk "github.com/cosmos/cosmos-sdk/types"
	authtypes "github.com/cosmos/cosmos-sdk/x/auth/types"
	banktypes "github.com/cosmos/cosmos-sdk/x/bank/types"
	govtypes "github.com/cosmos/cosmos-sdk/x/gov/types"
	govv1 "github.com/cosmos/cosmos-sdk/x/gov/types/v1"
	stakingtypes "github.com/cosmos/cosmos-sdk/x/staking/types"
	"github.com/stretchr/testify/require"

	"github.com/saicon-network/saicon/chain/crypto/vrf"
	entitytypes "github.com/saicon-network/saicon/chain/x/entityregistry/types"
	participationtypes "github.com/saicon-network/saicon/chain/x/participation/types"
	randomnessmoduletypes "github.com/saicon-network/saicon/chain/x/randomness/types"
	stakeenginetypes "github.com/saicon-network/saicon/chain/x/stakeengine/types"
	vrtypes "github.com/saicon-network/saicon/chain/x/validatorregistry/types"
)

// The in-process harness of the S7 tests: the REAL app (every module, the real
// ante handler, the real message router), built from a hand-assembled genesis.
//
// Genesis: x/staking is written directly rather than through
// simtestutil.GenesisStateWithValSet, which gives every validator one fixed
// 1,000,000-unit stake delegated by genAccs[0] and an operator address derived
// from the consensus key — no operator we hold a spending key for and no
// self-delegation of a chosen size. Here three validators have secp256k1
// operators we hold the keys of, each self-delegating 300,000 SCN.

const scn int64 = 100_000_000 // nscn per SCN

func scnInt(n int64) math.Int { return math.NewInt(n * scn) }

func scnCoin(n int64) sdk.Coin { return sdk.NewCoin(stakeenginetypes.BondDenom, scnInt(n)) }

const (
	testChainID      = "saicon-test"
	lockupSeconds    = 60 * 24 * 3600
	validatorSelfSCN = 300_000
	delegatorSCN     = 1_000_000
	testCapFloorSCN  = 400_000
)

var genesisTime = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

// acct is a deterministic account: the key is derived from its name.
type acct struct {
	priv cryptotypes.PrivKey
	addr sdk.AccAddress
	val  sdk.ValAddress
}

func newAcct(name string) acct {
	priv := secp256k1.GenPrivKeyFromSecret([]byte("s7-test/" + name))
	addr := sdk.AccAddress(priv.PubKey().Address())
	return acct{priv: priv, addr: addr, val: sdk.ValAddress(addr)}
}

func newConsKey(name string) cryptotypes.PrivKey {
	return ed25519.GenPrivKeyFromSecret([]byte("s7-test/cons" + name))
}

// harnessVrfKey is the deterministic VRF key of genesis validator i (A, B, C):
// its seed is SHA-256 of "s8-vrf/validator" followed by the validator's letter.
// The harness binds the public key to the validator from genesis; a test signs
// a submission with the private half. It is a package-level function because a
// genesis mutate cannot set struct fields on the chain it is building.
func harnessVrfKey(i int) vrf.PrivateKey {
	seed := sha256.Sum256([]byte("s8-vrf/validator" + string(rune('A'+i))))
	k, err := vrf.NewKeyFromSeed(seed[:])
	if err != nil {
		panic(err)
	}
	return k
}

// testChain is one fresh chain: three genesis validators (A, B, C), a fourth
// operator (D) who has funds but no validator yet, five delegators, and the
// gov module account is funded by fundGov.
type testChain struct {
	t   *testing.T
	app *App

	vals       [3]acct
	fourth     acct
	delegators [5]acct

	consKeys [3]cryptotypes.PrivKey

	height int64
	time   time.Time

	// vote, when set, says how a validator appears in the commit the next
	// block carries; nil signs for every validator lastCommit includes.
	vote func(sdk.ConsAddress) voteShape

	// comet replays every block's validator updates into CometBFT's own
	// validator sets (cometset_test.go), and the commit each block carries is
	// built from them: the set CometBFT held at the previous height, which is
	// the set x/selection's mirror described when it was returned.
	comet *cometSet
}

// voteShape is a validator's place in a block's commit.
type voteShape int

const (
	voteSigned voteShape = iota // in the commit, signed
	voteAbsent                  // in the commit, absent
	voteOut                     // not in the commit at all (missing telemetry)
)

// shapeVotes sets how the genesis validators (0 = A, 1 = B, 2 = C) appear in
// the commits from the next block on; a validator not listed signs. No
// argument goes back to everyone signing. It shapes what x/participation
// observes (PS v2 tests) and is applied to the commit the replay builds;
// unlike cometSet.setOffline it is not checked against CometBFT's two-thirds
// rule.
func (c *testChain) shapeVotes(shapes map[int]voteShape) {
	if len(shapes) == 0 {
		c.vote = nil
		return
	}
	byAddr := map[string]voteShape{}
	for i, sh := range shapes {
		byAddr[sdk.ConsAddress(c.consKeys[i].PubKey().Address()).String()] = sh
	}
	c.vote = func(a sdk.ConsAddress) voteShape { return byAddr[a.String()] }
}

func (c *testChain) govAddr() sdk.AccAddress { return authtypes.NewModuleAddress(govtypes.ModuleName) }

// newTestChain builds the app, runs InitChain, finalizes and commits block 1.
func newTestChain(t *testing.T, mutate ...func(cdc codec.Codec, gen map[string]json.RawMessage)) *testChain {
	t.Helper()
	c := newTestChainAtGenesis(t, mutate...)
	c.nextBlock(time.Second)
	return c
}

// newTestChainAtGenesis builds the app and runs InitChain, and stops there: no
// block is finalized, so state written by InitGenesis (and by the hooks it fires)
// can be read as InitChain left it, through c.app.GetContextForFinalizeBlock.
func newTestChainAtGenesis(t *testing.T, mutate ...func(cdc codec.Codec, gen map[string]json.RawMessage)) *testChain {
	t.Helper()
	c := &testChain{t: t, fourth: newAcct("fourth")}
	for i := range c.vals {
		c.vals[i] = newAcct("validator" + string(rune('A'+i)))
		c.consKeys[i] = ed25519.GenPrivKeyFromSecret([]byte("s7-test/cons" + string(rune('A'+i))))
	}
	for i := range c.delegators {
		c.delegators[i] = newAcct("delegator" + string(rune('0'+i)))
	}

	app := New(log.NewNopLogger(), dbm.NewMemDB(), nil, true, simtestutil.AppOptionsMap{flags.FlagHome: t.TempDir()}, baseapp.SetChainID(testChainID))
	c.app = app
	cdc := app.AppCodec()
	gen := app.DefaultGenesis()

	// accounts and balances
	var accounts []authtypes.GenesisAccount
	var balances []banktypes.Balance
	var number uint64
	add := func(a sdk.AccAddress, n int64) {
		accounts = append(accounts, authtypes.NewBaseAccount(a, nil, number, 0))
		number++
		balances = append(balances, banktypes.Balance{Address: a.String(), Coins: sdk.NewCoins(scnCoin(n))})
	}
	for _, v := range c.vals {
		add(v.addr, 100_000)
	}
	add(c.fourth.addr, 20_000)
	for _, d := range c.delegators {
		add(d.addr, delegatorSCN)
	}
	balances = append(balances,
		banktypes.Balance{
			Address: authtypes.NewModuleAddress(stakingtypes.BondedPoolName).String(),
			Coins:   sdk.NewCoins(scnCoin(3 * validatorSelfSCN)),
		},
	)
	supply := sdk.NewCoins()
	for _, b := range balances {
		supply = supply.Add(b.Coins...)
	}
	var authGen authtypes.GenesisState
	cdc.MustUnmarshalJSON(gen[authtypes.ModuleName], &authGen)
	packed, err := authtypes.PackAccounts(accounts)
	require.NoError(t, err)
	authGen.Accounts = packed
	gen[authtypes.ModuleName] = cdc.MustMarshalJSON(&authGen)

	var bankGen banktypes.GenesisState
	cdc.MustUnmarshalJSON(gen[banktypes.ModuleName], &bankGen)
	bankGen.Balances = balances
	bankGen.Supply = supply
	gen[banktypes.ModuleName] = cdc.MustMarshalJSON(&bankGen)

	// staking: three bonded validators, each self-delegated 300,000 SCN
	var stGen stakingtypes.GenesisState
	cdc.MustUnmarshalJSON(gen[stakingtypes.ModuleName], &stGen)
	for i, v := range c.vals {
		pkAny, err := codectypes.NewAnyWithValue(c.consKeys[i].PubKey())
		require.NoError(t, err)
		stGen.Validators = append(stGen.Validators, stakingtypes.Validator{
			OperatorAddress:   v.val.String(),
			ConsensusPubkey:   pkAny,
			Status:            stakingtypes.Bonded,
			Tokens:            scnInt(validatorSelfSCN),
			DelegatorShares:   math.LegacyNewDecFromInt(scnInt(validatorSelfSCN)),
			UnbondingTime:     time.Unix(0, 0).UTC(),
			Commission:        stakingtypes.NewCommission(math.LegacyZeroDec(), testMaxCommission(), testMaxChangeCommission()),
			MinSelfDelegation: math.OneInt(),
		})
		stGen.Delegations = append(stGen.Delegations, stakingtypes.NewDelegation(
			v.addr.String(), v.val.String(), math.LegacyNewDecFromInt(scnInt(validatorSelfSCN))))
	}
	gen[stakingtypes.ModuleName] = cdc.MustMarshalJSON(&stGen)

	// the registry: ACTIVE, locked for 60 days from genesis
	var vrGen vrtypes.GenesisState
	cdc.MustUnmarshalJSON(gen[vrtypes.ModuleName], &vrGen)
	for _, v := range c.vals {
		vrGen.Validators = append(vrGen.Validators, vrtypes.ValidatorMetadata{
			ValidatorAddress:      v.val.String(),
			Status:                vrtypes.Status_STATUS_ACTIVE,
			BondingStart:          genesisTime,
			LockupDurationSeconds: lockupSeconds,
			ComplianceFlag:        true,
		})
	}
	gen[vrtypes.ModuleName] = cdc.MustMarshalJSON(&vrGen)

	// the entity registry: one attested entity per genesis validator, so the
	// activation gate (ADR-0014 D1) knows each of them. The attestor field is the
	// gov module account; the params list no attestors (withAttestor adds one).
	var erGen entitytypes.GenesisState
	cdc.MustUnmarshalJSON(gen[entitytypes.ModuleName], &erGen)
	for i, v := range c.vals {
		name := string(rune('A' + i))
		id := "entity-" + strings.ToLower(name)
		pub := hex.EncodeToString(harnessVrfKey(i).PublicKey())
		erGen.Entities = append(erGen.Entities, entitytypes.Entity{
			Id:              id,
			DisplayName:     "Validator " + name,
			AttestationHash: strings.Repeat("0a", 32),
			Attestor:        c.govAddr().String(),
			Status:          entitytypes.EntityStatus_ENTITY_STATUS_ATTESTED,
			AttestedHeight:  1,
		})
		erGen.Members = append(erGen.Members, entitytypes.Member{
			Validator:      v.val.String(),
			EntityId:       id,
			AttestedHeight: 1,
			// A key bound at genesis (height 0), before any round's cutoff.
			VrfPublicKey: pub,
		})
		erGen.VrfKeyOwners = append(erGen.VrfKeyOwners, entitytypes.VrfKeyOwner{
			VrfPublicKey: pub,
			Validator:    v.val.String(),
		})
	}
	gen[entitytypes.ModuleName] = cdc.MustMarshalJSON(&erGen)

	// participation: a snapshot of the latest closed epoch (0) with score 1
	var pGen participationtypes.GenesisState
	cdc.MustUnmarshalJSON(gen[participationtypes.ModuleName], &pGen)
	for _, v := range c.vals {
		pGen.Scores = append(pGen.Scores, participationtypes.ParticipationScoreSnapshot{
			ValidatorAddress: v.val.String(),
			EpochId:          0,
			UptimeFraction:   math.LegacyOneDec(),
			ComputedScore:    math.LegacyOneDec(),
			ComputedAt:       genesisTime,
		})
		pGen.EmpiricalPoints = append(pGen.EmpiricalPoints, participationtypes.EmpiricalPointsState{
			ValidatorAddress: v.val.String(),
			AccumulatedEp:    math.OneInt(),
		})
	}
	gen[participationtypes.ModuleName] = cdc.MustMarshalJSON(&pGen)

	// the stake engine: a 400,000 SCN validator cap floor
	var seGen stakeenginetypes.GenesisState
	cdc.MustUnmarshalJSON(gen[stakeenginetypes.ModuleName], &seGen)
	seGen.Params.ValidatorCapFloor = scnInt(testCapFloorSCN)
	seGen.Params.EntityCapFloor = scnInt(testCapFloorSCN) // Validate: the entity floor is at least the validator floor
	gen[stakeenginetypes.ModuleName] = cdc.MustMarshalJSON(&seGen)

	// gov: a voting period of a few seconds
	var govGen govv1.GenesisState
	cdc.MustUnmarshalJSON(gen[govtypes.ModuleName], &govGen)
	vp := 10 * time.Second
	govGen.Params.VotingPeriod = &vp
	gen[govtypes.ModuleName] = cdc.MustMarshalJSON(&govGen)

	for _, m := range mutate {
		m(cdc, gen)
	}

	state, err := json.Marshal(gen)
	require.NoError(t, err)
	initRes, err := app.InitChain(&abci.RequestInitChain{
		ChainId:         testChainID,
		Time:            genesisTime,
		InitialHeight:   testInitialHeight,
		ConsensusParams: simtestutil.DefaultConsensusParams,
		AppStateBytes:   state,
	})
	require.NoError(t, err)
	c.comet = newCometSet(t, initRes.Validators)

	c.height, c.time = 0, genesisTime
	return c
}

// withAttestor adds a funded attestor account to genesis and lists it in the
// entity registry's params. Use it as a newTestChain mutate; it changes the
// supply, so only tests that need an attestor use it.
func withAttestor(a acct) func(cdc codec.Codec, gen map[string]json.RawMessage) {
	return func(cdc codec.Codec, gen map[string]json.RawMessage) {
		var authGen authtypes.GenesisState
		cdc.MustUnmarshalJSON(gen[authtypes.ModuleName], &authGen)
		accounts, err := authtypes.UnpackAccounts(authGen.Accounts)
		if err != nil {
			panic(err)
		}
		var next uint64
		for _, acc := range accounts {
			next = max(next, acc.GetAccountNumber()+1)
		}
		accounts = append(accounts, authtypes.NewBaseAccount(a.addr, nil, next, 0))
		packed, err := authtypes.PackAccounts(accounts)
		if err != nil {
			panic(err)
		}
		authGen.Accounts = packed
		gen[authtypes.ModuleName] = cdc.MustMarshalJSON(&authGen)

		coins := sdk.NewCoins(scnCoin(1_000))
		var bankGen banktypes.GenesisState
		cdc.MustUnmarshalJSON(gen[banktypes.ModuleName], &bankGen)
		bankGen.Balances = append(bankGen.Balances, banktypes.Balance{Address: a.addr.String(), Coins: coins})
		bankGen.Supply = bankGen.Supply.Add(coins...)
		gen[banktypes.ModuleName] = cdc.MustMarshalJSON(&bankGen)

		var erGen entitytypes.GenesisState
		cdc.MustUnmarshalJSON(gen[entitytypes.ModuleName], &erGen)
		erGen.Params.Attestors = append(erGen.Params.Attestors, a.addr.String())
		gen[entitytypes.ModuleName] = cdc.MustMarshalJSON(&erGen)
	}
}

// withFastRounds shortens the randomness cadence so a test reaches a round in a
// few blocks: x/participation's epoch is 5 blocks and a round rotates every 2
// epochs (on multiples of 10) with a 10-block window.
func withFastRounds() func(cdc codec.Codec, gen map[string]json.RawMessage) {
	return func(cdc codec.Codec, gen map[string]json.RawMessage) {
		var pGen participationtypes.GenesisState
		cdc.MustUnmarshalJSON(gen[participationtypes.ModuleName], &pGen)
		pGen.Params.EpochLengthBlocks = 5
		gen[participationtypes.ModuleName] = cdc.MustMarshalJSON(&pGen)

		var rGen randomnessmoduletypes.GenesisState
		cdc.MustUnmarshalJSON(gen[randomnessmoduletypes.ModuleName], &rGen)
		rGen.Params = randomnessmoduletypes.Params{RotationEpochs: 2, WindowBlocks: 10}
		gen[randomnessmoduletypes.ModuleName] = cdc.MustMarshalJSON(&rGen)
	}
}

// nextBlock finalizes and commits one empty block, one step after the last.
func (c *testChain) nextBlock(step time.Duration, txs ...[]byte) *abci.ResponseFinalizeBlock {
	c.t.Helper()
	return c.finalizeBlock(step, nil, txs...)
}

// finalizeBlock is nextBlock with the block's misbehaviour list: CometBFT hands
// it to the app as Misbehavior, and x/evidence reads it in BeginBlock.
//
// The block carries a commit as CometBFT's does (lastCommit), so x/participation
// observes uptime rather than missing telemetry (PS v2 grace scores a second
// epoch without telemetry 0), and the proposer rotates over the signers, which
// for equal powers is CometBFT's own round-robin. Without signers (the bare
// harness, below) the proposer is validator A, as it always was.
func (c *testChain) finalizeBlock(step time.Duration, misbehavior []abci.Misbehavior, txs ...[]byte) *abci.ResponseFinalizeBlock {
	c.t.Helper()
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
	if c.comet != nil {
		c.comet.endBlock(c, commit, res)
	}
	return res
}

// lastCommit is the commit the next block carries, and that block's proposer:
// the signer whose turn it is in a rotation by height. Before the first block
// is committed there is no committed set: no commit, no proposer.
//
// On a chain newTestChain built, the replay (c.comet) gives the validators:
// the set CometBFT held at the last committed height, which x/selection's
// mirror described when its updates were returned, so the commit follows the
// selection layer's seats and powers, not x/staking's bonded set
// (cometSet.lastCommit). A chain a test builds by hand around another app (an
// import) has no replay; its commit lists x/staking's bonded validators, whose
// set x/selection's stock mode hands CometBFT after an import.
//
// Either way a validator is in the commit only if x/slashing has a signing
// info for it, all signing unless shapeVotes (or the replay's setOffline) says
// otherwise. The signing-info condition is the harness's, not the chain's: a
// real chain creates the signing info when a validator bonds, but the harness
// writes x/staking directly, so its genesis validators have none unless
// withDoubleSignReady writes them, and x/slashing's BeginBlock refuses a vote
// from a validator it has no signing info for. The bare harness therefore
// carries an empty commit, and its validators have missing telemetry; a test
// that needs observed uptime takes withDoubleSignReady.
func (c *testChain) lastCommit() (abci.CommitInfo, []byte) {
	c.t.Helper()
	if c.height == 0 {
		return abci.CommitInfo{}, nil
	}
	if c.comet != nil {
		return c.comet.lastCommit(c, c.height+1)
	}
	ctx := c.ctx()
	pr := c.app.StakingKeeper.PowerReduction(ctx)
	var b commitBuilder
	require.NoError(c.t, c.app.StakingKeeper.IterateBondedValidatorsByPower(ctx, func(_ int64, v stakingtypes.ValidatorI) bool {
		addr, err := v.GetConsAddr()
		require.NoError(c.t, err)
		if c.app.SlashingKeeper.HasValidatorSigningInfo(ctx, addr) {
			b.add(addr, v.GetConsensusPower(pr), c.shapeOf(addr))
		}
		return false
	}))
	return b.result(c.height)
}

// shapeOf is how shapeVotes places a validator in the next commit.
func (c *testChain) shapeOf(addr sdk.ConsAddress) voteShape {
	if c.vote == nil {
		return voteSigned
	}
	return c.vote(addr)
}

// commitBuilder collects a commit's votes and its signers.
type commitBuilder struct {
	votes   []abci.VoteInfo
	signers [][]byte
}

// add places one validator in the commit as its shape says.
func (b *commitBuilder) add(addr []byte, power int64, shape voteShape) {
	flag := cmtproto.BlockIDFlagCommit
	switch shape {
	case voteOut:
		return
	case voteAbsent:
		flag = cmtproto.BlockIDFlagAbsent
	default:
		b.signers = append(b.signers, addr)
	}
	b.votes = append(b.votes, abci.VoteInfo{
		Validator:   abci.Validator{Address: addr, Power: power},
		BlockIdFlag: flag,
	})
}

// result is the commit, and the proposer of the block after last: the signer
// whose turn it is by height (nil without signers).
func (b *commitBuilder) result(last int64) (abci.CommitInfo, []byte) {
	if len(b.votes) == 0 {
		return abci.CommitInfo{Round: 0}, nil
	}
	if len(b.signers) == 0 {
		return abci.CommitInfo{Round: 0, Votes: b.votes}, nil
	}
	return abci.CommitInfo{Round: 0, Votes: b.votes}, b.signers[int(last)%len(b.signers)]
}

// ctx is a context over the committed state, one block ahead, for the tests
// that call the message router directly. Writes go straight to the store; the
// tests that need isolation use the cache context deliverViaRouter makes.
func (c *testChain) ctx() sdk.Context {
	return c.app.NewUncachedContext(false, cmtproto.Header{
		ChainID: testChainID,
		Height:  c.height + 1,
		Time:    c.time.Add(time.Second),
	})
}

// deliverViaRouter executes msg exactly as x/gov, x/group and an ICA host do:
// the handler the message router holds for it, no ante handler. The state is
// written only if the handler succeeds.
func (c *testChain) deliverViaRouter(ctx sdk.Context, msg sdk.Msg) error {
	c.t.Helper()
	handler := c.app.MsgServiceRouter().Handler(msg)
	require.NotNil(c.t, handler, "no handler for %T", msg)
	cache, write := ctx.CacheContext()
	res, err := handler(cache, msg)
	if err != nil {
		return err
	}
	write()
	ctx.EventManager().EmitEvents(res.GetEvents())
	return nil
}

// deliverTx puts a signed transaction through FinalizeBlock, so the ante handler
// runs, and commits the block. It returns the transaction's result.
func (c *testChain) deliverTx(signer acct, msgs ...sdk.Msg) *abci.ExecTxResult {
	c.t.Helper()
	res := c.nextBlock(time.Second, c.signedTx(signer, msgs...))
	require.Len(c.t, res.TxResults, 1)
	return res.TxResults[0]
}

func (c *testChain) signedTx(signer acct, msgs ...sdk.Msg) []byte {
	c.t.Helper()
	acc := c.app.AuthKeeper.GetAccount(c.ctx(), signer.addr)
	require.NotNil(c.t, acc, "no account %s", signer.addr)
	tx, err := simtestutil.GenSignedMockTx(rand.New(rand.NewSource(1)), c.app.TxConfig(), msgs,
		sdk.NewCoins(), 3_000_000, testChainID,
		[]uint64{acc.GetAccountNumber()}, []uint64{acc.GetSequence()}, signer.priv)
	require.NoError(c.t, err)
	bz, err := c.app.TxConfig().TxEncoder()(tx)
	require.NoError(c.t, err)
	return bz
}

// fundGov sends the gov module account 500,000 SCN from delegator 4 in a real
// block. Not in genesis: x/gov's InitGenesis panics unless the module account
// holds exactly the deposits it was given.
func (c *testChain) fundGov() {
	c.t.Helper()
	res := c.deliverTx(c.delegators[4], banktypes.NewMsgSend(c.delegators[4].addr, c.govAddr(), sdk.NewCoins(scnCoin(500_000))))
	require.Equal(c.t, uint32(0), res.Code, res.Log)
}

func (c *testChain) balance(a sdk.AccAddress) math.Int {
	return c.app.BankKeeper.GetBalance(c.ctx(), a, stakeenginetypes.BondDenom).Amount
}

func (c *testChain) delegate(ctx sdk.Context, from acct, to sdk.ValAddress, amount math.Int) error {
	return c.deliverViaRouter(ctx, stakingtypes.NewMsgDelegate(from.addr.String(), to.String(),
		sdk.NewCoin(stakeenginetypes.BondDenom, amount)))
}

// createFourthValidator creates validator D with the given self-bond, through
// the message router.
func (c *testChain) createFourthValidator(ctx sdk.Context, selfBondSCN int64) error {
	msg, err := stakingtypes.NewMsgCreateValidator(
		c.fourth.val.String(),
		newConsKey("fourth").PubKey(),
		scnCoin(selfBondSCN),
		stakingtypes.Description{Moniker: "D"},
		stakingtypes.NewCommissionRates(math.LegacyZeroDec(), testMaxCommission(), testMaxChangeCommission()),
		math.OneInt(),
	)
	require.NoError(c.t, err)
	return c.deliverViaRouter(ctx, msg)
}

// testMaxCommission is the harness validators' max rate: the default commission
// ceiling (S11), the highest a validator may declare. Their rate is 0, which the
// harness's floor (x/staking's default, 0) allows, so rewards split as before.
// A test that runs the v0.12.0 upgrade handler moves them to the 5% floor, and
// from then on 5% of each reward is commission
// (TestUpgradeV0120OnAV0111OneValidatorChain).
func testMaxCommission() math.LegacyDec { return stakeenginetypes.DefaultMaxCommissionRate() }

func testMaxChangeCommission() math.LegacyDec { return math.LegacyNewDecWithPrec(1, 2) }

func (c *testChain) tokens(ctx sdk.Context, v sdk.ValAddress) math.Int {
	val, err := c.app.StakingKeeper.GetValidator(ctx, v)
	require.NoError(c.t, err)
	return val.Tokens
}

func (c *testChain) hasDelegation(ctx sdk.Context, d sdk.AccAddress, v sdk.ValAddress) bool {
	_, err := c.app.StakingKeeper.GetDelegation(ctx, d, v)
	return err == nil
}

// A chain that boots is the first thing worth knowing.
func TestHarnessBootsTheRealApp(t *testing.T) {
	c := newTestChain(t)
	ctx := c.ctx()
	require.Equal(t, int64(2), c.height+1)
	require.Equal(t, scnInt(validatorSelfSCN), c.tokens(ctx, c.vals[0].val))
	vc, err := c.app.StakeengineKeeper.ValidatorCap(ctx)
	require.NoError(t, err)
	require.Equal(t, scnInt(testCapFloorSCN), vc)
	h, err := c.app.StakeengineKeeper.Headroom(ctx)
	require.NoError(t, err)
	require.True(t, h.IsPositive(), "headroom %s", h)
}

// What x/participation sees depends on the harness's commits. The bare
// harness carries an empty commit: every validator has missing telemetry, so
// epoch 1 is a grace and every later one scores PS 0, with EP held at
// genesis's 1. withDoubleSignReady gives real commits: PS 100 every epoch, and
// EP earned once per closed epoch. A test whose assertion depends on PS, WARP
// or EP accrual takes the second.
func TestHarnessCommitsDecideWhatParticipationSees(t *testing.T) {
	for _, ready := range []bool{false, true} {
		opts := []func(codec.Codec, map[string]json.RawMessage){withFastRounds()}
		if ready {
			opts = append(opts, withDoubleSignReady())
		}
		c := newTestChain(t, opts...)
		for c.height < 20 {
			c.nextBlock(time.Second)
		}
		ctx := c.ctx()
		pk := c.app.ParticipationKeeper
		for i, v := range c.vals {
			for e := uint64(1); e <= 4; e++ {
				s, found, err := pk.GetSnapshot(ctx, e, v.val)
				require.NoError(t, err)
				require.True(t, found, "ready %t validator %d epoch %d", ready, i, e)
				switch {
				case ready:
					signed := uint64(5)
					if e == 1 {
						signed = 4 // block 1 carries no commit
					}
					require.Equal(t, signed, s.BlocksSigned, "validator %d epoch %d", i, e)
					require.Zero(t, s.BlocksMissed)
					require.Equal(t, "100.000000000000000000", s.Ps.String(), "validator %d epoch %d", i, e)
				case e == 1:
					require.True(t, s.TelemetryGrace, "validator %d", i)
					require.Nil(t, s.Ps)
				default:
					require.True(t, s.TelemetryMissing)
					require.False(t, s.TelemetryGrace)
					require.Equal(t, "0.000000000000000000", s.Ps.String(), "validator %d epoch %d", i, e)
				}
			}
			ep, found, err := pk.GetEP(ctx, v.val)
			require.NoError(t, err)
			require.True(t, found)
			want := int64(1)
			if ready {
				want = 5
			}
			require.Equal(t, want, ep.AccumulatedEp.Int64(), "ready %t validator %d EP", ready, i)
		}
	}
}
