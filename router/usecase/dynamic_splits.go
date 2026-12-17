package usecase

import (
	"context"
	"errors"
	"fmt"
	"sort"

	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/osmosis-labs/osmosis/osmomath"
	"github.com/osmosis-labs/sqs/domain"
	"github.com/osmosis-labs/sqs/router/usecase/route"
)

type split struct {
	routeIncrements []uint8
	amountOut       osmomath.Int
}

const totalIncrements = uint8(10)

// getSplitQuote returns the best quote for the given routes and tokenIn.
// It uses dynamic programming to find the optimal split of the tokenIn among the routes.
// The algorithm is based on the knapsack problem.
// The time complexity is O(n * m²), where n is the number of routes and m is the totalIncrements.
// The space complexity is O(n * m).
func getSplitQuote(ctx context.Context, routes []route.RouteImpl, tokenIn sdk.Coin, cache *splitCache) (domain.Quote, error) {
	// Routes must be non-empty
	if len(routes) == 0 {
		return nil, errors.New("no routes")
	}
	// If only one route, return the best single route quote
	rows := cache.bind(routes)
	if len(routes) == 1 {
		r := routes[0]
		amount := cache.value(ctx, rows[0], totalIncrements)
		if err := rows[0].wholeErr; err != nil {
			return nil, err
		}

		quote := &quoteExactAmountIn{
			AmountIn:  tokenIn,
			AmountOut: amount,
			Route: []domain.SplitRoute{&route.RouteWithOutAmount{
				RouteImpl: r,
				OutAmount: amount,
				InAmount:  tokenIn.Amount,
			}},
		}

		return quote, nil
	}

	// proportions[j][x] stores the proportion of tokens used for the j-th
	// route that leads to the optimal value at each state. The proportions slice,
	// essentially, records the decision made at each step.
	proportions := make([][totalIncrements + 1]uint8, len(routes)+1)
	dp := make([]splitAmounts, len(routes)+1)
	for x := range dp[0] {
		dp[0][x] = zero
	}
	for j := range dp {
		dp[j][0] = zero
	}

	// Step 2: fill the tables
	for j := 1; j <= len(routes); j++ {
		for x := uint8(1); x <= totalIncrements; x++ {
			dp[j][x] = dp[j-1][x] // Not using the j-th route
			proportions[j][x] = 0 // Default increment (0% of the token)

			for p := uint8(1); p <= x; p++ {
				// Consider two scenarios:
				// 1) Not using the j-th route at all, which would yield an output of dp[j-1][x].
				// 2) Using the j-th route with a certain proportion p of the input.
				//
				// The recurrence relation would be:
				// dp[j][x] = max(dp[j−1][x], dp[j−1][x−p] + output from j - th route with proportion p)
				noChoice := dp[j][x]
				choice := dp[j-1][x-p].Add(cache.value(ctx, rows[j-1], p))

				if choice.GT(noChoice) {
					dp[j][x] = choice
					proportions[j][x] = p
				}
			}
		}
	}

	// Step 3: trace back to find the optimal proportions
	x, j := totalIncrements, len(routes)
	optimalProportions := make([]uint8, len(routes)+1)
	for j > 0 {
		optimalProportions[j] = proportions[j][x]
		x -= proportions[j][x]
		j -= 1
	}

	optimalProportions = optimalProportions[1:]

	bestSplit := split{
		routeIncrements: optimalProportions,
		amountOut:       dp[len(routes)][totalIncrements],
	}

	if bestSplit.amountOut.IsZero() {
		return nil, domain.ErrAmountOutZero
	}

	// Step 4: validate the found choice
	totalIncrementsInSplits := uint8(0)
	resultRoutes := make([]domain.SplitRoute, 0, len(routes))
	resultRouteIdx := make([]int, 0, len(routes))
	totalAmountOutFromSplits := osmomath.ZeroInt()
	for i, currentRouteIncrement := range bestSplit.routeIncrements {
		currentRoute := routes[i]

		if currentRouteIncrement == 0 {
			continue
		}
		inAmount := cache.amounts[currentRouteIncrement]
		outAmount := rows[i].values[currentRouteIncrement]

		isAmountInNilOrZero := inAmount.IsNil() || inAmount.IsZero()
		isAmountOutNilOrZero := outAmount.IsNil() || outAmount.IsZero()
		if isAmountInNilOrZero && isAmountOutNilOrZero {
			continue
		}

		if isAmountInNilOrZero {
			return nil, fmt.Errorf("in amount is zero when out is not (%s), route index (%d)", outAmount, i)
		}

		if isAmountOutNilOrZero {
			return nil, fmt.Errorf("out amount is zero when in is not (%s), route index (%d)", inAmount, i)
		}

		resultRoutes = append(resultRoutes, &route.RouteWithOutAmount{
			RouteImpl: currentRoute,
			InAmount:  inAmount,
			OutAmount: outAmount,
		})
		resultRouteIdx = append(resultRouteIdx, i)

		totalIncrementsInSplits += currentRouteIncrement
		totalAmountOutFromSplits = totalAmountOutFromSplits.Add(outAmount)
	}

	if !totalAmountOutFromSplits.Equal(bestSplit.amountOut) {
		return nil, fmt.Errorf("total amount out from splits (%s) does not equal actual amount out (%s)", totalAmountOutFromSplits, bestSplit.amountOut)
	}

	// This may happen if one of the routes is consistently returning 0 amount out for all increments.
	// TODO: we may want to remove this check so that we get the best quote.
	if totalIncrementsInSplits != totalIncrements {
		return nil, fmt.Errorf("total increments (%d) does not match expected total increments (%d)", totalIncrementsInSplits, totalIncrements)
	}

	// Legs sharing a transmuter are only checked against it one at a time above; check the sum.
	// A leg that does not fit takes its route out of the re-split entirely instead of having its
	// share reduced, so a split that would fit with a smaller share on that route is not found.
	// Splitting over routes that share pools in finer increments is MTN-413.
	if remaining, dropped, err := routesWithoutOverdrawnLegs(ctx, routes, resultRoutes, resultRouteIdx, tokenIn.Denom, true); err != nil {
		return nil, err
	} else if dropped {
		return getSplitQuote(ctx, remaining, tokenIn, cache)
	}

	quote := &quoteExactAmountIn{
		AmountIn:  tokenIn,
		AmountOut: bestSplit.amountOut,
		Route:     resultRoutes,
	}

	return quote, nil
}

