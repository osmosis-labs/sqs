package usecase

import (
	"context"
	"slices"
	"sync"

	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/osmosis-labs/osmosis/osmomath"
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

// Pool IDs are usually small and dense. Track the words touched by this search
// so resetting the bitset only costs as much as the search used.
const visitedPoolsSize = 100_000

type visitedPoolSet struct {
	words    [(visitedPoolsSize + 63) / 64]uint64
	touched  []uint16
	overflow map[uint64]struct{}
}

func (v *visitedPoolSet) contains(id uint64) bool {
	if id >= visitedPoolsSize {
		_, ok := v.overflow[id]
		return ok
	}
	return v.words[id/64]&(1<<(id%64)) != 0
}

func (v *visitedPoolSet) mark(id uint64) {
	if id >= visitedPoolsSize {
		if v.overflow == nil {
			v.overflow = make(map[uint64]struct{})
		}
		v.overflow[id] = struct{}{}
		return
	}
	word := id / 64
	if v.words[word] == 0 {
		v.touched = append(v.touched, uint16(word))
	}
	v.words[word] |= 1 << (id % 64)
}

func (v *visitedPoolSet) release() {
	for _, word := range v.touched {
		v.words[word] = 0
	}
	v.touched = v.touched[:0]
	v.overflow = nil
	visitedPools.Put(v)
}

var visitedPools = sync.Pool{New: func() any { return &visitedPoolSet{} }}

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
	logger             log.Logger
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

// FindCandidateRoutesOutGivenIn implements domain.CandidateRouteSearcher.
func (c candidateRouteFinder) FindCandidateRoutesOutGivenIn(ctx context.Context, tokenIn sdk.Coin, tokenOutDenom string, options domain.CandidateRouteSearchOptions) (ingesttypes.CandidateRoutes, error) {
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

func (c candidateRouteFinder) eligible(pool domain.CandidatePoolWrapper, options domain.CandidateRouteSearchOptions) bool {
	return !c.excludedPools.ShouldSkipPool(pool) && !c.transmuterStatuses.IsInactive(pool.ID) &&
		!options.ShouldSkipPool(pool) && (pool.IsAlloyTransmuter || pool.GetPoolLiquidityCap() >= options.MinPoolLiquidityCap)
}

// Pool balances are small and need not be sorted. The search denom is already known.
func poolBalance(balances sdk.Coins, denom string) osmomath.Int {
	for _, coin := range balances {
		if coin.Denom == denom {
			return coin.Amount
		}
	}
	return osmomath.ZeroInt()
}

// targetHops is built only for searches that reach the last two hops.
// predecessors counts queued prefixes by the denom entering the final pool.
type targetHops struct {
	predecessors map[string]int
	finishing    [2]map[string]poolIndices
	indices      []int
}

// Tie indices to the published pool list. Ingest can replace a denom's
// data between expansions, in which case its old indices no longer apply.
type poolIndices struct {
	data    *domain.CandidateRouteDenomData
	indices []int
}

var targetHopsPool = sync.Pool{New: func() any {
	return &targetHops{predecessors: make(map[string]int), finishing: [2]map[string]poolIndices{{}, {}}}
}}

func (h *targetHops) release() {
	// Do not retain unusually large graphs or references to published data.
	if len(h.predecessors) > 1024 || len(h.finishing[0])+len(h.finishing[1]) > 1024 || cap(h.indices) > maxPooledSearchNodesCap {
		return
	}
	clear(h.predecessors)
	for _, cache := range h.finishing {
		clear(cache)
	}
	h.indices = h.indices[:0]
	targetHopsPool.Put(h)
}

func (c candidateRouteFinder) targetHops(pools []domain.CandidatePoolWrapper, options domain.CandidateRouteSearchOptions) *targetHops {
	h := targetHopsPool.Get().(*targetHops)
	for i := range pools {
		if !c.eligible(pools[i], options) {
			continue
		}
		for _, denom := range pools[i].PoolDenoms {
			h.predecessors[denom] = 0
		}
	}
	return h
}

// A popular intermediate denom may be reached by thousands of paths.
// Keep the forward pool order and apply visited checks separately per path.
func (h *targetHops) finishingPools(denom, target string, remaining int, data *domain.CandidateRouteDenomData) []int {
	cache := h.finishing[remaining-1]
	if entry := cache[denom]; entry.data == data {
		return entry.indices
	}
	start := len(h.indices)
	for i, pool := range data.SortedPools {
		if slices.Contains(pool.PoolDenoms, target) {
			h.indices = append(h.indices, i)
			continue
		}
		if remaining == 2 {
			for _, out := range pool.PoolDenoms {
				if _, ok := h.predecessors[out]; ok && out != denom {
					h.indices = append(h.indices, i)
					break
				}
			}
		}
	}
	indices := h.indices[start:]
	cache[denom] = poolIndices{data: data, indices: indices}
	return indices
}

// findCandidateRoutesOutGivenIn searches for candidate routes, queuing at most maxQueuedPaths paths.
// It returns the routes found, the number of paths queued, and whether a path was left out because of the bound.
// It stops with the context's error once ctx is done, checked every ctxCheckInterval expanded paths.
func (c candidateRouteFinder) findCandidateRoutesOutGivenIn(ctx context.Context, tokenIn sdk.Coin, tokenOutDenom string, options domain.CandidateRouteSearchOptions, maxQueuedPaths int) (_ []candidateRouteWrapper, queuedPaths int, capped bool, _ error) {
	if err := ctx.Err(); err != nil {
		return nil, 0, false, err
	}
	denomData, err := c.candidateRouteDataHolder.GetDenomData(tokenIn.Denom)
	if err != nil {
		return nil, 0, false, err
	}
	target, err := c.candidateRouteDataHolder.GetDenomData(tokenOutDenom)
	if err != nil {
		return nil, 0, false, err
	}

	routes := make([]candidateRouteWrapper, 0, options.MaxRoutes)
	canonical, hasCanonical := denomData.CanonicalOrderbooks[tokenOutDenom]
	// Direct canonical orderbooks bypass the liquidity floor.
	if hasCanonical && !c.excludedPools.ShouldSkipPool(canonical) && !c.transmuterStatuses.IsInactive(canonical.ID) && !options.ShouldSkipPool(canonical) {
		routes = append(routes, candidateRouteWrapper{
			IsCanonicalOrderboolRoute: true,
			Pools: []candidatePoolWrapper{{
				ID:            canonical.ID,
				TokenInDenom:  tokenIn.Denom,
				TokenOutDenom: tokenOutDenom,
				PoolDenoms:    canonical.PoolDenoms,
			}},
		})
	}
	// Stop at the first eligible pool. Most liquid pairs finish before the
	// penultimate hop and never need the complete set of predecessors.
	targetPools := target.SortedPools
	for len(targetPools) > 0 && !c.eligible(targetPools[0], options) {
		targetPools = targetPools[1:]
	}
	if len(targetPools) == 0 || len(routes) >= options.MaxRoutes || options.MaxPoolsPerRoute < 1 {
		return routes, 0, false, nil
	}
	var hops *targetHops

	visited := visitedPools.Get().(*visitedPoolSet)
	defer visited.release()
	if hasCanonical {
		visited.mark(canonical.ID)
	}

	minFirstPoolAmount := tokenIn.Amount
	if options.ExactOut && options.MaxSplitRoutes > 1 {
		if share := tokenIn.Amount.QuoRaw(int64(options.MaxSplitRoutes)); share.IsPositive() {
			minFirstPoolAmount = share
		}
	}

	// nodes holds the queued paths in the order they were queued, which is the breadth-first
	// order they are expanded in. Expansion starts at the empty path (-1), then visits nodes[0],
	// nodes[1] and so on.
	nodesPtr := searchNodesPool.Get().(*[]candidateRouteNode)
	nodes := (*nodesPtr)[:0]
	defer func() {
		if cap(nodes) > maxPooledSearchNodesCap {
			return
		}
		clear(nodes)
		*nodesPtr = nodes[:0]
		searchNodesPool.Put(nodesPtr)
	}()

	for currentNode := -1; currentNode < len(nodes) && len(routes) < options.MaxRoutes; currentNode++ {
		if currentNode >= 0 && (currentNode+1)%ctxCheckInterval == 0 {
			if err := ctx.Err(); err != nil {
				return nil, 0, false, err
			}
		}

		currentRouteLen := 0
		lastPoolID := uint64(0)
		currentTokenInDenom := tokenIn.Denom
		if currentNode >= 0 {
			lastPool := nodes[currentNode].pool
			currentRouteLen = nodes[currentNode].length
			lastPoolID = lastPool.ID
			currentTokenInDenom = lastPool.TokenOutDenom
			denomData, err = c.candidateRouteDataHolder.GetDenomData(currentTokenInDenom)
			if err != nil {
				return nil, 0, false, err
			}
		}

		if len(denomData.SortedPools) == 0 {
			c.logger.Debug("no pools found for denom in candidate route search", zap.String("denom", currentTokenInDenom))
		}

		remaining := options.MaxPoolsPerRoute - currentRouteLen
		if remaining == 2 && hops == nil {
			hops = c.targetHops(targetPools, options)
			defer hops.release()
		}
		pools := denomData.SortedPools
		var indices []int
		count := len(pools)
		// Small lists are cheaper to walk directly. Avoid building an index for
		// the first hop, whose input denom is expanded only once.
		if currentNode >= 0 && remaining <= 2 && count >= 32 {
			indices = hops.finishingPools(currentTokenInDenom, tokenOutDenom, remaining, denomData)
			count = len(indices)
		}
		for i := 0; i < count && len(routes) < options.MaxRoutes; i++ {
			idx := i
			if indices != nil {
				idx = indices[i]
			}
			pool := &pools[idx]
			if visited.contains(pool.ID) {
				continue
			}
			if !c.eligible(*pool, options) {
				visited.mark(pool.ID)
				continue
			}

			poolDenoms := pool.PoolDenoms
			hasTokenIn := false
			hasTokenOut := false
			shouldSkipPool := false
			for _, denom := range poolDenoms {
				if denom == currentTokenInDenom {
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

			if shouldSkipPool || !hasTokenIn || (lastPoolID != 0 && lastPoolID == pool.ID) {
				continue
			}

			if currentRouteLen == 0 {
				// Exact-out searches from the token out, which a transmuter pays out of its balance unless it is the
				// alloyed LP share. Exact-in keeps the bypass for every alloy transmuter, as does a transmuter without alloyed denom data.
				bypassBalanceCheck := pool.IsAlloyTransmuter && (!options.ExactOut || pool.AlloyedDenom == "" || currentTokenInDenom == pool.AlloyedDenom)
				if !bypassBalanceCheck && poolBalance(pool.Balances, currentTokenInDenom).LT(minFirstPoolAmount) {
					visited.mark(pool.ID)
					// Not enough tokenIn to swap.
					continue
				}
			}

			nextLen := currentRouteLen + 1
			if hasTokenOut {
				if currentTokenInDenom != tokenOutDenom {
					next := candidatePoolWrapper{ID: pool.ID, TokenInDenom: currentTokenInDenom, TokenOutDenom: tokenOutDenom, PoolDenoms: poolDenoms}
					routes = append(routes, candidateRouteWrapper{Pools: candidateRoutePath(nodes, currentNode, next)})
				}
				continue
			}
			if remaining == 1 {
				continue
			}
			lastHop := remaining == 2
			for _, denom := range poolDenoms {
				if denom == currentTokenInDenom {
					continue
				}
				if lastHop {
					// Every prefix ending in this denom has the same final
					// pools: queued pools never contain the target. If one prefix
					// can finish, MaxRoutes of them suffice, in original BFS order.
					queued, ok := hops.predecessors[denom]
					if !ok || queued >= options.MaxRoutes {
						continue
					}
					hops.predecessors[denom] = queued + 1
				}
				if len(nodes) >= maxQueuedPaths {
					capped = true
					continue
				}
				next := candidatePoolWrapper{ID: pool.ID, TokenInDenom: currentTokenInDenom, TokenOutDenom: denom, PoolDenoms: poolDenoms}
				nodes = append(nodes, candidateRouteNode{pool: next, parent: currentNode, length: nextLen})
			}
		}

		for i := currentNode; i >= 0; i = nodes[i].parent {
			visited.mark(nodes[i].pool.ID)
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
