package route

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/osmosis-labs/sqs/domain"
	"github.com/osmosis-labs/sqs/log"
	"github.com/osmosis-labs/sqs/router/usecase/pools"

	"github.com/osmosis-labs/osmosis/osmomath"

	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/prometheus/client_golang/prometheus"
	"go.uber.org/zap"
)

var _ domain.Route = &RouteImpl{}

type RouteImpl struct {
	Pools []domain.RoutablePool `json:"pools"`
	// HasGeneralizedCosmWasmPool is true if the route contains a generalized cosmwasm pool.
	// We track whether a route contains a generalized cosmwasm pool
	// so that we can exclude it from split quote logic.
	// The reason for this is that making network requests to chain is expensive.
	// As a result, we want to minimize the number of requests we make.
	HasGeneralizedCosmWasmPool bool `json:"has-cw-pool"`
	// HasCanonicalOrderbookPool is true if the route contains a canonical orderbook pool.
	HasCanonicalOrderbookPool bool `json:"-"`
}

type RouteImpls []RouteImpl

type RouteWithOutAmount struct {
	RouteImpl
	OutAmount osmomath.Int `json:"out_amount"`
	InAmount  osmomath.Int `json:"in_amount"`
}

var _ domain.SplitRoute = &RouteWithOutAmount{}

// GetAmountIn implements domain.SplitRoute.
func (r RouteWithOutAmount) GetAmountIn() osmomath.Int {
	return r.InAmount
}

// GetAmountOut implements domain.SplitRoute.
func (r RouteWithOutAmount) GetAmountOut() osmomath.Int {
	return r.OutAmount
}

// CalculateTokenOutByTokenIn calculates the token out amount given the token in amount for each route in r.
// Results and failures retain candidate order, including when RPCs complete out of order.
func (r RouteImpls) CalculateTokenOutByTokenIn(ctx context.Context, tokenIn sdk.Coin) ([]RouteWithOutAmount, []error) {
	results := make([]RouteWithOutAmount, 0, len(r))
	var failures []error
	if !slices.ContainsFunc(r, func(route RouteImpl) bool { return route.HasGeneralizedCosmWasmPool }) {
		for _, route := range r {
			result, err := route.quoteOut(ctx, tokenIn)
			if err != nil {
				failures = append(failures, err)
				continue
			}
			results = append(results, result)
		}
		return results, failures
	}

	// Only generalized CosmWasm routes need network I/O. Give each goroutine
	// its own output slot, then compact successful results after they finish.
	results = results[:len(r)]
	errs := make([]error, len(r))
	var wg sync.WaitGroup
	for i := range r {
		wg.Go(func() { results[i], errs[i] = r[i].quoteOut(ctx, tokenIn) })
	}
	wg.Wait()
	successful := results[:0]
	for i, err := range errs {
		if err != nil {
			failures = append(failures, err)
			continue
		}
		successful = append(successful, results[i])
	}
	return successful, failures
}

func (r RouteImpl) quoteOut(ctx context.Context, tokenIn sdk.Coin) (RouteWithOutAmount, error) {
	out, err := r.CalculateTokenOutByTokenIn(ctx, tokenIn)
	if err != nil {
		return RouteWithOutAmount{}, err
	}
	if out.Amount.IsNil() {
		out.Amount = osmomath.ZeroInt()
	}
	return RouteWithOutAmount{RouteImpl: r, InAmount: tokenIn.Amount, OutAmount: out.Amount}, nil
}

// spotPriceErrorResultCounter counts the pools whose spot price could not be computed when
// preparing a quote result. It has no labels: the denoms involved are in the error log, and as
// labels they would create a series per combination of three denoms.
var spotPriceErrorResultCounter = prometheus.NewCounter(
	prometheus.CounterOpts{
		Name: "sqs_routes_spot_price_error_total",
		Help: "Spot price error when preparing result pools",
	},
)

func init() {
	// The counter was declared and incremented but never registered, so it was never exported.
	prometheus.MustRegister(spotPriceErrorResultCounter)
}