func isTransmuter(pool domain.RoutablePool) bool {
	t := pool.GetSQSType()
	return t == domain.AlloyedTransmuter || t == domain.TransmuterV1
}

// transmuterHop is the amount passing through one transmuter in one direction. outDenom is the
// denom the leg withdraws, kept for deposit entries, whose key has no token out denom.
type transmuterHop struct {
	pool     domain.RoutablePool
	amount   osmomath.Int
	outDenom string
}

// transmuterHopKey groups hops. An entry with balance set has no token in denom: it groups by
// the denom withdrawn only, since legs entering a multi-asset transmuter through different
// variants draw on the same balance of the denom they withdraw. An entry with deposit set has no
// token out denom: legs depositing the same denom raise its share of the pool together, whatever
// they withdraw, so their deposits are checked against its static limit together.
// An entry with neither set is one direction through the pool and has both denoms.
type transmuterHopKey struct {
	poolID        uint64
	tokenInDenom  string
	tokenOutDenom string
	balance       bool
	deposit       bool
}

// legTransmuterHops walks a leg hop by hop, as the route calculation does, and returns the
// amount that enters each transmuter on it (exact-in) or leaves it (exact-out), after taker fees,
// and, under the balance key, the amount that leaves it in both directions.
// Exact-out routes list pools from token out, so the walk runs output side first. denom is the
// quote's token in (exact-in) or token out (exact-out); the walk reads each hop's denoms from the
// coin it carries, since routable pools only know their token in denom once the result is prepared.
func legTransmuterHops(ctx context.Context, leg domain.SplitRoute, denom string, exactIn bool) (map[transmuterHopKey]transmuterHop, error) {
	hops := make(map[transmuterHopKey]transmuterHop)
	pools := leg.GetPools()
	if len(pools) == 0 {
		return hops, nil
	}

	coin := sdk.NewCoin(denom, leg.GetAmountOut())
	if exactIn {
		coin = sdk.NewCoin(denom, leg.GetAmountIn())
	}

	var err error
	for _, pool := range pools {
		if exactIn {
			coin = pool.ChargeTakerFeeExactIn(coin)
		}
		hopAmount, hopDenom := coin.Amount, coin.Denom
		if exactIn {
			coin, err = pool.CalculateTokenOutByTokenIn(ctx, coin)
		} else {
			coin, err = pool.CalculateTokenInByTokenOut(ctx, coin)
		}
		if err != nil {
			return nil, err
		}
		if isTransmuter(pool) {
			id, in, out := pool.GetId(), hopDenom, coin.Denom
			if !exactIn {
				in, out = coin.Denom, hopDenom
			}
			outAmount, inAmount := hopAmount, coin.Amount
			if exactIn {
				outAmount, inAmount = coin.Amount, hopAmount
			}
			hops[transmuterHopKey{poolID: id, tokenInDenom: in, tokenOutDenom: out}] = transmuterHop{pool, hopAmount, out}
			hops[transmuterHopKey{poolID: id, tokenOutDenom: out, balance: true}] = transmuterHop{pool, outAmount, out}
			hops[transmuterHopKey{poolID: id, tokenInDenom: in, deposit: true}] = transmuterHop{pool, inAmount, out}
		}
		if !exactIn {
			coin = pool.ChargeTakerFeeExactOut(coin)
		}
	}
	return hops, nil
}

