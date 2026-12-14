package usecase

import (
	"context"
	"sync"

	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/osmosis-labs/sqs/domain"
	"github.com/osmosis-labs/sqs/domain/mvc"
	ingesttypes "github.com/osmosis-labs/sqs/ingest/types"
	"github.com/osmosis-labs/sqs/log"
	"go.uber.org/zap"
)

// candidatePoolWrapper is an intermediary internal data
// structure for constructing all candidate routes related data.
// It contains pool denoms for validation after the initial route selection.
type candidatePoolWrapper struct {
	ingesttypes.CandidatePool
	PoolDenoms []string
}

type candidateRouteWrapper struct {
	Pools                     []candidatePoolWrapper
	IsCanonicalOrderboolRoute bool
}

// candidateRouteNode is a queued path in the candidate route search: the path's last pool and the
// index of the node holding the path without it, so that queued paths share their prefixes instead
// of each holding a copy. A parent of -1 means the path has only this pool.
type candidateRouteNode struct {
	pool   candidatePoolWrapper
	parent int
	length int
}

// candidateRoutePath returns the pools of the path ending at node index last, followed by next.
// last may be -1 for the empty path.
func candidateRoutePath(nodes []candidateRouteNode, last int, next candidatePoolWrapper) []candidatePoolWrapper {
	length := 1
	if last >= 0 {
		length += nodes[last].length
	}

	path := make([]candidatePoolWrapper, length)
	path[length-1] = next
	for i, j := last, length-2; i >= 0; i, j = nodes[i].parent, j-1 {
		path[j] = nodes[i].pool
	}

	return path
}

// maxCandidateRouteSearchPaths bounds the paths one candidate route search queues. Without a bound, a token
// that cannot reach max routes, such as one with only dust pools between it and the other token, queues
// every path up to max pools per route, which costs gigabytes of memory on mainnet when the min pool
// liquidity cap is 0. The search is breadth-first over pools sorted by rating, so a search that reaches
// the bound stops adding its deepest, lowest-rated paths. Queued paths are still expanded, so routes that
// end one pool after them are still found. On mainnet, some tokens priced through low liquidity pools only
// find their first route after tens of thousands of queued paths, so the bound sits well above that.
// Tests change it through export_test.go.
var maxCandidateRouteSearchPaths = 100_000

// ctxCheckInterval is how many expanded paths the candidate route search goes between checks of
// its context, so that a search for an abandoned request stops quickly without a check per path.
const ctxCheckInterval = 1000

// visitedPoolsSize bounds the pool IDs the candidate route search can mark as visited.
const visitedPoolsSize = 100_000

// visitedPools reuses the visited slices of finished searches, which are cleared before reuse.
var visitedPools = sync.Pool{
	New: func() any {
		visited := make([]bool, visitedPoolsSize)
		return &visited
	},
}

const (
	// initialSearchNodesCap is the capacity of a new search's nodes slice.
	initialSearchNodesCap = 256

	// maxPooledSearchNodesCap is the largest nodes slice, about 1.3 MB, that goes back to
	// searchNodesPool. A search that reaches maxCandidateRouteSearchPaths grows its slice to
	// about 8 MB; keeping one such slice per concurrent search would hold that memory for
	// the many small searches that need a fraction of it.
	maxPooledSearchNodesCap = 16_384
)

// searchNodesPool reuses the nodes slices of finished searches. A search that queues many paths
// grows its slice to hold them all; without reuse, every repricing of every token allocates and
// discards that slice again, which made it most of the memory allocated while pricing.
// Slices are cleared before reuse so that they do not keep pool denoms alive.
var searchNodesPool = sync.Pool{
	New: func() any {
		nodes := make([]candidateRouteNode, 0, initialSearchNodesCap)
		return &nodes
	},
}

type candidateRouteFinder struct {
	candidateRouteDataHolder mvc.CandidateRouteSearchDataHolder
	// excludedPools are skipped by every search regardless of the per-call options,
	// so that neither routing nor pricing can produce a route through them.
	excludedPools domain.CandidateRoutePoolIDFilterOptionCb
	// transmuterStatuses lets the search skip transmuters that are paused. May be nil.
	transmuterStatuses *domain.TransmuterStatuses
	// excludedOutDenoms are denoms that no hop of a returned route pays out. May be nil.
	excludedOutDenoms map[string]struct{}
	logger            log.Logger
}

