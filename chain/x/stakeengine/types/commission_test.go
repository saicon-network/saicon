package types_test

import (
	"testing"
	"time"

	"cosmossdk.io/math"
	stakingtypes "github.com/cosmos/cosmos-sdk/x/staking/types"
	"github.com/stretchr/testify/require"

	"github.com/saicon-network/saicon/chain/x/stakeengine/types"
)

func dec(s string) math.LegacyDec { return math.LegacyMustNewDecFromStr(s) }

// The numbers are published (DEVELOPMENT.md §2.8, ADR-0013, the join guide);
// every other test compares against the functions and would stay green through
// a silent edit.
func TestCommissionBoundsAreTheS11Values(t *testing.T) {
	require.Equal(t, "0.200000000000000000", types.DefaultMaxCommissionRate().String())
	require.Equal(t, "0.050000000000000000", types.PolicyMinCommissionRate().String())
	require.Equal(t, "0.050000000000000000", types.CommissionCeilingMin().String())
	require.Equal(t, "0.250000000000000000", types.CommissionCeilingMax().String())
	require.Equal(t, "0.150000000000000000", types.CommissionFloorLimit().String())
	require.Equal(t, types.DefaultMaxCommissionRate(), types.DefaultParams().MaxCommissionRate)
}

// max_commission_rate is tier 2: [0.05, 0.25], inclusive, enforced in Validate.
func TestValidateBoundsTheCommissionCeiling(t *testing.T) {
	cases := []struct {
		ceiling string
		ok      bool
	}{
		{"0.049999999999999999", false},
		{"0.050000000000000000", true},
		{"0.200000000000000000", true},
		{"0.250000000000000000", true},
		{"0.250000000000000001", false},
		{"1.000000000000000000", false},
		{"0.000000000000000000", false},
	}
	for _, tc := range cases {
		p := types.DefaultParams()
		p.MaxCommissionRate = dec(tc.ceiling)
		err := p.Validate()
		if tc.ok {
			require.NoError(t, err, tc.ceiling)
		} else {
			require.ErrorContains(t, err, "max_commission_rate must be within [0.050000000000000000, 0.250000000000000000]", tc.ceiling)
		}
	}
	p := types.DefaultParams()
	p.MaxCommissionRate = math.LegacyDec{}
	require.ErrorContains(t, p.Validate(), "max_commission_rate is not set")
}

// The floor is x/staking's parameter; its bounds are [0, 0.15] and never above
// the ceiling in force.
func TestCheckCommissionFloor(t *testing.T) {
	ceiling := dec("0.20")
	require.NoError(t, types.CheckCommissionFloor(math.LegacyZeroDec(), ceiling))
	require.NoError(t, types.CheckCommissionFloor(dec("0.05"), ceiling))
	require.NoError(t, types.CheckCommissionFloor(dec("0.15"), ceiling), "the limit itself")
	require.ErrorIs(t, types.CheckCommissionFloor(dec("0.150000000000000001"), ceiling), types.ErrCommissionFloorOutOfBounds)
	require.ErrorIs(t, types.CheckCommissionFloor(dec("-0.01"), ceiling), types.ErrCommissionFloorOutOfBounds)
	require.ErrorIs(t, types.CheckCommissionFloor(math.LegacyDec{}, ceiling), types.ErrCommissionFloorOutOfBounds)

	// Under a 10% ceiling, a floor of 12% is inside its own limit and still refused.
	low := dec("0.10")
	require.NoError(t, types.CheckCommissionFloor(dec("0.10"), low), "a floor equal to the ceiling is allowed")
	err := types.CheckCommissionFloor(dec("0.12"), low)
	require.ErrorIs(t, err, types.ErrCommissionFloorAboveCeiling)
	require.ErrorContains(t, err, "min_commission_rate 0.120000000000000000 is above the commission ceiling 0.100000000000000000")
}

