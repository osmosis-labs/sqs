package balancer

import (
	"fmt"
	"math"
	"testing"

	"github.com/osmosis-labs/osmosis/osmomath"
	"github.com/stretchr/testify/require"
)

func TestTruncateAmountOut(t *testing.T) {
	for _, amount := range []float64{0, 0.9999994, 0.9999996, 1.234, math.Nextafter(42, 0), 1 << 53, math.Nextafter(1<<63, 0), 1 << 63, 1 << 100, 1 << 255} {
		want, err := osmomath.NewDecFromStr(fmt.Sprintf("%f", amount))
		require.NoError(t, err)
		got, err := truncateAmountOut(amount)
		require.NoError(t, err)
		require.True(t, want.TruncateInt().Equal(got), "amount %g", amount)
	}
	for _, amount := range []float64{-1, math.Inf(-1), math.NaN(), math.Inf(1), 1 << 256, math.MaxFloat64} {
		_, err := truncateAmountOut(amount)
		require.Error(t, err)
	}
}
