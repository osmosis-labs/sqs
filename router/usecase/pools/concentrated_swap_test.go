package pools

import (
	"sync"
	"testing"

	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/osmosis-labs/osmosis/osmomath"
	clmath "github.com/osmosis-labs/osmosis/v32/x/concentrated-liquidity/math"
	concentratedmodel "github.com/osmosis-labs/osmosis/v32/x/concentrated-liquidity/model"
	"github.com/osmosis-labs/osmosis/v32/x/concentrated-liquidity/swapstrategy"
	"github.com/osmosis-labs/sqs/domain"
	cosmwasmdomain "github.com/osmosis-labs/sqs/domain/cosmwasm"
	ingesttypes "github.com/osmosis-labs/sqs/ingest/types"
	"github.com/osmosis-labs/sqs/router/usecase/routertesting/parsing"
	"github.com/stretchr/testify/require"
)

// Run the original SQS bucket walk with v31's own strategy and tick math.
// Record the first two crossings so tests can probe either side of each.
func referenceSwap(p *concentratedmodel.Pool, ticks *ingesttypes.TickModel, token sdk.Coin, zeroForOne, exactOut bool, boundaries *[]osmomath.Int) (sdk.Coin, error) {
	if ticks.HasNoLiquidity {
		return sdk.Coin{}, domain.ConcentratedNoLiquidityError{PoolId: p.Id}
	}
	i := ticks.CurrentTickIndex
	if i < 0 || i >= int64(len(ticks.Ticks)) {
		return sdk.Coin{}, domain.ConcentratedCurrentTickNotWithinBucketError{PoolId: p.Id, CurrentBucketIndex: i, TotalBuckets: int64(len(ticks.Ticks))}
	}
	b := ticks.Ticks[i]
	if !p.IsCurrentTickInRange(b.LowerTick, b.UpperTick) {
		return sdk.Coin{}, domain.ConcentratedCurrentTickAndBucketMismatchError{PoolID: p.Id, CurrentTick: p.CurrentTick, LowerTick: b.LowerTick, UpperTick: b.UpperTick}
	}
	price := p.CurrentSqrtPrice
	if price.IsZero() {
		return sdk.Coin{}, domain.ConcentratedZeroCurrentSqrtPriceError{PoolId: p.Id}
	}
	strategy := swapstrategy.New(zeroForOne, osmomath.BigDecFromDec(osmomath.SmallestDec()), nil, p.SpreadFactor)
	remaining, total := token.Amount.ToLegacyDec(), osmomath.ZeroDec()
	for remaining.IsPositive() {
		if i < 0 || i >= int64(len(ticks.Ticks)) {
			err := domain.ConcentratedNotEnoughLiquidityToCompleteSwapError{PoolId: p.Id}
			if exactOut {
				err.AmountOut = token.String()
			} else {
				err.AmountIn = token.String()
			}
			return sdk.Coin{}, err
		}
		bucket := ticks.Ticks[i]
		tick := bucket.UpperTick
		if zeroForOne {
			tick = bucket.LowerTick
			i--
		} else {
			i++
		}
		target, err := clmath.TickToSqrtPrice(tick)
		if err != nil {
			return sdk.Coin{}, err
		}
		var used, result, fee osmomath.Dec
		if exactOut {
			price, used, result, fee = strategy.ComputeSwapWithinBucketInGivenOut(price, target, bucket.LiquidityAmount, remaining)
			remaining.SubMut(used)
			total.AddMut(result).AddMut(fee)
		} else {
			price, used, result, fee = strategy.ComputeSwapWithinBucketOutGivenIn(price, target, bucket.LiquidityAmount, remaining)
			remaining.SubMut(used).SubMut(fee)
			total.AddMut(result)
		}
		if boundaries != nil && len(*boundaries) < 2 && price.Equal(target) {
			*boundaries = append(*boundaries, token.Amount.ToLegacyDec().Sub(remaining).TruncateInt())
		}
	}
	denom := p.Token1
	if token.Denom == p.Token1 {
		denom = p.Token0
	}
	if exactOut {
		total = total.Ceil()
	}
	return sdk.Coin{Denom: denom, Amount: total.TruncateInt()}, nil
}

// Some v31 boundary cases panic on a negative fractional spread charge.
// Compare the panic value too, before the route layer converts it to an error.
func swapOutcome(f func() (sdk.Coin, error)) (coin sdk.Coin, err error, panicked any) {
	defer func() { panicked = recover() }()
	coin, err = f()
	return
}