// routesWithoutOverdrawnLegs checks every transmuter that more than one leg of a split passes
// through, at any hop. The DP scores each leg against the transmuter's full balance and static
// limit on its own, so the sum of the legs may be more than the pool allows. The amounts the legs
// send through the same transmuter and direction are summed and run through the pool's own
// calculation. Legs are kept largest first while the running total fits; the others are dropped.
// legRoutes[i] is the index in routes of legs[i]. It returns routes without the routes of the
// dropped legs and whether any was dropped.
func routesWithoutOverdrawnLegs(ctx context.Context, routes []route.RouteImpl, legs []domain.SplitRoute, legRoutes []int, denom string, exactIn bool) ([]route.RouteImpl, bool, error) {
	// Nothing to check unless a transmuter is on more than one leg.
	legsPerPool := make(map[uint64]int)
	shared := false
	for _, leg := range legs {
		seen := make(map[uint64]struct{})
		for _, pool := range leg.GetPools() {
			if _, ok := seen[pool.GetId()]; ok || !isTransmuter(pool) {
				continue
			}
			seen[pool.GetId()] = struct{}{}
			legsPerPool[pool.GetId()]++
			shared = shared || legsPerPool[pool.GetId()] > 1
		}
	}
	if !shared {
		return routes, false, nil
	}

	legHops := make([]map[transmuterHopKey]transmuterHop, len(legs))
	legsByKey := make(map[transmuterHopKey][]int)
	for i, leg := range legs {
		hops, err := legTransmuterHops(ctx, leg, denom, exactIn)
		if err != nil {
			return nil, false, err
		}
		legHops[i] = hops
		for key := range hops {
			legsByKey[key] = append(legsByKey[key], i)
		}
	}

	keys := make([]transmuterHopKey, 0, len(legsByKey))
	for key, sharing := range legsByKey {
		if len(sharing) > 1 {
			keys = append(keys, key)
		}
	}
	// The checks run in a fixed order, so that the same split always drops the same legs. Which
	// legs are dropped depends on it, since a leg dropped by one check is left out of the next.
	// Per pool, the balance checks come first, as their key has no token in denom. Then, per
	// token in denom, comes its deposit check, whose key has no token out denom, followed by its
	// per direction checks. Two keys of one pool never have both denoms equal, so the denoms
	// order them fully.
	sort.Slice(keys, func(a, b int) bool {
		if keys[a].poolID != keys[b].poolID {
			return keys[a].poolID < keys[b].poolID
		}
		if keys[a].tokenInDenom != keys[b].tokenInDenom {
			return keys[a].tokenInDenom < keys[b].tokenInDenom
		}
		return keys[a].tokenOutDenom < keys[b].tokenOutDenom
	})

	dropped := make(map[int]struct{})
	for _, key := range keys {
		sharing := make([]int, 0, len(legsByKey[key]))
		for _, i := range legsByKey[key] {
			if _, ok := dropped[i]; !ok {
				sharing = append(sharing, i)
			}
		}
		if len(sharing) < 2 {
			continue
		}
		sort.SliceStable(sharing, func(a, b int) bool {
			return legHops[sharing[a]][key].amount.GT(legHops[sharing[b]][key].amount)
		})

		pool := legHops[sharing[0]][key].pool
		total := osmomath.ZeroInt()
		kept := make([]int, 0, len(sharing))
		for n, i := range sharing {
			next := total.Add(legHops[i][key].amount)
			var err error
			switch {
			case key.deposit:
				err = depositOverLimit(ctx, key.tokenInDenom, next, legHops, append(kept, i), key)
			case key.balance:
				// Only the balance of the withdrawn denom is checked here; the limiter is
				// checked per token in denom.
				_, err = pool.CalculateTokenInByTokenOut(ctx, sdk.NewCoin(key.tokenOutDenom, next))
				if !errors.As(err, &domain.TransmuterInsufficientBalanceError{}) {
					err = nil
				}
			case exactIn:
				_, err = pool.CalculateTokenOutByTokenIn(ctx, sdk.NewCoin(key.tokenInDenom, next))
			default:
				_, err = pool.CalculateTokenInByTokenOut(ctx, sdk.NewCoin(key.tokenOutDenom, next))
			}
			// The largest leg already passed on its own when the DP scored it.
			if err != nil && n > 0 {
				dropped[i] = struct{}{}
				continue
			}
			kept = append(kept, i)
			total = next
		}
	}

	if len(dropped) == 0 {
		return routes, false, nil
	}

	droppedRoutes := make(map[int]struct{}, len(dropped))
	for i := range dropped {
		droppedRoutes[legRoutes[i]] = struct{}{}
	}
	kept := make([]route.RouteImpl, 0, len(routes))
	for i, r := range routes {
		if _, ok := droppedRoutes[i]; !ok {
			kept = append(kept, r)
		}
	}
	return kept, true, nil
}