// PrepareResultPoolsOutGivenIn implements domain.Route.
// Strips away unnecessary fields from each pool in the route,
// leaving only the data needed by client
// The following are the list of fields that are returned to the client in each pool:
// - ID
// - Type
// - Balances
// - Spread Factor
// - Token Out Denom
// - Taker Fee
// Note that it mutates the route.
// Returns spot price before swap and the effective spot price
// with token in as base and token out as quote.
func (r RouteImpl) PrepareResultPoolsOutGivenIn(ctx context.Context, tokenIn sdk.Coin, spotPriceCalculator domain.SpotPriceQuoteCalculator, logger log.Logger) ([]domain.RoutablePool, osmomath.Dec, osmomath.Dec, error) {
	var (
		routeSpotPriceInBaseOutQuote     = osmomath.OneDec()
		effectiveSpotPriceInBaseOutQuote = osmomath.OneDec()
	)

	newPools := make([]domain.RoutablePool, 0, len(r.Pools))

	for _, pool := range r.Pools {
		// Compute spot price before swap.
		var (
			spotPriceInBaseOutQuote osmomath.BigDec
			err                     error
		)
		if pool.GetSQSType() == domain.Orderbook {
			spotPriceInBaseOutQuote, err = spotPriceCalculator.CalcSpotPrice(ctx, tokenIn.Denom, pool.GetTokenOutDenom())
		} else {
			spotPriceInBaseOutQuote, err = pool.CalcSpotPrice(ctx, tokenIn.Denom, pool.GetTokenOutDenom())
		}
		if err != nil {
			logger.Error("failed to calculate spot price for pool", zap.Uint64("pool_id", pool.GetId()), zap.String("base_denom", tokenIn.Denom), zap.String("quote_denom", pool.GetTokenOutDenom()), zap.Error(err))

			// We don't want to fail the entire quote if one pool fails to calculate spot price.
			// The zero spot price makes the route spot price zero, which PrepareResult reports
			// as an unknown price impact.
			spotPriceInBaseOutQuote = osmomath.ZeroBigDec()

			// Increment the counter for the error
			spotPriceErrorResultCounter.Inc()
		}

		// Charge taker fee
		tokenIn = pool.ChargeTakerFeeExactIn(tokenIn)

		tokenOut, err := pool.CalculateTokenOutByTokenIn(ctx, tokenIn)
		if err != nil {
			return nil, osmomath.Dec{}, osmomath.Dec{}, err
		}

		// Update effective spot price
		effectiveSpotPriceInBaseOutQuote.MulMut(tokenOut.Amount.ToLegacyDec().QuoMut(tokenIn.Amount.ToLegacyDec()))

		// Note, in the future we may want to increase the precision of the spot price
		routeSpotPriceInBaseOutQuote.MulMut(spotPriceInBaseOutQuote.Dec())

		newPool := pools.NewRoutableResultPool(
			pool.GetId(),
			pool.GetType(),
			pool.GetSpreadFactor(),
			pool.GetTokenOutDenom(),
			pool.GetTakerFee(),
			pool.GetLiquidityCap(),
			pool.GetCodeID(),
		)

		newPools = append(newPools, newPool)

		tokenIn = tokenOut
	}
	return newPools, routeSpotPriceInBaseOutQuote, effectiveSpotPriceInBaseOutQuote, nil
}

// PrepareResultPoolsOutGivenIn implements domain.Route.
// Strips away unnecessary fields from each pool in the route,
// leaving only the data needed by client
// The following are the list of fields that are returned to the client in each pool:
// - ID
// - Type
// - Balances
// - Spread Factor
// - Token Out Denom
// - Taker Fee
// Note that it mutates the route.
// Returns spot price before swap and the effective spot price
// with token out as base and token in as quote.
func (r RouteImpl) PrepareResultPoolsInGivenOut(ctx context.Context, tokenOut sdk.Coin, logger log.Logger) ([]domain.RoutablePool, osmomath.Dec, osmomath.Dec, error) {
	var (
		routeSpotPriceOutBaseInQuote     = osmomath.OneDec()
		effectiveSpotPriceOutBaseInQuote = osmomath.OneDec()
	)

	newPools := make([]domain.RoutablePool, 0, len(r.Pools))

	for _, pool := range r.Pools {
		// Compute spot price before swap.
		spotPriceOutBaseInQuote, err := pool.CalcSpotPrice(ctx, tokenOut.Denom, pool.GetTokenInDenom())
		if err != nil {
			logger.Error("failed to calculate spot price for pool", zap.Uint64("pool_id", pool.GetId()), zap.String("base_denom", tokenOut.Denom), zap.String("quote_denom", pool.GetTokenInDenom()), zap.Error(err))

			// We don't want to fail the entire quote if one pool fails to calculate spot price.
			// The zero spot price makes the route spot price zero, which PrepareResult reports
			// as an unknown price impact.
			spotPriceOutBaseInQuote = osmomath.ZeroBigDec()

			// Increment the counter for the error
			spotPriceErrorResultCounter.Inc()
		}

		tokenIn, err := pool.CalculateTokenInByTokenOut(ctx, tokenOut)
		if err != nil {
			return nil, osmomath.Dec{}, osmomath.Dec{}, err
		}

		// Update effective spot price before charging the taker fee, so that it excludes
		// the fee the same way PrepareResultPoolsOutGivenIn does for exact-in.
		effectiveSpotPriceOutBaseInQuote.MulMut(tokenIn.Amount.ToLegacyDec().QuoMut(tokenOut.Amount.ToLegacyDec()))

		// Charge taker fee
		tokenIn = pool.ChargeTakerFeeExactOut(tokenIn)

		// Note, in the future we may want to increase the precision of the spot price
		routeSpotPriceOutBaseInQuote.MulMut(spotPriceOutBaseInQuote.Dec())

		newPool := pools.NewExactAmountOutRoutableResultPool(
			pool.GetId(),
			pool.GetType(),
			pool.GetSpreadFactor(),
			pool.GetTokenInDenom(),
			pool.GetTakerFee(),
			pool.GetLiquidityCap(),
			pool.GetCodeID(),
		)

		newPools = append(newPools, newPool)

		tokenOut = tokenIn
	}
	return newPools, routeSpotPriceOutBaseInQuote, effectiveSpotPriceOutBaseInQuote, nil
}

