package keeper_test

import (
	"testing"

	"cosmossdk.io/x/tx/signing/aminojson"
	"github.com/cosmos/cosmos-sdk/codec"
	codectypes "github.com/cosmos/cosmos-sdk/codec/types"
	gogoproto "github.com/cosmos/gogoproto/proto"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/dynamicpb"

	"github.com/saicon-network/saicon/chain/x/participation/keeper"
	"github.com/saicon-network/saicon/chain/x/participation/types"
)

// cliJSON renders a query response the way the CLI does: autocli decodes the
// response into a dynamic message from the merged file registry and prints it
// with the amino JSON encoder (cosmossdk.io/client/v2 autocli/query.go).
func cliJSON(t *testing.T, resp gogoproto.Message, name protoreflect.FullName) string {
	t.Helper()
	raw, err := gogoproto.Marshal(resp)
	require.NoError(t, err)
	files, err := gogoproto.MergedRegistry()
	require.NoError(t, err)
	desc, err := files.FindDescriptorByName(name)
	require.NoError(t, err)
	msg := dynamicpb.NewMessage(desc.(protoreflect.MessageDescriptor))
	require.NoError(t, proto.Unmarshal(raw, msg))
	enc := aminojson.NewEncoder(aminojson.EncoderOptions{
		EnumAsString: true, DoNotSortFields: true, AminoNameAsTypeURL: true, MarshalMappings: true,
	})
	out, err := enc.Marshal(msg)
	require.NoError(t, err)
	return string(out)
}

// The breakdown reaches readers through the existing Snapshot query. In the
// REST/gRPC-gateway JSON a signal with no input is null and a signal of 0 is
// "0.000000000000000000"; in the CLI's amino JSON the first is absent and the
// second printed, while the flags and counts are always printed.
func TestPSv2_SnapshotBreakdownThroughQueryAndCLI(t *testing.T) {
	gov := newFakeGov()
	f, vals := newPSFixture(t, 1, gov)
	gov.activate(t, f, 1) // a proposal nobody votes on: governance 0
	seedCounters(t, f, vals[0].val, 90, 10)
	require.NoError(t, f.keeper.ComputeEpoch(f.ctx, 1))

	resp, err := keeper.NewQueryServerImpl(f.keeper).Snapshot(f.ctx, &types.QuerySnapshotRequest{
		ValidatorAddress: vals[0].val.String(), EpochId: 1,
	})
	require.NoError(t, err)
	s := resp.Snapshot
	requireDec(t, "90", s.UptimeSignal, "uptime")
	require.Nil(t, s.BlockQualitySignal)
	requireDec(t, "0", s.GovernanceSignal, "governance")
	requireDec(t, "69.230769230769230769", s.Ps, "ps") // 0.50·90 / 0.65

	rest, err := codec.ProtoMarshalJSON(resp, codectypes.NewInterfaceRegistry())
	require.NoError(t, err)
	for _, want := range []string{
		`"ps_version":2`,
		`"uptime_signal":"90.000000000000000000"`,
		`"block_quality_signal":null`,
		`"governance_signal":"0.000000000000000000"`,
		`"weight_uptime":"0.769230769230769231"`,
		`"weight_block_quality":"0.000000000000000000"`,
		`"weight_governance":"0.230769230769230769"`,
		`"ps":"69.230769230769230769"`,
		`"outage":false`,
		`"telemetry_missing":false`,
		`"telemetry_grace":false`,
		`"blocks_proposed":"0"`,
		`"proposer_turns_expected":"0.000000000000000000"`,
		`"gov_proposals":"1"`,
		`"gov_proposals_voted":"0"`,
	} {
		require.Contains(t, string(rest), want)
	}

	cli := cliJSON(t, resp, "chain.participation.v1.QuerySnapshotResponse")
	for _, want := range []string{
		`"ps_version":2`,
		`"uptime_signal":"90.000000000000000000"`,
		`"governance_signal":"0.000000000000000000"`,
		`"ps":"69.230769230769230769"`,
		`"outage":false`,
		`"telemetry_grace":false`,
		`"blocks_proposed":"0"`,
		`"gov_proposals":"1"`,
		`"gov_proposals_voted":"0"`,
	} {
		require.Contains(t, cli, want)
	}
	require.NotContains(t, cli, "block_quality_signal", "no input is absent in the CLI")

	// A grace snapshot: no PS anywhere.
	require.NoError(t, f.keeper.ComputeEpoch(f.ctx, 2))
	resp, err = keeper.NewQueryServerImpl(f.keeper).Snapshot(f.ctx, &types.QuerySnapshotRequest{
		ValidatorAddress: vals[0].val.String(), EpochId: 2,
	})
	require.NoError(t, err)
	rest, err = codec.ProtoMarshalJSON(resp, codectypes.NewInterfaceRegistry())
	require.NoError(t, err)
	require.Contains(t, string(rest), `"ps":null`)
	require.Contains(t, string(rest), `"telemetry_grace":true`)
	cli = cliJSON(t, resp, "chain.participation.v1.QuerySnapshotResponse")
	require.Contains(t, cli, `"telemetry_grace":true`)
	require.NotContains(t, cli, `"ps":`)
}
