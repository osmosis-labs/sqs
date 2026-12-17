package pools

import (
	"sync/atomic"

	"github.com/osmosis-labs/osmosis/osmomath"
	clmath "github.com/osmosis-labs/osmosis/v32/x/concentrated-liquidity/math"
)

// A slot holds one immutable tick and price. A collision replaces the entry,
// so even a stream of distinct ticks cannot grow either cache. Concurrent
// misses may compute the same value, but a hit needs only one atomic load.
type tickPriceEntry struct {
	tick  int64
	price osmomath.BigDec
}

const tickCacheBits = 16

type tickPriceCache struct {
	slots   [1 << tickCacheBits]atomic.Pointer[tickPriceEntry]
	compute func(int64) (osmomath.BigDec, error)
}

var (
	tickToSqrtPriceCache = tickPriceCache{compute: clmath.TickToSqrtPrice}
	tickToPriceCache     = tickPriceCache{compute: clmath.TickToPrice}
)

func (c *tickPriceCache) slot(tick int64) *atomic.Pointer[tickPriceEntry] {
	// Use the high bits of the product since ticks often have a common spacing.
	return &c.slots[(uint64(tick)*0x9e3779b97f4a7c15)>>(64-tickCacheBits)]
}

// The returned BigDec is shared. Swap strategies may return the target as
// the next price, but neither they nor orderbook arithmetic mutate it.
func (c *tickPriceCache) get(tick int64) (osmomath.BigDec, error) {
	slot := c.slot(tick)
	if entry := slot.Load(); entry != nil && entry.tick == tick {
		return entry.price, nil
	}
	price, err := c.compute(tick)
	if err != nil {
		return osmomath.BigDec{}, err
	}
	slot.Store(&tickPriceEntry{tick: tick, price: price})
	return price, nil
}