func TestConcentratedSwapMainnetParity(t *testing.T) {
	pools, tickMap, err := parsing.ReadPools("../routertesting/parsing/pools.json")
	require.NoError(t, err)
	huge, ok := osmomath.NewIntFromString("1000000000000000000000000000000000000000000000000000000000000")
	require.True(t, ok)
	var tested, cases, panics int
	for _, pool := range pools {
		p, ok := pool.GetUnderlyingPool().(*concentratedmodel.Pool)
		if !ok {
			continue
		}
		tested++
		ticks := tickMap[p.Id]
		for _, zeroForOne := range []bool{true, false} {
			in, out := p.Token0, p.Token1
			if !zeroForOne {
				in, out = out, in
			}
			for _, exactOut := range []bool{false, true} {
				r, err := NewRoutablePool(pool, in, out, osmomath.ZeroDec(), cosmwasmdomain.CosmWasmPoolsParams{})
				require.NoError(t, err)
				denom, quote := in, r.CalculateTokenOutByTokenIn
				if exactOut {
					denom, quote = out, r.CalculateTokenInByTokenOut
				}
				var boundaries []osmomath.Int
				check := func(amount osmomath.Int, record *[]osmomath.Int) {
					token := sdk.NewCoin(denom, amount)
					want, wantErr, wantPanic := swapOutcome(func() (sdk.Coin, error) { return referenceSwap(p, ticks, token, zeroForOne, exactOut, record) })
					got, err, gotPanic := swapOutcome(func() (sdk.Coin, error) { return quote(t.Context(), token) })
					require.Equalf(t, wantPanic, gotPanic, "pool %d zeroForOne=%t exactOut=%t amount=%s", p.Id, zeroForOne, exactOut, amount)
					if wantPanic != nil {
						panics++
					}
					require.Equalf(t, wantErr, err, "pool %d zeroForOne=%t exactOut=%t amount=%s", p.Id, zeroForOne, exactOut, amount)
					require.Equalf(t, want, got, "pool %d zeroForOne=%t exactOut=%t amount=%s", p.Id, zeroForOne, exactOut, amount)
					cases++
				}
				check(osmomath.OneInt(), nil)
				check(osmomath.NewInt(1_000_000), nil)
				check(osmomath.NewInt(1_000_000_000_000), nil)
				check(huge, &boundaries)
				for _, boundary := range boundaries {
					for _, offset := range []int64{-1, 0, 1} {
						if amount := boundary.AddRaw(offset); !amount.IsNegative() {
							check(amount, nil)
						}
					}
				}
			}
		}
	}
	require.Equal(t, len(tickMap), tested)
	require.Positive(t, tested)
	t.Logf("%d pools, %d swaps including %d matching panics", tested, cases, panics)
}

func TestConcentratedSwapRoundedBoundary(t *testing.T) {
	// Price 1 -> 2, liquidity 9. Gross 10 less 10% reaches the target,
	// but v31 rounds 1/9 up, so the total debit is greater than 10.
	p := &concentratedmodel.Pool{Id: 1, Token0: "aaa", Token1: "bbb", CurrentSqrtPrice: osmomath.OneBigDec(), SpreadFactor: osmomath.NewDecWithPrec(1, 1)}
	ticks := &ingesttypes.TickModel{Ticks: []ingesttypes.LiquidityDepthsWithRange{
		{LowerTick: 0, UpperTick: 3_000_000, LiquidityAmount: osmomath.NewDec(9)},
		{LowerTick: 3_000_000, UpperTick: 8_000_000, LiquidityAmount: osmomath.NewDec(90)},
	}}
	wrapper := ingesttypes.NewPool(p, ingesttypes.SQSPool{})
	require.NoError(t, wrapper.SetTickModel(ticks))
	r := &routableConcentratedPoolImpl{ChainPool: p, TickModel: ticks, wrapper: wrapper}
	cache := r.swapCache()
	for _, n := range []int64{1, 10, 21, 9, 10} {
		token := sdk.NewInt64Coin("bbb", n)
		want, err := referenceSwap(p, ticks, token, false, false, nil)
		require.NoError(t, err)
		got, err := r.CalculateTokenOutByTokenIn(t.Context(), token)
		require.NoError(t, err)
		require.Equal(t, want, got)
		if n == 1 {
			require.Len(t, *cache.upper.Load(), 1)
			require.True(t, (*cache.upper.Load())[0].inTotal.GT(osmomath.NewDec(10)))
		}
	}
	require.Len(t, *cache.upper.Load(), 2)
	require.Nil(t, cache.lower.Load())
	require.Same(t, cache, r.swapCache())
	p.CurrentTick++
	require.NotSame(t, cache, r.swapCache())
	p.CurrentTick--
	p.SpreadFactor = osmomath.ZeroDec()
	require.NotSame(t, cache, r.swapCache())
	p.SpreadFactor = osmomath.NewDecWithPrec(1, 1)
	p.CurrentSqrtPrice = osmomath.NewBigDec(2)
	require.NotSame(t, cache, r.swapCache())
	p.CurrentSqrtPrice = osmomath.OneBigDec()
	require.NoError(t, wrapper.SetTickModel(ticks))
	require.NotSame(t, cache, r.swapCache())
	cache = r.swapCache()
	wrapper.SetUnderlyingPool(p)
	require.NotSame(t, cache, r.swapCache())
}

func TestConcentratedSwapConcurrentGrowth(t *testing.T) {
	pools, ticks, err := parsing.ReadPools("../routertesting/parsing/pools.json")
	require.NoError(t, err)
	for _, pool := range pools {
		if pool.GetId() != 1436 {
			continue
		}
		p := pool.GetUnderlyingPool().(*concentratedmodel.Pool)
		var wg sync.WaitGroup
		for i := range 32 {
			wg.Go(func() {
				zeroForOne, exactOut := i&1 == 0, i&2 != 0
				denom := p.Token0
				if zeroForOne == exactOut {
					denom = p.Token1
				}
				token := sdk.NewInt64Coin(denom, 1_000_000<<uint(i/4))
				r, err := NewRoutablePool(pool, p.Token0, p.Token1, osmomath.ZeroDec(), cosmwasmdomain.CosmWasmPoolsParams{})
				if err != nil {
					t.Error(err)
					return
				}
				quote := r.CalculateTokenOutByTokenIn
				if exactOut {
					quote = r.CalculateTokenInByTokenOut
				}
				want, wantErr := referenceSwap(p, ticks[p.Id], token, zeroForOne, exactOut, nil)
				for range 20 {
					got, err := quote(t.Context(), token)
					if err != wantErr || !got.IsEqual(want) {
						t.Errorf("got %v %v, want %v %v", got, err, want, wantErr)
						return
					}
				}
			})
		}
		wg.Wait()
		return
	}
	t.Fatal("missing WBTC/USDC pool")
}