var _ domain.CandidateRouteSearcher = candidateRouteFinder{}

func NewCandidateRouteFinder(candidateRouteDataHolder mvc.CandidateRouteSearchDataHolder, excludedPoolIDs []uint64, logger log.Logger) candidateRouteFinder {
	poolIDsToSkip := make(map[uint64]struct{}, len(excludedPoolIDs))
	for _, poolID := range excludedPoolIDs {
		poolIDsToSkip[poolID] = struct{}{}
	}

	return candidateRouteFinder{
		candidateRouteDataHolder: candidateRouteDataHolder,
		excludedPools:            domain.CandidateRoutePoolIDFilterOptionCb{PoolIDsToSkip: poolIDsToSkip},
		logger:                   logger,
	}
}

// WithTransmuterStatuses returns the finder set to skip transmuters that the contract reports as paused.
func (c candidateRouteFinder) WithTransmuterStatuses(statuses *domain.TransmuterStatuses) candidateRouteFinder {
	c.transmuterStatuses = statuses
	return c
}

// WithExcludedOutDenoms returns the finder set to return no route in which any hop pays out one of denoms.
func (c candidateRouteFinder) WithExcludedOutDenoms(denoms []string) candidateRouteFinder {
	c.excludedOutDenoms = make(map[string]struct{}, len(denoms))
	for _, denom := range denoms {
		c.excludedOutDenoms[denom] = struct{}{}
	}
	return c
}

// isExcludedOut reports whether no hop may pay out denom.
func (c candidateRouteFinder) isExcludedOut(denom string) bool {
	_, ok := c.excludedOutDenoms[denom]
	return ok
}

// FindCandidateRoutesOutGivenIn implements domain.CandidateRouteSearcher.
func (c candidateRouteFinder) FindCandidateRoutesOutGivenIn(ctx context.Context, tokenIn sdk.Coin, tokenOutDenom string, options domain.CandidateRouteSearchOptions) (ingesttypes.CandidateRoutes, error) {
	// The exact-out search runs from the token out, so the search's token in is what the route pays out.
	paidOut := tokenOutDenom
	if options.ExactOut {
		paidOut = tokenIn.Denom
	}
	if c.isExcludedOut(paidOut) {
		return ingesttypes.CandidateRoutes{}, nil
	}

	routes, queuedPaths, capped, err := c.findCandidateRoutesOutGivenIn(ctx, tokenIn, tokenOutDenom, options, maxCandidateRouteSearchPaths)
	if err != nil {
		return ingesttypes.CandidateRoutes{}, err
	}

	if capped {
		domain.SQSCandidateRouteSearchCappedCounter.Inc()
		c.logger.Debug("candidate route search reached the queued path bound", zap.String("token_in", tokenIn.Denom), zap.String("token_out", tokenOutDenom), zap.Int("queued_paths", queuedPaths), zap.Int("routes", len(routes)))
	}

	return validateAndFilterRoutesOutGivenIn(routes, tokenIn.Denom, c.logger)
}

