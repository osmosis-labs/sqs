package pools

import (
	"fmt"
	"slices"
	"sort"
	"sync/atomic"

	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/osmosis-labs/osmosis/osmomath"
	clmath "github.com/osmosis-labs/osmosis/v33/x/concentrated-liquidity/math"
	"github.com/osmosis-labs/sqs/domain"
	ingesttypes "github.com/osmosis-labs/sqs/ingest/types"
)

// In v31 both swap modes use the same full-step deltas and fee. They
// differ in which 36-place threshold they test and which 18-place sum
// they consume. All decimals in a published prefix are read-only.
type swapBucket struct {
	target, inBeforeFee, outBeforeTruncation osmomath.BigDec
	inTotal, out, cumIn, cumOut              osmomath.Dec
}

type concentratedSwapCache struct {
	poolID                              uint64
	ticks                               *ingesttypes.TickModel
	tick, index                         int64
	price                               osmomath.BigDec
	spread, oneMinusSpread, spreadRatio osmomath.Dec
	minGrossForTwoFeeUnits              osmomath.Dec
	lower, upper                        atomic.Pointer[[]swapBucket]
}

func (r *routableConcentratedPoolImpl) swapCache() *concentratedSwapCache {
	p, ticks := r.ChainPool, r.TickModel
	build := func() *concentratedSwapCache {
		spread := p.SpreadFactor.Clone()
		oneMinus := osmomath.OneDec().SubMut(spread)
		cache := &concentratedSwapCache{
			poolID: p.Id, ticks: ticks, tick: p.CurrentTick, index: ticks.CurrentTickIndex,
			price: p.CurrentSqrtPrice.Clone(), spread: spread, oneMinusSpread: oneMinus,
			spreadRatio: spread.QuoRoundUp(oneMinus),
		}
		if spread.IsPositive() {
			cache.minGrossForTwoFeeUnits = osmomath.NewDec(2).QuoRoundUp(spread)
		}
		return cache
	}
	if r.wrapper != nil {
		if c, ok := r.wrapper.GetOrBuildSwapCache(p, ticks, func() any { return build() }).(*concentratedSwapCache); ok &&
			c.tick == p.CurrentTick && c.index == ticks.CurrentTickIndex && c.price.Equal(p.CurrentSqrtPrice) && c.spread.Equal(p.SpreadFactor) {
			return c
		}
	}
	// Test doubles and callers changing a pool in place get a private cache.
	return build()
}

func (c *concentratedSwapCache) bucket(depth int, zeroForOne bool) (ingesttypes.LiquidityDepthsWithRange, bool) {
	i := c.index + int64(depth)
	if zeroForOne {
		i = c.index - int64(depth)
	}
	if i < 0 || i >= int64(len(c.ticks.Ticks)) {
		return ingesttypes.LiquidityDepthsWithRange{}, false
	}
	return c.ticks.Ticks[i], true
}

func swapDeltas(price, next osmomath.BigDec, liquidity osmomath.Dec, zeroForOne bool) (in, out osmomath.BigDec) {
	if zeroForOne {
		return clmath.CalcAmount0Delta(liquidity, next, price, true), clmath.CalcAmount1Delta(liquidity, next, price, false)
	}
	return clmath.CalcAmount1Delta(liquidity, next, price, true), clmath.CalcAmount0Delta(liquidity, next, price, false)
}

func (c *concentratedSwapCache) withSpread(in osmomath.Dec) osmomath.Dec {
	if c.spread.IsZero() {
		return in
	}
	return in.AddMut(in.MulRoundUp(c.spreadRatio))
}

func (c *concentratedSwapCache) fullStep(price osmomath.BigDec, b ingesttypes.LiquidityDepthsWithRange, zeroForOne bool) (swapBucket, error) {
	tick := b.UpperTick
	if zeroForOne {
		tick = b.LowerTick
	}
	target, err := tickToSqrtPriceCache.get(tick)
	if err != nil {
		return swapBucket{}, err
	}
	in, out := swapDeltas(price, target, b.LiquidityAmount, zeroForOne)
	return swapBucket{target: target, inBeforeFee: in, outBeforeTruncation: out, inTotal: c.withSpread(in.DecRoundUp()), out: out.Dec()}, nil
}

