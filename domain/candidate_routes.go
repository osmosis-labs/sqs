package domain

import (
	"context"

	"github.com/osmosis-labs/sqs/domain/osmomath"
	sqsatomic "github.com/osmosis-labs/sqs/domain/sync/atomic"
	ingesttypes "github.com/osmosis-labs/sqs/ingest/types"

	osmoingesttypes "github.com/osmosis-labs/osmosis/v33/ingest/types"

	sdk "github.com/cosmos/cosmos-sdk/types"
)

// CandidateRoutePoolFiltrerCb defines a candidate route pool filter
// that takes in a pool and returns true if the pool should be skipped.
type CandidateRoutePoolFiltrerCb func(CandidatePoolWrapper) bool

// CandidateRouteSearchOptions represents the options for finding candidate routes.
type CandidateRouteSearchOptions struct {
	// MaxRoutes is the maximum number of routes to find.
	MaxRoutes int
	// MaxPoolsPerRoute is the maximum number of pools to consider for each route.
	MaxPoolsPerRoute int
	// MinPoolLiquidityCap is the minimum liquidity cap for a pool to be considered.
	MinPoolLiquidityCap uint64
	// DisableCache specifies if route cache should be disbled.
	// If true, the candidate route cache is neither read nor written to.
	DisableCache bool

	// PoolFiltersAnyOf are the callbacks that take in a pool, returning
	// true if the candidate route algorithm should ignore a pool matching a certain condition.
	// If at least one of the callbacks in-slice returns true, the ShouldSkipPool function will
	// also return true.
	PoolFiltersAnyOf []CandidateRoutePoolFiltrerCb

	// ExactOut is set by the exact-out search. The search runs from the token out, so the first pool must hold
	// the token out, and that balance is checked for alloy transmuters too, except for the alloyed LP share
	// that a transmuter mints.
	ExactOut bool
	// MaxSplitRoutes is read by the exact-out search only. When it is above one, a first pool needs to hold only
	// an even split share (1/MaxSplitRoutes) of the token out, so that pools that fill part of the amount can
	// take part in a split.
	MaxSplitRoutes int
}

// ShouldSkipPool returns true if the candidate route algorithm should skip
// a given pool by matching at least one of the pool filters
func (c CandidateRouteSearchOptions) ShouldSkipPool(pool CandidatePoolWrapper) bool {
	for _, filter := range c.PoolFiltersAnyOf {
		if filter(pool) {
			return true
		}
	}
	return false
}

// CandidateRoutePoolIDFilterOptionCb encapsulates the pool IDs that should be skipped by the candidate route
// algorithm, exposing an API to determine whether the given pool mathes any of the pool IDs that
// should be skipped.
type CandidateRoutePoolIDFilterOptionCb struct {
	PoolIDsToSkip map[uint64]struct{}
}

// ShouldSkipPool returns true of the given pool has ID that is present in c.PoolIDsToSkip
func (c CandidateRoutePoolIDFilterOptionCb) ShouldSkipPool(pool CandidatePoolWrapper) bool {
	poolID := pool.ID
	_, ok := c.PoolIDsToSkip[poolID]
	return ok
}

// ShouldSkipOrderbookPool skips orderbook pools
// by returning true if pool.SQSModel.CosmWasmPoolModel is not nil
// and pool.SQSModel.CosmWasmPoolModel.IsOrderbook() returns true.
var (
	ShouldSkipOrderbookPool CandidateRoutePoolFiltrerCb = func(pool CandidatePoolWrapper) bool {
		return pool.IsOrderbook
	}
)

// CandidateRouteSearcher is the interface for finding candidate routes.
type CandidateRouteSearcher interface {
	// FindCandidateRoutesOutGivenIn finds candidate routes for a given tokenIn and tokenOutDenom
	// using the given options.
	// Returns the candidate routes and an error if any.
	FindCandidateRoutesOutGivenIn(ctx context.Context, tokenIn sdk.Coin, tokenOutDenom string, options CandidateRouteSearchOptions) (ingesttypes.CandidateRoutes, error)

	// FindCandidateRoutesInGivenOut finds candidate routes for a given tokenOut and tokenInDenom
	// using the given options.
	// Returns the candidate routes and an error if any.
	FindCandidateRoutesInGivenOut(ctx context.Context, tokenOut sdk.Coin, tokenInDenom string, options CandidateRouteSearchOptions) (ingesttypes.CandidateRoutes, error)
}

// CandidateRouteDenomData represents data structure that contains pool data
// required for the candidate route algorithm.
type CandidatePoolWrapper struct {
	ID                uint64
	PoolDenoms        []string
	PoolLiquidityCap  *sqsatomic.Uint64 // Note: the value is truncated if it is larger than uint64
	Balances          sdk.Coins
	IsAlloyTransmuter bool
	// AlloyedDenom is the alloyed LP share denom of an alloy transmuter, empty for any other pool.
	AlloyedDenom string
	IsOrderbook  bool
}

func NewCandidatePoolWrapper(id uint64, p osmoingesttypes.SQSPool) CandidatePoolWrapper {
	alloyedDenom := ""
	if p.CosmWasmPoolModel != nil && p.CosmWasmPoolModel.IsAlloyTransmuter() && p.CosmWasmPoolModel.Data.AlloyTransmuter != nil {
		alloyedDenom = p.CosmWasmPoolModel.Data.AlloyTransmuter.AlloyedDenom
	}
	return CandidatePoolWrapper{
		AlloyedDenom:      alloyedDenom,
		ID:                id,
		PoolDenoms:        p.PoolDenoms,
		PoolLiquidityCap:  sqsatomic.NewUint64(osmomath.SafeUint64(p.PoolLiquidityCap)),
		Balances:          p.Balances,
		IsAlloyTransmuter: p.CosmWasmPoolModel != nil && p.CosmWasmPoolModel.IsAlloyTransmuter(),
		IsOrderbook:       p.CosmWasmPoolModel != nil && p.CosmWasmPoolModel.IsOrderbook(),
	}
}

func (c CandidatePoolWrapper) SetPoolLiquidityCap(liquidityCap uint64) {
	c.PoolLiquidityCap.Store(liquidityCap)
}

func (c CandidatePoolWrapper) GetPoolLiquidityCap() uint64 {
	return c.PoolLiquidityCap.Load()
}

type CandidateRouteDenomData struct {
	// SortedPools is the sorted list of pools for the denom.
	SortedPools []CandidatePoolWrapper
	// CanonicalOrderbooks is the map of canonical orderbooks keyed by the pair token.
	// For example if this is candidate route denom data for OSMO and there is a canonical orderbook with ID 23
	// for ATOM/OSMO, we would have an entry from ATOM to 23 in this map.
	CanonicalOrderbooks map[string]CandidatePoolWrapper
}

// CandidateRouteGraph pairs the published forward lists with their reverse
// index. Incoming[out][in] holds indices in Denoms[in].SortedPools, in order.
// A pool need not appear on both denoms' lists.
type CandidateRouteGraph struct {
	Denoms   map[string]*CandidateRouteDenomData
	Incoming map[string]map[string][]int
}