// findCandidateRoutesOutGivenIn searches for candidate routes, queuing at most maxQueuedPaths paths.
// It returns the routes found, the number of paths queued, and whether a path was left out because of the bound.
// It stops with the context's error once ctx is done, checked every ctxCheckInterval expanded paths.
func (c candidateRouteFinder) findCandidateRoutesOutGivenIn(ctx context.Context, tokenIn sdk.Coin, tokenOutDenom string, options domain.CandidateRouteSearchOptions, maxQueuedPaths int) (_ []candidateRouteWrapper, queuedPaths int, capped bool, _ error) {
	routes := make([]candidateRouteWrapper, 0, options.MaxRoutes)

	visitedPtr, ok := visitedPools.Get().(*[]bool)
	if !ok {
		visited := make([]bool, visitedPoolsSize)
		visitedPtr = &visited
	}
	visited := *visitedPtr
	defer func() {
		clear(visited)
		visitedPools.Put(visitedPtr)
	}()

	// nodes holds the queued paths in the order they were queued, which is the breadth-first
	// order they are expanded in. Expansion starts at the empty path (-1), then visits nodes[0],
	// nodes[1] and so on.
	nodesPtr, ok := searchNodesPool.Get().(*[]candidateRouteNode)
	if !ok {
		nodes := make([]candidateRouteNode, 0, initialSearchNodesCap)
		nodesPtr = &nodes
	}
	nodes := (*nodesPtr)[:0]
	defer func() {
		if cap(nodes) > maxPooledSearchNodesCap {
			return
		}
		clear(nodes)
		*nodesPtr = nodes[:0]
		searchNodesPool.Put(nodesPtr)
	}()

	denomData, err := c.candidateRouteDataHolder.GetDenomData(tokenIn.Denom)
	if err != nil {
		return nil, 0, false, err
	}

	if len(denomData.CanonicalOrderbooks) > 0 {
		canonicalOrderbook, ok := denomData.CanonicalOrderbooks[tokenOutDenom]
		if ok {
			shouldSkipCanonicalOrderbook := c.excludedPools.ShouldSkipPool(canonicalOrderbook)
			// Filter the canonical orderbook pool using the pool filters.
			for _, filter := range options.PoolFiltersAnyOf {
				if filter(canonicalOrderbook) {
					shouldSkipCanonicalOrderbook = true
					break
				}
			}

			if !shouldSkipCanonicalOrderbook {
				// Add the canonical orderbook as a route.
				routes = append(routes, candidateRouteWrapper{
					IsCanonicalOrderboolRoute: true,
					Pools: []candidatePoolWrapper{
						{
							ID:            canonicalOrderbook.ID,
							TokenInDenom:  tokenIn.Denom,
							TokenOutDenom: tokenOutDenom,
							PoolDenoms:    canonicalOrderbook.PoolDenoms,
						},
					},
				})
			}

			visited[canonicalOrderbook.ID] = true
		}
	}

	for currentNode := -1; currentNode < len(nodes) && len(routes) < options.MaxRoutes; currentNode++ {
		if (currentNode+1)%ctxCheckInterval == 0 {
			if err := ctx.Err(); err != nil {
				return nil, 0, false, err
			}
		}

		currentRouteLen := 0
		lastPoolID := uint64(0)
		currenTokenInDenom := tokenIn.Denom
		if currentNode >= 0 {
			lastPool := nodes[currentNode].pool
			currentRouteLen = nodes[currentNode].length
			lastPoolID = lastPool.ID
			currenTokenInDenom = lastPool.TokenOutDenom
		}

		denomData, err := c.candidateRouteDataHolder.GetDenomData(currenTokenInDenom)
		if err != nil {
			return nil, 0, false, err
		}

		if len(denomData.SortedPools) == 0 {
			c.logger.Debug("no pools found for denom in candidate route search", zap.String("denom", currenTokenInDenom))
		}

		for i := 0; i < len(denomData.SortedPools) && len(routes) < options.MaxRoutes; i++ {
			if ok := visited[denomData.SortedPools[i].ID]; ok {
				continue
			}

			pool := (denomData.SortedPools[i])

			// If the pool is excluded by config or the option is configured to skip it,
			// we mark it as visited and continue.
			if c.excludedPools.ShouldSkipPool(pool) || c.transmuterStatuses.IsInactive(pool.ID) || options.ShouldSkipPool(pool) {
				visited[pool.ID] = true
				continue
			}

			// Skip pools with insufficient liquidity, except for transmuter pools
			// Transmuter pools should always be considered regardless of liquidity cap
			// because they provide no-slippage swaps and we want them prioritized
			if pool.GetPoolLiquidityCap() < options.MinPoolLiquidityCap && !pool.IsAlloyTransmuter {
				visited[pool.ID] = true
				// Skip pools that have less liquidity than the minimum required.
				continue
			}

			poolDenoms := pool.PoolDenoms
			hasTokenIn := false
			hasTokenOut := false
			shouldSkipPool := false
			for _, denom := range poolDenoms {
				if denom == currenTokenInDenom {
					hasTokenIn = true
				}
				if denom == tokenOutDenom {
					hasTokenOut = true
				}

				// Avoid going through pools that has the initial token in denom twice.
				if currentRouteLen > 0 && denom == tokenIn.Denom {
					shouldSkipPool = true
					break
				}
			}

			if shouldSkipPool {
				continue
			}

			if !hasTokenIn {
				continue
			}

			// Microptimization for the first pool in the route.
			if currentRouteLen == 0 {
				currentTokenInAmount := pool.Balances.AmountOf(currenTokenInDenom)

				// HACK: alloyed LP share is not contained in balances.
				// TODO: remove the hack and ingest the LP share balance on the Osmosis side.
				// https://linear.app/osmosis/issue/DATA-236/bug-alloyed-lp-share-is-not-present-in-balances
				minFirstPoolAmount := tokenIn.Amount
				// Exact-out: a pool that holds only a split share of the token out can still fill that share.
				if options.ExactOut && options.MaxSplitRoutes > 1 {
					if share := tokenIn.Amount.QuoRaw(int64(options.MaxSplitRoutes)); share.IsPositive() {
						minFirstPoolAmount = share
					}
				}

				// Exact-out searches from the token out, which a transmuter pays out of its balance unless it is the
				// alloyed LP share. Exact-in keeps the bypass for every alloy transmuter, as does a transmuter without alloyed denom data.
				bypassBalanceCheck := pool.IsAlloyTransmuter && (!options.ExactOut || pool.AlloyedDenom == "" || currenTokenInDenom == pool.AlloyedDenom)
				if currentTokenInAmount.LT(minFirstPoolAmount) && !bypassBalanceCheck {
					visited[pool.ID] = true
					// Not enough tokenIn to swap.
					continue
				}
			}

			for _, denom := range poolDenoms {
				if denom == currenTokenInDenom {
					continue
				}
				if hasTokenOut && denom != tokenOutDenom {
					continue
				}
				// A hop pays out the denom it moves to, or in the exact-out search, which runs
				// backwards, the denom it moves from.
				hopOut := denom
				if options.ExactOut {
					hopOut = currenTokenInDenom
				}
				if c.isExcludedOut(hopOut) {
					continue
				}

				if lastPoolID == uint64(0) || lastPoolID != pool.ID {
					nextPool := candidatePoolWrapper{
						ID:            pool.ID,
						TokenInDenom:  currenTokenInDenom,
						TokenOutDenom: denom,
						PoolDenoms:    poolDenoms,
					}

					if currentRouteLen+1 <= options.MaxPoolsPerRoute {
						if hasTokenOut {
							routes = append(routes, candidateRouteWrapper{
								Pools:                     candidateRoutePath(nodes, currentNode, nextPool),
								IsCanonicalOrderboolRoute: false,
							})
							break
						} else if len(nodes) < maxQueuedPaths {
							nodes = append(nodes, candidateRouteNode{pool: nextPool, parent: currentNode, length: currentRouteLen + 1})
						} else {
							capped = true
						}
					}
				}
			}
		}

		for i := currentNode; i >= 0; i = nodes[i].parent {
			visited[nodes[i].pool.ID] = true
		}
	}

	return routes, len(nodes), capped, nil
}

// FindCandidateRoutesInGivenOut implements domain.CandidateRouteSearcher.
func (c candidateRouteFinder) FindCandidateRoutesInGivenOut(ctx context.Context, tokenOut sdk.Coin, tokenInDenom string, options domain.CandidateRouteSearchOptions) (ingesttypes.CandidateRoutes, error) {
	// Fetching the candidate routes as for the exact amount of token in swap method
	// That will be the same as the exact amount out swap method with inverted token denominations
	options.ExactOut = true
	routes, err := c.FindCandidateRoutesOutGivenIn(ctx, tokenOut, tokenInDenom, options)
	if err != nil {
		return ingesttypes.CandidateRoutes{}, err
	}

	// Inverting token denominations for each route to match exact amount out swap method
	for i, v := range routes.Routes {
		for j := range v.Pools {
			routes.Routes[i].Pools[j].TokenInDenom, routes.Routes[i].Pools[j].TokenOutDenom = routes.Routes[i].Pools[j].TokenOutDenom, routes.Routes[i].Pools[j].TokenInDenom
		}
	}

	return routes, nil
}