// GetPools implements Route.
func (r *RouteImpl) GetPools() []domain.RoutablePool {
	return r.Pools
}

// CalculateTokenOutByTokenIn implements Route.
func (r *RouteImpl) CalculateTokenOutByTokenIn(ctx context.Context, tokenIn sdk.Coin) (tokenOut sdk.Coin, err error) {
	defer func() {
		// TODO: cover this by test
		if r := recover(); r != nil {
			tokenOut = sdk.Coin{}
			err = fmt.Errorf("error when calculating out by in in route: %v", r)
		}
	}()

	for _, pool := range r.Pools {
		// Charge taker fee
		tokenIn = pool.ChargeTakerFeeExactIn(tokenIn)
		if tokenIn.Amount.IsNil() || tokenIn.Amount.IsZero() {
			return sdk.Coin{}, nil
		}

		tokenOut, err = pool.CalculateTokenOutByTokenIn(ctx, tokenIn)
		if err != nil {
			return sdk.Coin{}, err
		}

		tokenIn = tokenOut
	}

	return tokenOut, nil
}

// CalculateTokenInByTokenOut implements Route.
func (r *RouteImpl) CalculateTokenInByTokenOut(ctx context.Context, tokenOut sdk.Coin) (tokenIn sdk.Coin, err error) {
	defer func() {
		// TODO: cover this by test
		if r := recover(); r != nil {
			tokenIn = sdk.Coin{}
			err = fmt.Errorf("error when calculating in by out in route: %v", r)
		}
	}()

	for _, pool := range r.Pools {
		tokenIn, err = pool.CalculateTokenInByTokenOut(ctx, tokenOut)
		if err != nil {
			return sdk.Coin{}, err
		}

		// Charge taker fee
		tokenIn = pool.ChargeTakerFeeExactOut(tokenIn)

		if tokenIn.Amount.IsNil() || tokenIn.Amount.IsZero() {
			return sdk.Coin{}, nil
		}

		tokenOut = tokenIn
	}

	return tokenIn, nil
}

// String implements domain.Route.
func (r *RouteImpl) String() string {
	var strBuilder strings.Builder
	for _, pool := range r.Pools {
		_, err := strBuilder.WriteString(fmt.Sprintf("{{%s %s}}", pool.String(), pool.GetTokenOutDenom()))
		if err != nil {
			panic(err)
		}
	}

	return strBuilder.String()
}

// GetTokenOutDenom implements domain.Route.
// Returns token out denom of the last pool in the route.
// If route is empty, returns empty string.
func (r *RouteImpl) GetTokenOutDenom() string {
	if len(r.Pools) == 0 {
		return ""
	}

	return r.Pools[len(r.Pools)-1].GetTokenOutDenom()
}

// GetTokenInDenom implements domain.Route.
// Returns token in denom of the last pool in the route.
// If route is empty, returns empty string.
func (r *RouteImpl) GetTokenInDenom() string {
	if len(r.Pools) == 0 {
		return ""
	}

	return r.Pools[len(r.Pools)-1].GetTokenInDenom()
}

// ContainsGeneralizedCosmWasmPool implements domain.Route.
func (r *RouteImpl) ContainsGeneralizedCosmWasmPool() bool {
	return r.HasGeneralizedCosmWasmPool
}