func (b *swapBucket) covers(amount osmomath.Dec, exactOut bool) bool {
	if exactOut {
		return b.cumOut.GTE(amount)
	}
	return b.cumIn.GTE(amount)
}

// Grow once per miss, through the first bucket covering this quote. Never
// append to published storage. Losing a CAS only discards redundant work.
func (c *concentratedSwapCache) prefix(amount osmomath.Dec, zeroForOne, exactOut bool) ([]swapBucket, error) {
	slot := &c.upper
	if zeroForOne {
		slot = &c.lower
	}
	old := slot.Load()
	var steps []swapBucket
	if old != nil {
		steps = *old
		if steps[len(steps)-1].covers(amount, exactOut) {
			return steps, nil
		}
	}
	start := len(steps)
	for {
		bucket, ok := c.bucket(len(steps), zeroForOne)
		if !ok {
			break
		}
		price := c.price
		if len(steps) > 0 {
			price = steps[len(steps)-1].target
		}
		step, err := c.fullStep(price, bucket, zeroForOne)
		if err != nil {
			return nil, err
		}
		step.cumIn, step.cumOut = step.inTotal, step.out
		if len(steps) > 0 {
			prev := &steps[len(steps)-1]
			step.cumIn = prev.cumIn.Add(step.inTotal)
			step.cumOut = prev.cumOut.Add(step.out)
		}
		if len(steps) == start {
			// Force append to allocate even if the previous writer left
			// spare capacity. Readers may still hold that backing array.
			steps = slices.Clip(steps)
		}
		steps = append(steps, step)
		if step.covers(amount, exactOut) {
			break
		}
	}
	if len(steps) > start {
		published := steps
		for !slot.CompareAndSwap(old, &published) {
			old = slot.Load()
			if len(*old) >= len(steps) {
				break
			}
		}
	}
	return steps, nil
}

func (c *concentratedSwapCache) insufficient(token sdk.Coin, exactOut bool) error {
	err := domain.ConcentratedNotEnoughLiquidityToCompleteSwapError{PoolId: c.poolID}
	if exactOut {
		err.AmountOut = sdk.NewCoins(token).String()
	} else {
		err.AmountIn = sdk.NewCoins(token).String()
	}
	return err
}

func (c *concentratedSwapCache) quote(token sdk.Coin, zeroForOne, exactOut bool) (osmomath.Dec, error) {
	if !exactOut && c.spread.IsNegative() {
		panic(fmt.Errorf("spread factor must be non-negative, was (%s), if figure is more than -1 this panic is known and not an issue", c.spread))
	}
	remaining := token.Amount.ToLegacyDec()
	steps, err := c.prefix(remaining, zeroForOne, exactOut)
	if err != nil {
		return osmomath.Dec{}, err
	}
	// Skip only strictly smaller sums. At equality an exact-out threshold
	// can exceed its truncated Dec. For exact-in the rounded-up charge can
	// exhaust the input even when it is greater than the remaining amount.
	i := sort.Search(len(steps), func(i int) bool { return steps[i].covers(remaining, exactOut) })
	if i == len(steps) {
		return osmomath.Dec{}, c.insufficient(token, exactOut)
	}
	price := c.price
	var total osmomath.Dec
	if i > 0 {
		prev := &steps[i-1]
		price = prev.target
		used, result := prev.cumIn, prev.cumOut
		if exactOut {
			used, result = result, used
		}
		remaining.SubMut(used)
		total = result
	}
	first := i
	step := steps[i]
	for {
		bucket, ok := c.bucket(i, zeroForOne)
		if !ok {
			return osmomath.Dec{}, c.insufficient(token, exactOut)
		}
		if i != first {
			step, err = c.fullStep(price, bucket, zeroForOne)
			if err != nil {
				return osmomath.Dec{}, err
			}
		}
		next, in, out := c.finish(price, bucket.LiquidityAmount, remaining, step, zeroForOne, exactOut)
		used, result := in, out
		if exactOut {
			used, result = result, used
		}
		if total.IsNil() {
			total = result
		} else {
			total = total.Add(result)
		}
		if used.GTE(remaining) {
			return total, nil
		}
		// v31 can leave a residue after a partial step (e.g. zero spread).
		// Its next step starts at the computed price, outside the prefix.
		remaining.SubMut(used)
		price = next
		i++
	}
}