// depositOverLimit reports a static limit error if depositing amount of tokenInDenom would push it
// over its limit. Only the limit is checked; balances are checked under the balance key. Each
// denom the legs withdraw is tried with the whole deposit: a swap to another variant keeps the
// pool's normalized total, so it never understates the new share, while a swap that mints the
// alloyed denom grows the total and would. A routable pool carries its token out denom, so each
// leg's own pool is used.
//
// When tokenInDenom is the alloyed denom, the legs burn it and nothing is deposited. The pool then
// checks every variant but the one withdrawn, at the weight it has once the whole amount is
// burned. For a variant that another of the legs withdraws that weight is too high, so a leg that
// fits can be dropped. The check is kept as it is on purpose: it holds whichever order the legs
// execute in, and it is the only check of the variants that no leg withdraws, whose weight the
// burns raise together while each leg alone stays within the limit.
func depositOverLimit(ctx context.Context, tokenInDenom string, amount osmomath.Int, legHops []map[transmuterHopKey]transmuterHop, legs []int, key transmuterHopKey) error {
	tried := make(map[string]struct{}, len(legs))
	for _, i := range legs {
		hop := legHops[i][key]
		if _, ok := tried[hop.outDenom]; ok {
			continue
		}
		tried[hop.outDenom] = struct{}{}
		_, err := hop.pool.CalculateTokenOutByTokenIn(ctx, sdk.NewCoin(tokenInDenom, amount))
		if errors.As(err, &domain.StaticRateLimiterInvalidUpperLimitError{}) {
			return err
		}
	}
	return nil
}

// unreachableInput is a sentinel marker for a dynamic-programming state that cannot be
// reached (a required amount of output cannot be produced by the routes considered so far).
// It is represented as a nil osmomath.Int so it can never be confused with a real input cost
// of zero, and any arithmetic on it is guarded by the isReachable helper below.
var unreachableInput = osmomath.Int{}

func isReachable(v osmomath.Int) bool {
	return !v.IsNil()
}