func TestCheckCommissionRateAndMaxRate(t *testing.T) {
	ceiling := dec("0.20")
	require.NoError(t, types.CheckCommissionRate(dec("0.20"), ceiling), "at the ceiling")
	require.NoError(t, types.CheckCommissionRate(dec("0.05"), ceiling))
	err := types.CheckCommissionRate(dec("0.200000000000000001"), ceiling)
	require.ErrorIs(t, err, types.ErrCommissionAboveCeiling)
	require.ErrorContains(t, err, "commission rate 0.200000000000000001 is above the commission ceiling 0.200000000000000000")
	require.NoError(t, types.CheckCommissionRate(math.LegacyDec{}, ceiling), "a nil rate is x/staking's to refuse")

	require.NoError(t, types.CheckCommissionMaxRate(dec("0.20"), ceiling))
	err = types.CheckCommissionMaxRate(dec("1.00"), ceiling)
	require.ErrorIs(t, err, types.ErrMaxCommissionAboveCeiling)
	require.ErrorContains(t, err, "commission max rate 1.000000000000000000 is above the commission ceiling 0.200000000000000000")
	require.NoError(t, types.CheckCommissionMaxRate(math.LegacyDec{}, ceiling))
}

// The codes are part of the module's published error range.
func TestCommissionErrorCodes(t *testing.T) {
	require.Equal(t, uint32(1116), types.ErrCommissionAboveCeiling.ABCICode())
	require.Equal(t, uint32(1117), types.ErrMaxCommissionAboveCeiling.ABCICode())
	require.Equal(t, uint32(1118), types.ErrCommissionFloorOutOfBounds.ABCICode())
	require.Equal(t, uint32(1119), types.ErrCommissionFloorAboveCeiling.ABCICode())
	for _, e := range []interface{ Codespace() string }{
		types.ErrCommissionAboveCeiling, types.ErrMaxCommissionAboveCeiling,
		types.ErrCommissionFloorOutOfBounds, types.ErrCommissionFloorAboveCeiling,
	} {
		require.Equal(t, types.ModuleName, e.Codespace())
	}
}

func commission(rate, maxRate, maxChange string) stakingtypes.Commission {
	return stakingtypes.NewCommissionWithTime(dec(rate), dec(maxRate), dec(maxChange), time.Unix(1_700_000_000, 0).UTC())
}

// The clamp rules: the rate into [floor, ceiling]; the max rate down to the
// ceiling, or up to the rate; the max change rate down to the max rate; the
// update time kept; the result always valid for x/staking.
func TestClampCommission(t *testing.T) {
	floor, ceiling := dec("0.05"), dec("0.20")
	cases := []struct {
		name    string
		in      stakingtypes.Commission
		want    stakingtypes.Commission
		changed bool
	}{
		{"inside: untouched", commission("0.10", "0.20", "0.01"), commission("0.10", "0.20", "0.01"), false},
		{"at both edges: untouched", commission("0.05", "0.05", "0.05"), commission("0.05", "0.05", "0.05"), false},
		{"below the floor: rate raised", commission("0", "0.20", "0.01"), commission("0.05", "0.20", "0.01"), true},
		{"above the ceiling: all three down", commission("0.30", "1", "1"), commission("0.20", "0.20", "0.20"), true},
		{"max rate above the ceiling only", commission("0.10", "0.50", "0.01"), commission("0.10", "0.20", "0.01"), true},
		{"max rate below the floor: raised to it", commission("0.03", "0.04", "0.04"), commission("0.05", "0.05", "0.04"), true},
		{"zero everything", commission("0", "0", "0"), commission("0.05", "0.05", "0"), true},
	}
	for _, tc := range cases {
		got, changed := types.ClampCommission(tc.in, floor, ceiling)
		require.Equal(t, tc.changed, changed, tc.name)
		require.True(t, got.Rate.Equal(tc.want.Rate), "%s: rate %s, want %s", tc.name, got.Rate, tc.want.Rate)
		require.True(t, got.MaxRate.Equal(tc.want.MaxRate), "%s: max rate %s, want %s", tc.name, got.MaxRate, tc.want.MaxRate)
		require.True(t, got.MaxChangeRate.Equal(tc.want.MaxChangeRate), "%s: max change %s, want %s", tc.name, got.MaxChangeRate, tc.want.MaxChangeRate)
		require.Equal(t, tc.in.UpdateTime, got.UpdateTime, "%s: the update time is kept", tc.name)
		require.NoError(t, got.Validate(), "%s: the result is a valid commission", tc.name)
		require.False(t, got.Rate.LT(floor) || got.Rate.GT(ceiling) || got.MaxRate.GT(ceiling), tc.name)
	}
}