// At this price floor the two intermediate 36-place round-ups in
// CalcAmount0Delta contribute at most 10^-36 * (10^12 + 10^24) units.
var minSqrtForPartialShortcut = osmomath.NewBigDecWithPrec(1, 12)

// finish mirrors v31's ComputeSwapWithinBucket methods, including the
// target equality check after next-price rounding and the exact-out cap.
func (c *concentratedSwapCache) finish(price osmomath.BigDec, liquidity, remaining osmomath.Dec, b swapBucket, zeroForOne, exactOut bool) (next osmomath.BigDec, in, out osmomath.Dec) {
	if exactOut {
		requested := osmomath.BigDecFromDec(remaining)
		if requested.GTE(b.outBeforeTruncation) {
			return b.target, b.inTotal, b.out
		}
		if zeroForOne {
			next = clmath.GetNextSqrtPriceFromAmount1OutRoundingDown(price, liquidity, requested)
		} else {
			next = clmath.GetNextSqrtPriceFromAmount0OutRoundingUp(price, osmomath.BigDecFromDec(liquidity), remaining)
		}
	} else {
		net := osmomath.NewBigDecFromDecMulDec(remaining, c.oneMinusSpread)
		if net.GTE(b.inBeforeFee) {
			return b.target, b.inTotal, b.out
		}
		if zeroForOne {
			next = clmath.GetNextSqrtPriceFromAmount0InRoundingUp(price, osmomath.BigDecFromDec(liquidity), net)
		} else {
			next = net.QuoTruncateDecMut(liquidity).AddMut(price)
		}
	}
	if next.Equal(b.target) {
		out = b.out
		if exactOut && out.GT(remaining) {
			out = remaining
		}
		return next, b.inTotal, out
	}
	// For positive spread, a partial exact-in step consumes all remaining
	// input. The next price rounds in the pool's favor, so the unrounded
	// input delta is at most net. Below the final integer ceil, amount1
	// rounds once at 36 places and amount0 has the bounded error above.
	// Two whole units of fee therefore guarantee a nonnegative charge.
	// Keep v31's full check for dust, extreme prices and zero spread.
	if !exactOut && !c.minGrossForTwoFeeUnits.IsNil() && remaining.GTE(c.minGrossForTwoFeeUnits) {
		if !zeroForOne {
			return next, remaining, clmath.CalcAmount0Delta(liquidity, next, price, false).Dec()
		}
		if next.LTE(price) && next.GTE(minSqrtForPartialShortcut) && price.GTE(minSqrtForPartialShortcut) {
			return next, remaining, clmath.CalcAmount1Delta(liquidity, next, price, false).Dec()
		}
	}
	deltaIn, deltaOut := swapDeltas(price, next, liquidity, zeroForOne)
	in, out = deltaIn.DecRoundUp(), deltaOut.Dec()
	if exactOut {
		if out.GT(remaining) {
			out = remaining
		}
		return next, c.withSpread(in), out
	}
	if !c.spread.IsZero() {
		// As in v33: when the rounded-up input exceeds a fractional remaining
		// amount, move the price only as far as the whole units of remaining
		// pay for. The leftover fraction is charged as spread reward.
		if in.GT(remaining) {
			net := osmomath.NewBigDecFromDecMulDec(remaining.TruncateDec(), c.oneMinusSpread)
			if zeroForOne {
				next = clmath.GetNextSqrtPriceFromAmount0InRoundingUp(price, osmomath.BigDecFromDec(liquidity), net)
			} else {
				next = clmath.GetNextSqrtPriceFromAmount1InRoundingDown(price, liquidity, net)
			}
			deltaIn, deltaOut = swapDeltas(price, next, liquidity, zeroForOne)
			in, out = deltaIn.DecRoundUp(), deltaOut.Dec()
		}
		// On a partial fill the fee is exactly remaining - in.
		if in.GT(remaining) {
			panic(fmt.Errorf("spread factor charge must be non-negative, was (%s), if figure is more than -1 this panic is known and not an issue", remaining.Sub(in)))
		}
		in = remaining
	}
	return next, in, out
}