// getSplitQuoteInGivenOut returns the best exact-out (in-given-out) quote for the given
// routes and desired tokenOut. It is the input-minimising dual of getSplitQuote: where
// getSplitQuote splits the input across routes to MAXIMISE output, this splits the desired
// OUTPUT across routes to MINIMISE the total input required.
//
// The algorithm mirrors getSplitQuote's dynamic program, with four inversions:
//  1. dp[j][x] holds the MINIMUM input to produce x output-increments using the first j
//     routes (getSplitQuote holds the maximum output for x input-increments).
//  2. Unreachable states are seeded with the unreachableInput sentinel rather than zero,
//     because the minimum input to produce a positive output with no routes is undefined,
//     not zero. dp[*][0] = 0 (zero output needs zero input).
//  3. The optimiser keeps the smaller input (choice.LT(best)) rather than the larger output.
//  4. Per-increment cost is the input required for a proportion of the desired output, via
//     CalculateTokenInByTokenOut, rather than the output for a proportion of the input.
//
// The returned quote is a true exact-out quote (quoteExactAmountIn left nil).
func getSplitQuoteInGivenOut(ctx context.Context, routes []route.RouteImpl, tokenOut sdk.Coin, cache *splitCache) (domain.Quote, error) {
	// Routes must be non-empty
	if len(routes) == 0 {
		return nil, errors.New("no routes")
	}

	// If only one route, return the best single-route exact-out quote.
	rows := cache.bind(routes)
	if len(routes) == 1 {
		r := routes[0]
		amount := cache.value(ctx, rows[0], totalIncrements)
		if err := rows[0].wholeErr; err != nil {
			return nil, err
		}
		if amount.IsNil() {
			return nil, domain.ErrDesiredOutputNotProducible
		}

		quote := &quoteExactAmountOut{
			AmountIn:  amount,
			AmountOut: tokenOut,
			Route: []domain.SplitRoute{&route.RouteWithOutAmount{
				RouteImpl: r,
				OutAmount: tokenOut.Amount,
				InAmount:  amount,
			}},
		}

		return quote, nil
	}

	// proportions[j][x] records the output proportion routed through the j-th route at the
	// optimal (minimum-input) state. dp[j][x] holds that minimum input.
	proportions := make([][totalIncrements + 1]uint8, len(routes)+1)
	dp := make([]splitAmounts, len(routes)+1)
	// Positive outputs with no routes remain unreachable (nil).
	for j := range dp {
		dp[j][0] = zero
	}

	// Step 2: fill the tables.
	for j := 1; j <= len(routes); j++ {
		for x := uint8(1); x <= totalIncrements; x++ {
			// Default: do not use the j-th route; carry forward the best from the first j-1 routes.
			dp[j][x] = dp[j-1][x]
			proportions[j][x] = 0

			for p := uint8(1); p <= x; p++ {
				// Cost of producing p output-increments through route j-1.
				routeInput := cache.value(ctx, rows[j-1], p)
				if !isReachable(routeInput) {
					// Route cannot fill this proportion (error / insufficient liquidity).
					continue
				}

				// Remaining x-p output-increments must come from the first j-1 routes.
				remainder := dp[j-1][x-p]
				if !isReachable(remainder) {
					continue
				}

				choice := remainder.Add(routeInput)

				if !isReachable(dp[j][x]) || choice.LT(dp[j][x]) {
					dp[j][x] = choice
					proportions[j][x] = p
				}
			}
		}
	}

	// If the full desired output cannot be produced by any combination, fail rather than
	// returning a partial fill.
	if !isReachable(dp[len(routes)][totalIncrements]) {
		return nil, domain.ErrDesiredOutputNotProducible
	}

	// Step 3: trace back to find the optimal proportions.
	x, j := totalIncrements, len(routes)
	optimalProportions := make([]uint8, len(routes)+1)
	for j > 0 {
		optimalProportions[j] = proportions[j][x]
		x -= proportions[j][x]
		j -= 1
	}
	optimalProportions = optimalProportions[1:]

	bestSplit := split{
		routeIncrements: optimalProportions,
		amountOut:       tokenOut.Amount,
	}

	// Step 4: build the result routes and validate.
	//
	// Each selected route is assigned a proportion of the desired output. Independent
	// truncation of those proportions can leave the per-route outputs summing to slightly
	// less than the requested tokenOut. For exact-out this is not acceptable: the user must
	// receive exactly tokenOut. We therefore assign any truncation remainder to the LAST
	// selected route and compute that route's input from its exact (remainder-adjusted)
	// output, so the outputs sum to tokenOut.Amount precisely.

	// First pass: collect the selected route indices and their nominal (truncated) outputs.
	type selected struct {
		routeIndex int
		increment  uint8
		outAmount  osmomath.Int
	}
	selectedRoutes := make([]selected, 0, len(routes))
	totalIncrementsInSplits := uint8(0)
	nominalOutSum := osmomath.ZeroInt()

	for i, currentRouteIncrement := range bestSplit.routeIncrements {
		if currentRouteIncrement == 0 {
			continue
		}

		outAmount := cache.amounts[currentRouteIncrement]

		selectedRoutes = append(selectedRoutes, selected{
			routeIndex: i,
			increment:  currentRouteIncrement,
			outAmount:  outAmount,
		})
		totalIncrementsInSplits += currentRouteIncrement
		nominalOutSum = nominalOutSum.Add(outAmount)
	}

	if totalIncrementsInSplits != totalIncrements {
		return nil, fmt.Errorf("total increments (%d) does not match expected total increments (%d)", totalIncrementsInSplits, totalIncrements)
	}
	if len(selectedRoutes) == 0 {
		return nil, errors.New("no routes selected for split")
	}

	// Assign the truncation remainder to the last selected route so the outputs sum to
	// exactly tokenOut.Amount.
	remainder := tokenOut.Amount.Sub(nominalOutSum)
	if !remainder.IsZero() {
		last := &selectedRoutes[len(selectedRoutes)-1]
		last.outAmount = last.outAmount.Add(remainder)
	}

	// Second pass: compute the exact input for each route's exact output and build results.
	resultRoutes := make([]domain.SplitRoute, 0, len(selectedRoutes))
	totalAmountInFromSplits := osmomath.ZeroInt()
	totalAmountOutFromSplits := osmomath.ZeroInt()

	for _, sel := range selectedRoutes {
		currentRoute := routes[sel.routeIndex]
		outAmount := sel.outAmount

		if outAmount.IsNil() || !outAmount.IsPositive() {
			return nil, fmt.Errorf("non-positive out amount (%s) for selected route index (%d)", outAmount, sel.routeIndex)
		}

		// Only the leg that absorbed a nonzero remainder changed after scoring.
		inAmount := rows[sel.routeIndex].values[sel.increment]
		if !outAmount.Equal(cache.amounts[sel.increment]) {
			coinIn, err := currentRoute.CalculateTokenInByTokenOut(ctx, sdk.NewCoin(tokenOut.Denom, outAmount))
			if err != nil {
				return nil, fmt.Errorf("computing input for split route index (%d): %w", sel.routeIndex, err)
			}
			inAmount = coinIn.Amount
		}

		if inAmount.IsNil() || !inAmount.IsPositive() {
			return nil, fmt.Errorf("in amount is non-positive (%s) when out is %s, route index (%d)", inAmount, outAmount, sel.routeIndex)
		}

		resultRoutes = append(resultRoutes, &route.RouteWithOutAmount{
			RouteImpl: currentRoute,
			InAmount:  inAmount,
			OutAmount: outAmount,
		})

		totalAmountInFromSplits = totalAmountInFromSplits.Add(inAmount)
		totalAmountOutFromSplits = totalAmountOutFromSplits.Add(outAmount)
	}

	// The split outputs must sum to exactly the requested output.
	if !totalAmountOutFromSplits.Equal(tokenOut.Amount) {
		return nil, fmt.Errorf("total output from splits (%s) does not equal requested output (%s)", totalAmountOutFromSplits, tokenOut.Amount)
	}

	// See getSplitQuote: legs sharing a transmuter are only checked against it one at a time.
	legRoutes := make([]int, len(selectedRoutes))
	for i, sel := range selectedRoutes {
		legRoutes[i] = sel.routeIndex
	}
	if remaining, dropped, err := routesWithoutOverdrawnLegs(ctx, routes, resultRoutes, legRoutes, tokenOut.Denom, false); err != nil {
		return nil, err
	} else if dropped {
		return getSplitQuoteInGivenOut(ctx, remaining, tokenOut, cache)
	}

	quote := &quoteExactAmountOut{
		AmountIn:  totalAmountInFromSplits,
		AmountOut: sdk.NewCoin(tokenOut.Denom, totalAmountOutFromSplits),
		Route:     resultRoutes,
	}

	return quote, nil
}
