package pools

import (
	"sync"
	"testing"

	"github.com/osmosis-labs/osmosis/osmomath"
	"github.com/stretchr/testify/require"
)

func TestTickPriceCacheConcurrentCollisions(t *testing.T) {
	cache := tickPriceCache{compute: func(tick int64) (osmomath.BigDec, error) { return osmomath.NewBigDec(tick), nil }}
	const first int64 = -1
	second := int64(0)
	for second < 1<<20 && cache.slot(first) != cache.slot(second) {
		second++
	}
	require.Same(t, cache.slot(first), cache.slot(second))
	var wg sync.WaitGroup
	for i := range 10 {
		tick := first
		if i%2 == 0 {
			tick = second
		}
		wg.Go(func() {
			want := osmomath.NewBigDec(tick)
			for range 1000 {
				got, err := cache.get(tick)
				if err != nil || !got.Equal(want) {
					t.Errorf("tick %d returned %v, %v", tick, got, err)
					return
				}
			}
		})
	}
	wg.Wait()
}
