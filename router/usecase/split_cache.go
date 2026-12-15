package usecase

import (
	"context"
	"math/big"
	"sort"

	sdkmath "cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/osmosis-labs/osmosis/osmomath"
	"github.com/osmosis-labs/sqs/domain"
	"github.com/osmosis-labs/sqs/router/usecase/route"
)

// routeRanking lives for one quote. Only the candidate paths in routes may
// enter the cross-request cache, never amounts or failures.
type routeRanking struct {
	routes       []route.RouteImpl
	whole, share []route.RouteWithOutAmount
}

func newRouteRanking(whole, share []route.RouteWithOutAmount, limit int) *routeRanking {
	routes := cutRoutesForSplits(limit, filterAndConvertDuplicatePoolIDRankedRoutes(whole))
	if len(share) > 0 {
		routes = appendMissingRoutes(routes, cutRoutesForSplits(limit, filterAndConvertDuplicatePoolIDRankedRoutes(share)))
	}
	return &routeRanking{routes: routes, whole: whole, share: share}
}

// Filtering generalized pools or retrying without CosmWasm inputs can change
// which routes overlap. Reapply pool exclusions in each ranking independently,
// breaking ties in the order of the remaining candidates.
func splitCandidates(routes []route.RouteImpl, quotes []route.RouteWithOutAmount, limit int, exactIn bool) []route.RouteImpl {
	if len(quotes) == 0 {
		return nil
	}
	selected := make([]route.RouteWithOutAmount, 0, len(routes))
	for _, r := range routes {
		if q, ok := rankedQuote(r, quotes); ok {
			selected = append(selected, q)
		}
	}
	sort.SliceStable(selected, func(i, j int) bool {
		if exactIn {
			return selected[i].OutAmount.GT(selected[j].OutAmount)
		}
		return selected[i].InAmount.LT(selected[j].InAmount)
	})
	return cutRoutesForSplits(limit, filterAndConvertDuplicatePoolIDRankedRoutes(selected))
}

func rankedQuote(r route.RouteImpl, quotes []route.RouteWithOutAmount) (route.RouteWithOutAmount, bool) {
	for i := range quotes {
		if sameRoutePools(r, quotes[i].RouteImpl) {
			return quotes[i], true
		}
	}
	return route.RouteWithOutAmount{}, false
}

type splitAmounts [totalIncrements + 1]osmomath.Int

type splitRow struct {
	route    route.RouteImpl
	values   splitAmounts
	computed [totalIncrements + 1]bool
	wholeErr error
}

// The same row is used by both rankings and by retries after a leg is
// dropped. A computed nil is an unreachable exact-out increment.
type splitCache struct {
	amounts splitAmounts
	rows    []splitRow
	exactIn bool
	denom   string
}

func newSplitCache(token sdk.Coin, ranking *routeRanking, limit int, exactIn bool) *splitCache {
	c := &splitCache{rows: make([]splitRow, len(ranking.routes)), exactIn: exactIn, denom: token.Denom}
	c.amounts[0], c.amounts[totalIncrements] = zero, token.Amount
	// Truncate once per increment. The intermediate product may exceed
	// the SDK integer limit, but the quotient never exceeds the original amount.
	total := token.Amount.BigInt()
	divisor := big.NewInt(int64(totalIncrements))
	for p := uint8(1); p < totalIncrements; p++ {
		part := big.NewInt(int64(p))
		part.Mul(part, total).Quo(part, divisor)
		c.amounts[p] = sdkmath.NewIntFromBigIntMut(part)
	}
	share, hasShare := splitShare(token, limit)
	for i, r := range ranking.routes {
		row := &c.rows[i]
		row.route = r
		if ranking.whole != nil {
			row.seed(totalIncrements, ranking.whole, exactIn)
		}
		if hasShare {
			for p := uint8(1); p < totalIncrements; p++ {
				if c.amounts[p].Equal(share.Amount) {
					row.seed(p, ranking.share, exactIn)
				}
			}
		}
	}
	return c
}

func (row *splitRow) seed(p uint8, quotes []route.RouteWithOutAmount, exactIn bool) {
	q, ok := rankedQuote(row.route, quotes)
	row.computed[p] = true
	if !ok {
		// Ranking tried every route. Missing results failed at this amount.
		if exactIn {
			row.values[p] = zero
		}
		if p == totalIncrements {
			row.wholeErr = domain.ErrNoTokensOut
		}
		return
	}
	if exactIn {
		row.values[p] = q.OutAmount
	} else {
		row.values[p] = q.InAmount
	}
}

// Bind once, outside the dynamic programming loop. A split has only a
// handful of routes, and the two rankings can have different orders.
func (c *splitCache) bind(routes []route.RouteImpl) []*splitRow {
	rows := make([]*splitRow, len(routes))
	for i, r := range routes {
		for j := range c.rows {
			if sameRoutePools(c.rows[j].route, r) {
				rows[i] = &c.rows[j]
				break
			}
		}
	}
	return rows
}

func (c *splitCache) value(ctx context.Context, row *splitRow, p uint8) osmomath.Int {
	if row.computed[p] {
		return row.values[p]
	}
	coin := sdk.Coin{Denom: c.denom, Amount: c.amounts[p]}
	var result sdk.Coin
	var err error
	if c.exactIn {
		result, err = row.route.CalculateTokenOutByTokenIn(ctx, coin)
		if err != nil || result.Amount.IsNil() {
			result.Amount = zero
		}
	} else {
		result, err = row.route.CalculateTokenInByTokenOut(ctx, coin)
		if err != nil || result.Amount.IsNil() || !result.Amount.IsPositive() {
			result.Amount = unreachableInput
		}
	}
	if p == totalIncrements {
		row.wholeErr = err
	}
	row.computed[p] = true
	row.values[p] = result.Amount
	return result.Amount
}
