package keeper_test

import (
	"testing"

	"cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/encoding/protowire"

	"github.com/saicon-network/saicon/chain/x/participation/keeper"
	"github.com/saicon-network/saicon/chain/x/participation/types"
)

// v1ParamsBytes encodes Params the way a ConsensusVersion 1 store holds them:
// fields 1 and 2 only, because the WARP fields did not exist.
func v1ParamsBytes(t *testing.T, epochLength uint64, epDecay math.LegacyDec) []byte {
	t.Helper()
	dec, err := epDecay.Marshal()
	require.NoError(t, err)
	var b []byte
	b = protowire.AppendTag(b, 1, protowire.VarintType)
	b = protowire.AppendVarint(b, epochLength)
	b = protowire.AppendTag(b, 2, protowire.BytesType)
	b = protowire.AppendBytes(b, dec)
	return b
}

// R9: the 1 -> 2 migration gives the WARP parameters their defaults and keeps
// the parameters already stored. It writes no WARP rows.
func TestMigrate1to2_DefaultsWarpAndKeepsTheRest(t *testing.T) {
	f := initFixture(t)
	epDecay := math.LegacyMustNewDecFromStr("0.01")
	kv := f.storeService.OpenKVStore(f.ctx)
	require.NoError(t, kv.Set(types.ParamsKey, v1ParamsBytes(t, 10, epDecay)))

	before, err := f.keeper.Params.Get(f.ctx)
	require.NoError(t, err)
	require.Equal(t, uint64(10), before.EpochLengthBlocks)
	require.True(t, before.WarpFall.IsNil(), "a version 1 store has no WARP parameters")
	require.True(t, before.WarpThreshold.IsNil())
	require.ErrorContains(t, before.Validate(), "warp_fall must not be nil")

	require.NoError(t, keeper.NewMigrator(f.keeper).Migrate1to2(sdk.UnwrapSDKContext(f.ctx)))

	after, err := f.keeper.Params.Get(f.ctx)
	require.NoError(t, err)
	// The PS v2 params are 2 -> 3's (S11); they are not set yet.
	require.NoError(t, after.ValidateWarp())
	require.Equal(t, uint64(10), after.EpochLengthBlocks, "epoch_length_blocks kept")
	require.True(t, epDecay.Equal(after.EpDecay), "ep_decay kept, got %s", after.EpDecay)
	require.Equal(t, types.DefaultWarpFall(), after.WarpFall)
	require.Equal(t, types.DefaultWarpRise(), after.WarpRise)
	require.Equal(t, types.DefaultWarpInitial(), after.WarpInitial)
	require.Equal(t, types.DefaultWarpThreshold(), after.WarpThreshold)

	n := 0
	require.NoError(t, f.keeper.Warp.Walk(f.ctx, nil, func([]byte, types.WarpState) (bool, error) {
		n++
		return false, nil
	}))
	require.Zero(t, n, "no WARP rows are seeded")
}

// S11: the 2 -> 3 migration gives the PS v2 parameters their defaults and keeps
// every parameter already stored. A version 2 store has no PS v2 fields, which
// read back as zero, outside their bounds.
func TestMigrate2to3_DefaultsPSv2AndKeepsTheRest(t *testing.T) {
	f := initFixture(t)
	v2 := types.Params{
		EpochLengthBlocks: 37,
		EpDecay:           math.LegacyMustNewDecFromStr("0.01"),
		WarpFall:          math.LegacyMustNewDecFromStr("0.6"),
		WarpRise:          types.DefaultWarpRise(),
		WarpInitial:       types.DefaultWarpInitial(),
		WarpThreshold:     types.DefaultWarpThreshold(),
	}
	require.NoError(t, f.keeper.Params.Set(f.ctx, v2))
	before, err := f.keeper.Params.Get(f.ctx)
	require.NoError(t, err)
	require.NoError(t, before.ValidateWarp())
	require.Error(t, before.ValidatePSv2(), "a version 2 store has no PS v2 parameters")

	require.NoError(t, keeper.NewMigrator(f.keeper).Migrate2to3(sdk.UnwrapSDKContext(f.ctx)))

	after, err := f.keeper.Params.Get(f.ctx)
	require.NoError(t, err)
	require.NoError(t, after.Validate())
	require.Equal(t, uint64(37), after.EpochLengthBlocks)
	require.True(t, v2.EpDecay.Equal(after.EpDecay))
	require.True(t, v2.WarpFall.Equal(after.WarpFall), "a governed WARP value is kept")
	require.Equal(t, "0.500000000000000000", after.OutageUptimeFloor.String())
	require.Equal(t, "0.333333333333333333", after.OutageShareThreshold.String())
	require.Equal(t, "3.000000000000000000", after.BlockQualityMinExpected.String())
}

// The 2 -> 3 migration refuses to write params that still do not validate.
func TestMigrate2to3_RefusesInvalidParams(t *testing.T) {
	f := initFixture(t)
	p := types.DefaultParams()
	p.EpDecay = math.LegacyOneDec() // outside [0, 1)
	require.NoError(t, f.keeper.Params.Set(f.ctx, p))
	require.ErrorContains(t, keeper.NewMigrator(f.keeper).Migrate2to3(sdk.UnwrapSDKContext(f.ctx)), "ep_decay")
}
