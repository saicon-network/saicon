package types

import (
	"math/rand"
	"testing"
	"time"

	"cosmossdk.io/math"
	stakingtypes "github.com/cosmos/cosmos-sdk/x/staking/types"
	"github.com/stretchr/testify/require"
)

// For any stored commission (valid or not) and any bounds
// governance may set, the clamp yields a commission x/staking accepts, inside the
// bounds, with the update time kept, and is idempotent.
func TestClampCommissionPropertyYieldsAValidCommission(t *testing.T) {
	r := rand.New(rand.NewSource(20261203))
	dec := func(maxBP int64) math.LegacyDec { return math.LegacyNewDecWithPrec(r.Int63n(maxBP+1), 4) }
	ts := time.Unix(1_700_000_000, 0).UTC()
	for i := 0; i < 200_000; i++ {
		ceiling := math.LegacyNewDecWithPrec(500+r.Int63n(2001), 4) // [0.05, 0.25]
		floorMax := int64(1500)
		if c := ceiling.MulInt64(10000).TruncateInt64(); c < floorMax {
			floorMax = c
		}
		floor := dec(floorMax)
		c := stakingtypes.Commission{CommissionRates: stakingtypes.NewCommissionRates(dec(10000), dec(10000), dec(10000)), UpdateTime: ts}
		if i%2 == 0 { // a valid stored commission
			if c.Rate.GT(c.MaxRate) {
				c.Rate, c.MaxRate = c.MaxRate, c.Rate
			}
			if c.MaxChangeRate.GT(c.MaxRate) {
				c.MaxChangeRate = c.MaxRate
			}
		}
		out, changed := ClampCommission(c, floor, ceiling)
		require.NoError(t, out.Validate(), "in %v floor %s ceiling %s out %v", c, floor, ceiling, out)
		require.False(t, out.Rate.LT(floor) || out.Rate.GT(ceiling) || out.MaxRate.GT(ceiling), "outside: %v [%s,%s]", out, floor, ceiling)
		require.True(t, out.UpdateTime.Equal(ts))
		again, changed2 := ClampCommission(out, floor, ceiling)
		require.False(t, changed2)
		require.Equal(t, out, again)
		if !changed {
			require.Equal(t, c, out)
		}
	}
}
