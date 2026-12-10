package usecase

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"cosmossdk.io/math"
	wasmtypes "github.com/CosmWasm/wasmd/x/wasm/types"
	cosmwasmdomain "github.com/osmosis-labs/sqs/domain/cosmwasm"
	sqsosmomath "github.com/osmosis-labs/sqs/domain/osmomath"
	"github.com/osmosis-labs/sqs/domain/sync/atomic"
	ingesttypes "github.com/osmosis-labs/sqs/ingest/types"
	"github.com/osmosis-labs/sqs/log"
	"github.com/osmosis-labs/sqs/sqsutil/datafetchers"
	"go.opentelemetry.io/contrib/instrumentation/google.golang.org/grpc/otelgrpc"
	"go.uber.org/zap"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	sdk "github.com/cosmos/cosmos-sdk/types"
	v1beta1 "github.com/osmosis-labs/sqs/pkg/api/v1beta1"
	api "github.com/osmosis-labs/sqs/pkg/api/v1beta1/pools"

	sqspassthroughdomain "github.com/osmosis-labs/osmosis/v32/ingest/types/passthroughdomain"
	"github.com/osmosis-labs/sqs/domain"
	"github.com/osmosis-labs/sqs/domain/mvc"
	routerrepo "github.com/osmosis-labs/sqs/router/repository"
	"github.com/osmosis-labs/sqs/router/usecase/pools"
	"github.com/osmosis-labs/sqs/router/usecase/route"

	"github.com/osmosis-labs/osmosis/osmomath"
	cosmwasmpoolmodel "github.com/osmosis-labs/osmosis/v32/x/cosmwasmpool/model"
	gammtypes "github.com/osmosis-labs/osmosis/v32/x/gamm/types"
	poolmanagertypes "github.com/osmosis-labs/osmosis/v32/x/poolmanager/types"

	errorsmod "cosmossdk.io/errors"
)

type TokenMetadataHolder interface {
	GetMetadataByChainDenom(denom string) (domain.Token, error)
}

type orderBookEntry struct {
	PoolID          uint64
	LiquidityCap    osmomath.Int
	ContractAddress string
}

type poolsUseCase struct {
	pools               *atomic.Map[uint64, ingesttypes.PoolI]
	routerRepository    routerrepo.RouterRepository
	tokenMetadataHolder TokenMetadataHolder

	// canonicalOrderbookMu serialises canonical orderbook updates. They run from both
	// the ingest path (StorePools) and the pool liquidity pricing path
	// (UpdateCanonicalOrderbooks), and an update is a read-compare-write over the two maps below.
	canonicalOrderbookMu                sync.Mutex
	canonicalOrderBookForBaseQuoteDenom sync.Map
	canonicalOrderbookPoolIDs           sync.Map
	// canonicalOrderbookChangedDenoms are the base and quote denoms of pairs whose canonical
	// orderbook changed since they were last taken. Guarded by canonicalOrderbookMu.
	canonicalOrderbookChangedDenoms map[string]struct{}

	// orderbookPools holds every stored orderbook pool, canonical or not, keyed by pool ID
	// (uint64 -> domain.CanonicalOrderBooksResult). Order discovery uses it so that orders on
	// an orderbook that is not canonical for its pair are still found.
	orderbookPools sync.Map

	cosmWasmPoolsParams cosmwasmdomain.CosmWasmPoolsParams

	aprPrefetcher      datafetchers.MapFetcher[uint64, sqspassthroughdomain.PoolAPR]
	poolFeesPrefetcher datafetchers.MapFetcher[uint64, sqspassthroughdomain.PoolFee]

	logger log.Logger
}

var _ mvc.PoolsUsecase = &poolsUseCase{}

const (
	// baseQuoteKeySeparator is the separator used to separate base and quote denom in the key.
	baseQuoteKeySeparator = "~"
)

// NewPoolsUsecase will create a new pools use case object
func NewPoolsUsecase(
	poolsConfig *domain.PoolsConfig,
	chainGRPCGatewayEndpoint string,
	routerRepository routerrepo.RouterRepository,
	scalingFactorGetterCb domain.ScalingFactorGetterCb,
	tokenMetadataHolder TokenMetadataHolder,
	logger log.Logger,
) (*poolsUseCase, error) {
	transmuterCodeIDsMap := make(map[uint64]struct{}, len(poolsConfig.TransmuterCodeIDs))
	for _, codeID := range poolsConfig.TransmuterCodeIDs {
		transmuterCodeIDsMap[codeID] = struct{}{}
	}

	alloyedTransmuterCodeIDsMap := make(map[uint64]struct{}, len(poolsConfig.AlloyedTransmuterCodeIDs))
	for _, codeId := range poolsConfig.AlloyedTransmuterCodeIDs {
		alloyedTransmuterCodeIDsMap[codeId] = struct{}{}
	}

	orderbookCodeIDsMap := make(map[uint64]struct{}, len(poolsConfig.OrderbookCodeIDs))
	for _, codeId := range poolsConfig.OrderbookCodeIDs {
		orderbookCodeIDsMap[codeId] = struct{}{}
	}

	generalizedCosmWasmCodeIDsMap := make(map[uint64]struct{}, len(poolsConfig.GeneralCosmWasmCodeIDs))
	for _, codeID := range poolsConfig.GeneralCosmWasmCodeIDs {
		generalizedCosmWasmCodeIDsMap[codeID] = struct{}{}
	}

	wasmClient, err := initializeWasmClient(chainGRPCGatewayEndpoint)
	if err != nil {
		return nil, err
	}

	return &poolsUseCase{
		pools:               &atomic.Map[uint64, ingesttypes.PoolI]{},
		routerRepository:    routerRepository,
		tokenMetadataHolder: tokenMetadataHolder,

		cosmWasmPoolsParams: cosmwasmdomain.CosmWasmPoolsParams{
			Config: domain.CosmWasmPoolRouterConfig{
				TransmuterCodeIDs:        transmuterCodeIDsMap,
				AlloyedTransmuterCodeIDs: alloyedTransmuterCodeIDsMap,
				OrderbookCodeIDs:         orderbookCodeIDsMap,
				GeneralCosmWasmCodeIDs:   generalizedCosmWasmCodeIDsMap,
				ChainGRPCGatewayEndpoint: chainGRPCGatewayEndpoint,
			},

			WasmClient: wasmClient,

			ScalingFactorGetterCb: scalingFactorGetterCb,
		},

		logger: logger,
	}, nil
}

// GetAllPools returns all pools from the repository.
func (p *poolsUseCase) GetAllPools() (pools []ingesttypes.PoolI, err error) {
	data, err := p.pools.Load()
	if err != nil {
		return nil, fmt.Errorf("failed to load pools: %w", err)
	}

	for _, pool := range data {
		pools = append(pools, pool)
	}

	return pools, nil
}

// GetRoutesFromCandidates implements mvc.PoolsUsecase.
// Each hop's taker fee is looked up by that hop's own directional (token in, token out) pair,
// matching the chain, which charges every hop of a multi-hop swap by its own pair.
// A hop's token in is the previous hop's token out, or tokenInDenom for the first hop.
// The previous hop's token out is used rather than the candidate pool's token in denom
// because cached ranked routes only retain the token out denom of each pool.
func (p *poolsUseCase) GetRoutesFromCandidates(candidateRoutes ingesttypes.CandidateRoutes, tokenInDenom, tokenOutDenom string) ([]route.RouteImpl, error) {
	return p.getRoutesFromCandidates(candidateRoutes, func(candidateRoute ingesttypes.CandidateRoute, hopIndex int) (string, string) {
		hopTokenInDenom := tokenInDenom
		if hopIndex > 0 {
			hopTokenInDenom = candidateRoute.Pools[hopIndex-1].TokenOutDenom
		}
		return hopTokenInDenom, candidateRoute.Pools[hopIndex].TokenOutDenom
	})
}

// GetRoutesFromCandidatesInGivenOut implements mvc.PoolsUsecase.
// In-given-out candidate routes are ordered from the output side, so each hop's taker fee is
// looked up by that hop's own directional (token in, token out) pair.
func (p *poolsUseCase) GetRoutesFromCandidatesInGivenOut(candidateRoutes ingesttypes.CandidateRoutes) ([]route.RouteImpl, error) {
	return p.getRoutesFromCandidates(candidateRoutes, func(candidateRoute ingesttypes.CandidateRoute, hopIndex int) (string, string) {
		candidatePool := candidateRoute.Pools[hopIndex]
		return candidatePool.TokenInDenom, candidatePool.TokenOutDenom
	})
}

// getRoutesFromCandidates converts candidate routes into routes with all pool data.
// takerFeeDenoms returns the (token in, token out) denom pair used to look up the taker fee
// of the hop at hopIndex in candidateRoute.
func (p *poolsUseCase) getRoutesFromCandidates(candidateRoutes ingesttypes.CandidateRoutes, takerFeeDenoms func(candidateRoute ingesttypes.CandidateRoute, hopIndex int) (string, string)) ([]route.RouteImpl, error) {
	// Convert each candidate route into the actual route with all pool data
	routes := make([]route.RouteImpl, 0, len(candidateRoutes.Routes))
	for _, candidateRoute := range candidateRoutes.Routes {
		routablePools := make([]domain.RoutablePool, 0, len(candidateRoute.Pools))

		// We track whether this route contains a generalized cosmwasm pool
		// so that we can exclude it from split quote logic.
		// The reason for this is that making network requests to chain is expensive.
		// As a result, we want to minimize the number of requests we make.
		containsGeneralizedCosmWasmPool := false

		// For fault tolerance, instead of bubbling up the error and skipping an entire
		// request, we should detect the error and skip the route.
		skipErrorRoute := false

		for hopIndex, candidatePool := range candidateRoute.Pools {
			pool, err := p.GetPool(candidatePool.ID)
			if err != nil {
				return nil, err
			}

			// Get taker fee
			takerFeeDenomIn, takerFeeDenomOut := takerFeeDenoms(candidateRoute, hopIndex)
			takerFee, exists := p.routerRepository.GetTakerFee(takerFeeDenomIn, takerFeeDenomOut)
			if !exists {
				takerFee = ingesttypes.DefaultTakerFee
			}

			routablePool, err := pools.NewRoutablePool(pool, candidatePool.TokenInDenom, candidatePool.TokenOutDenom, takerFee, p.cosmWasmPoolsParams)
			if err != nil {
				skipErrorRoute = true
				break
			}

			isGeneralizedCosmWasmPool := routablePool.GetSQSType() == domain.GeneralizedCosmWasm
			if isGeneralizedCosmWasmPool {
				containsGeneralizedCosmWasmPool = true
			}

			// Create routable pool
			routablePools = append(routablePools, routablePool)
		}

		// Skip the route if there was an error
		if skipErrorRoute {
			continue
		}

		routes = append(routes, route.RouteImpl{
			Pools:                      routablePools,
			HasGeneralizedCosmWasmPool: containsGeneralizedCosmWasmPool,
			HasCanonicalOrderbookPool:  candidateRoute.IsCanonicalOrderboolRoute,
		})
	}

	return routes, nil
}

// GetTickModelMap implements mvc.PoolsUsecase.
func (p *poolsUseCase) GetTickModelMap(poolIDs []uint64) (map[uint64]*ingesttypes.TickModel, error) {
	tickModelMap := make(map[uint64]*ingesttypes.TickModel, len(poolIDs))
	for _, poolID := range poolIDs {
		pool, err := p.GetPool(poolID)
		if err != nil {
			return nil, err
		}

		if pool.GetType() != poolmanagertypes.Concentrated {
			return nil, fmt.Errorf("pool with ID %d is not concentrated", poolID)
		}

		poolWrapper, ok := pool.(*ingesttypes.PoolWrapper)
		if !ok {
			return nil, domain.ConcentratedTickModelNotSetError{
				PoolId: poolID,
			}
		}

		tickModel, err := poolWrapper.GetTickModel()
		if err != nil {
			tickModel = nil
		}

		tickModelMap[poolID] = tickModel
	}

	return tickModelMap, nil
}

// GetPool implements mvc.PoolsUsecase.
func (p *poolsUseCase) GetPool(poolID uint64) (ingesttypes.PoolI, error) {
	pool, ok := p.pools.Get(poolID)
	if !ok {
		return nil, domain.PoolNotFoundError{PoolID: poolID}
	}

	return pool, nil
}

// GetPoolSpotPrice implements mvc.PoolsUsecase.
func (p *poolsUseCase) GetPoolSpotPrice(ctx context.Context, poolID uint64, takerFee math.LegacyDec, quoteAsset, baseAsset string) (osmomath.BigDec, error) {
	pool, err := p.GetPool(poolID)
	if err != nil {
		return osmomath.BigDec{}, err
	}

	// Instrument pool with tick model data if concentrated
	if err := p.getTicksAndSetTickModelIfConcentrated(pool); err != nil {
		return osmomath.BigDec{}, err
	}

	// N.B.: Empty string for token in/out denom because it is irrelevant for calculating spot price.
	// It is only relevant in the context of routing
	routablePool, err := pools.NewRoutablePool(pool, "", "", takerFee, p.cosmWasmPoolsParams)
	if err != nil {
		return osmomath.BigDec{}, err
	}

	return routablePool.CalcSpotPrice(ctx, baseAsset, quoteAsset)
}

// IsGeneralCosmWasmCodeID implements mvc.PoolsUsecase.
func (p *poolsUseCase) IsGeneralCosmWasmCodeID(codeId uint64) bool {
	_, isGenneralCosmWasmCodeID := p.cosmWasmPoolsParams.Config.GeneralCosmWasmCodeIDs[codeId]
	return isGenneralCosmWasmCodeID
}

// setTickModelMapIfConcentrated sets tick model for concentrated pools. No-op if pool is not concentrated.
// If the pool is concentrated but the map does not contains the tick model, an error is returned.
// The input pool parameter is mutated.
func setTickModelIfConcentrated(pool ingesttypes.PoolI, tickModelMap map[uint64]*ingesttypes.TickModel) error {
	if pool.GetType() == poolmanagertypes.Concentrated {
		// Get tick model for concentrated pool
		tickModel, ok := tickModelMap[pool.GetId()]
		if !ok {
			return domain.ConcentratedTickModelNotSetError{
				PoolId: pool.GetId(),
			}
		}

		if err := pool.SetTickModel(tickModel); err != nil {
			return err
		}
	}

	return nil
}

// getTicksAndSetTickModelIfConcentrated gets tick model for concentrated pools and sets it if this is a concentrated pool.
// The input pool parameter is mutated.
// No-op if pool is not concentrated.
func (p *poolsUseCase) getTicksAndSetTickModelIfConcentrated(pool ingesttypes.PoolI) error {
	if pool.GetType() == poolmanagertypes.Concentrated {
		// Get tick model for concentrated pools
		tickModelMap, err := p.GetTickModelMap([]uint64{pool.GetId()})
		if err != nil {
			return err
		}

		// Set tick model for concentrated pools
		if err := setTickModelIfConcentrated(pool, tickModelMap); err != nil {
			return err
		}
	}

	return nil
}

// liquidityCapOrZero returns the pool's liquidity capitalization, or zero for a pool that
// has none yet. A nil capitalization cannot be compared.
func liquidityCapOrZero(pool ingesttypes.PoolI) osmomath.Int {
	if liquidityCap := pool.GetLiquidityCap(); !liquidityCap.IsNil() {
		return liquidityCap
	}
	return osmomath.ZeroInt()
}

func uint64Set(ids []uint64) map[uint64]struct{} {
	set := make(map[uint64]struct{}, len(ids))
	for _, id := range ids {
		set[id] = struct{}{}
	}
	return set
}

func filterPoolsInPlace(pools []ingesttypes.PoolI, keep func(ingesttypes.PoolI) bool) []ingesttypes.PoolI {
	n := 0
	for _, pool := range pools {
		if keep(pool) {
			pools[n] = pool
			n++
		}
	}
	clear(pools[n:])
	return pools[:n]
}

// filterPoolsMatching collects pools matching keep into a new slice without modifying pools.
func filterPoolsMatching(pools []ingesttypes.PoolI, keep func(ingesttypes.PoolI) bool) []ingesttypes.PoolI {
	var matched []ingesttypes.PoolI
	for _, pool := range pools {
		if keep(pool) {
			matched = append(matched, pool)
		}
	}
	return matched
}

func paginatePools(pools []ingesttypes.PoolI, p *v1beta1.PaginationRequest) []ingesttypes.PoolI {
	if p == nil {
		return pools
	}
	n := uint64(len(pools))
	if p.Limit == 0 || n == 0 {
		return []ingesttypes.PoolI{}
	}

	var offset uint64
	if p.Strategy == v1beta1.PaginationStrategy_PAGE {
		if p.Page > n/p.Limit {
			return []ingesttypes.PoolI{}
		}
		offset = p.Page * p.Limit
	} else {
		offset = p.Cursor
	}
	if offset >= n {
		return []ingesttypes.PoolI{}
	}

	end := n
	if p.Limit < n-offset {
		end = offset + p.Limit
	}
	return pools[offset:end]
}

// filterExactMatchSearch filters pools by exact match search.
// If the search is a number, it will be matched against the pool ID.
// If the search is a string, it will be matched against the pool denoms.
var filterExactMatchSearch = func(tokenMetadataHolder TokenMetadataHolder, search string) func(pool ingesttypes.PoolI) bool {
	if id, err := strconv.ParseUint(search, 10, 64); err == nil {
		return func(pool ingesttypes.PoolI) bool {
			return pool.GetId() == id
		}
	}

	return func(pool ingesttypes.PoolI) bool {
		sqsModel := pool.GetSQSPoolModel()
		var denoms []string
		if sqsModel.CosmWasmPoolModel != nil {
			denoms = sqsModel.PoolDenoms
		} else {
			denoms = pool.GetUnderlyingPool().GetPoolDenoms(sdk.Context{})
		}

		for _, denom := range denoms {
			token, err := tokenMetadataHolder.GetMetadataByChainDenom(denom)
			if err != nil {
				continue
			}
			if token.HumanDenom == search || token.CoinMinimalDenom == search {
				return true
			}
		}

		return false
	}
}

// filterPartialMatchSearch filters pools by partial match search.
var filterPartialMatchSearch = func(tokenMetadataHolder TokenMetadataHolder, search string) func(pool ingesttypes.PoolI) bool {
	normalizedSearch := strings.ReplaceAll(strings.ToLower(search), " ", "")

	return func(pool ingesttypes.PoolI) bool {
		var denoms []string
		if pool.GetSQSPoolModel().CosmWasmPoolModel != nil {
			denoms = pool.GetPoolDenoms()
		} else {
			denoms = pool.GetUnderlyingPool().GetPoolDenoms(sdk.Context{})
		}

		var nameBuilder strings.Builder
		for _, denom := range denoms {
			token, err := tokenMetadataHolder.GetMetadataByChainDenom(denom)
			if err != nil {
				continue
			}
			if strings.Contains(strings.ToLower(token.Name), normalizedSearch) {
				return true
			}
			if nameBuilder.Len() > 0 {
				nameBuilder.WriteByte('/')
			}
			nameBuilder.WriteString(strings.ToLower(token.HumanDenom))
		}

		return strings.Contains(nameBuilder.String(), normalizedSearch)
	}
}

type mapSnapshotFetcher[K comparable, V any] interface {
	GetSnapshot() (map[K]V, time.Time, bool, error)
}

// incentivesSnapshot holds a per-request read-only view of APR and fee data fetched once per
// GetPools call, avoiding per-pool RLock acquisitions, ErrKeyNotFound fmt.Errorf allocations,
// and shared PoolWrapper mutations on read requests.
type incentivesSnapshot struct {
	aprEnabled       bool
	aprMap           map[uint64]sqspassthroughdomain.PoolAPR
	aprIsStale       bool
	aprIsError       bool
	aprFallback      datafetchers.MapFetcher[uint64, sqspassthroughdomain.PoolAPR]
	aprFallbackCache map[uint64]sqspassthroughdomain.PoolAPRDataStatusWrap
	aprUnavailable   bool

	feesEnabled       bool
	feesMap           map[uint64]sqspassthroughdomain.PoolFee
	feesIsStale       bool
	feesIsError       bool
	feesFallback      datafetchers.MapFetcher[uint64, sqspassthroughdomain.PoolFee]
	feesFallbackCache map[uint64]sqspassthroughdomain.PoolFeesDataStatusWrap
	feesUnavailable   bool

	logger log.Logger
}

func sortNeedsIncentives(sortReq *v1beta1.SortRequest) (needAPR, needFees bool) {
	if sortReq == nil {
		return false, false
	}
	for _, f := range sortReq.Fields {
		switch f.Field {
		case "incentives.aprBreakdown.total.upper":
			needAPR = true
		case "market.feesSpent7dUsd", "market.feesSpent24hUsd", "market.volume7dUsd", "market.volume24hUsd":
			needFees = true
		}
	}
	return needAPR, needFees
}

func (p *poolsUseCase) newIncentivesSnapshot(needAPR, needFees bool) incentivesSnapshot {
	snap := incentivesSnapshot{
		aprEnabled:  needAPR,
		feesEnabled: needFees,
		logger:      p.logger,
	}

	if needAPR {
		if p.aprPrefetcher == nil {
			p.logger.Error("failed to get APR data: aprPrefetcher not set")
			snap.aprUnavailable = true
		} else if sf, ok := p.aprPrefetcher.(mapSnapshotFetcher[uint64, sqspassthroughdomain.PoolAPR]); ok {
			m, _, isStale, err := sf.GetSnapshot()
			snap.aprMap = m
			snap.aprIsStale = isStale
			if err != nil {
				p.logger.Error("failed to get APR data", zap.Error(err))
				snap.aprIsError = true
			}
		} else {
			snap.aprFallback = p.aprPrefetcher
		}
	}

	if needFees {
		if p.poolFeesPrefetcher == nil {
			p.logger.Error("failed to get pool fee data: poolFeesPrefetcher not set")
			snap.feesUnavailable = true
		} else if sf, ok := p.poolFeesPrefetcher.(mapSnapshotFetcher[uint64, sqspassthroughdomain.PoolFee]); ok {
			m, _, isStale, err := sf.GetSnapshot()
			snap.feesMap = m
			snap.feesIsStale = isStale
			if err != nil {
				p.logger.Error("failed to get pool fee data", zap.Error(err))
				snap.feesIsError = true
			}
		} else {
			snap.feesFallback = p.poolFeesPrefetcher
		}
	}

	return snap
}

func (s *incentivesSnapshot) getAPR(pool ingesttypes.PoolI) sqspassthroughdomain.PoolAPRDataStatusWrap {
	if !s.aprEnabled || s.aprUnavailable {
		return pool.GetAPRData()
	}
	poolID := pool.GetId()
	if s.aprFallback != nil {
		if s.aprFallbackCache == nil {
			s.aprFallbackCache = make(map[uint64]sqspassthroughdomain.PoolAPRDataStatusWrap)
		} else if cached, ok := s.aprFallbackCache[poolID]; ok {
			return cached
		}
		data, _, isStale, err := s.aprFallback.GetByKey(poolID)
		isErr := err != nil && !errors.Is(err, datafetchers.ErrKeyNotFound)
		if isErr {
			s.logger.Error("failed to get APR data", zap.Uint64("poolID", poolID), zap.Error(err))
		}
		res := sqspassthroughdomain.PoolAPRDataStatusWrap{
			PoolAPR: data,
			IsStale: isStale,
			IsError: isErr,
		}
		s.aprFallbackCache[poolID] = res
		return res
	}
	var data sqspassthroughdomain.PoolAPR
	if !s.aprIsError && s.aprMap != nil {
		data = s.aprMap[poolID]
	}
	return sqspassthroughdomain.PoolAPRDataStatusWrap{
		PoolAPR: data,
		IsStale: s.aprIsStale,
		IsError: s.aprIsError,
	}
}

func (s *incentivesSnapshot) getFees(pool ingesttypes.PoolI) sqspassthroughdomain.PoolFeesDataStatusWrap {
	if !s.feesEnabled || s.feesUnavailable {
		return pool.GetFeesData()
	}
	poolID := pool.GetId()
	if s.feesFallback != nil {
		if s.feesFallbackCache == nil {
			s.feesFallbackCache = make(map[uint64]sqspassthroughdomain.PoolFeesDataStatusWrap)
		} else if cached, ok := s.feesFallbackCache[poolID]; ok {
			return cached
		}
		data, _, isStale, err := s.feesFallback.GetByKey(poolID)
		isErr := err != nil && !errors.Is(err, datafetchers.ErrKeyNotFound)
		if isErr {
			s.logger.Error("failed to get pool fee data", zap.Uint64("poolID", poolID), zap.Error(err))
		}
		res := sqspassthroughdomain.PoolFeesDataStatusWrap{
			PoolFee: data,
			IsStale: isStale,
			IsError: isErr,
		}
		s.feesFallbackCache[poolID] = res
		return res
	}
	var data sqspassthroughdomain.PoolFee
	if !s.feesIsError && s.feesMap != nil {
		data = s.feesMap[poolID]
	}
	return sqspassthroughdomain.PoolFeesDataStatusWrap{
		PoolFee: data,
		IsStale: s.feesIsStale,
		IsError: s.feesIsError,
	}
}

// poolWithIncentives is a lightweight per-request view that pairs a stored pool with
// request-scoped APR and fees data without mutating the shared PoolWrapper.
type poolWithIncentives struct {
	ingesttypes.PoolI
	aprData  sqspassthroughdomain.PoolAPRDataStatusWrap
	feesData sqspassthroughdomain.PoolFeesDataStatusWrap
}

func (p *poolWithIncentives) Unwrap() ingesttypes.PoolI {
	return p.PoolI
}

func (p *poolWithIncentives) GetAPRData() sqspassthroughdomain.PoolAPRDataStatusWrap {
	return p.aprData
}

func (p *poolWithIncentives) SetAPRData(aprData sqspassthroughdomain.PoolAPRDataStatusWrap) {
	p.aprData = aprData
}

func (p *poolWithIncentives) GetFeesData() sqspassthroughdomain.PoolFeesDataStatusWrap {
	return p.feesData
}

func (p *poolWithIncentives) SetFeesData(feesData sqspassthroughdomain.PoolFeesDataStatusWrap) {
	p.feesData = feesData
}

func (p *poolWithIncentives) Incentive() api.IncentiveType {
	return ingesttypes.IncentiveFromAPR(p.aprData)
}

func (p *poolWithIncentives) GetOrBuildCoreJSON(build func(chainModel poolmanagertypes.PoolI, sqsModel ingesttypes.SQSPool) ([]byte, error)) ([]byte, error) {
	if provider, ok := p.PoolI.(ingesttypes.CoreJSONProvider); ok {
		return provider.GetOrBuildCoreJSON(build)
	}
	return build(p.PoolI.GetUnderlyingPool(), p.PoolI.GetSQSPoolModel())
}

func compareLiquidityCapDesc(a, b ingesttypes.PoolI) int {
	aCap, bCap := a.GetLiquidityCap(), b.GetLiquidityCap()
	if aCap.IsNil() || bCap.IsNil() {
		if aCap.IsNil() == bCap.IsNil() {
			return 0
		}
		if bCap.IsNil() {
			return -1
		}
		return 1
	}
	return bCap.BigIntMut().Cmp(aCap.BigIntMut())
}

func comparePassthroughField(aVal float64, aErr bool, bVal float64, bErr bool, desc bool, a, b ingesttypes.PoolI) int {
	if aErr != bErr {
		if bErr {
			return -1
		}
		return 1
	}
	if !aErr && aVal != bVal {
		if desc {
			return cmp.Compare(bVal, aVal)
		}
		return cmp.Compare(aVal, bVal)
	}
	return compareLiquidityCapDesc(a, b)
}

func buildPoolSortComparator(field string, desc bool, inc *incentivesSnapshot) (func(a, b ingesttypes.PoolI) int, bool) {
	switch field {
	case "id":
		return func(a, b ingesttypes.PoolI) int {
			if desc {
				return cmp.Compare(b.GetId(), a.GetId())
			}
			return cmp.Compare(a.GetId(), b.GetId())
		}, true
	case "totalFiatValueLocked":
		return func(a, b ingesttypes.PoolI) int {
			aCap, bCap := liquidityCapOrZero(a), liquidityCapOrZero(b)
			if desc {
				return bCap.BigIntMut().Cmp(aCap.BigIntMut())
			}
			return aCap.BigIntMut().Cmp(bCap.BigIntMut())
		}, true
	case "market.feesSpent7dUsd":
		return func(a, b ingesttypes.PoolI) int {
			af, bf := inc.getFees(a), inc.getFees(b)
			return comparePassthroughField(af.FeesSpent7d, af.IsError, bf.FeesSpent7d, bf.IsError, desc, a, b)
		}, true
	case "market.feesSpent24hUsd":
		return func(a, b ingesttypes.PoolI) int {
			af, bf := inc.getFees(a), inc.getFees(b)
			return comparePassthroughField(af.FeesSpent24h, af.IsError, bf.FeesSpent24h, bf.IsError, desc, a, b)
		}, true
	case "market.volume7dUsd":
		return func(a, b ingesttypes.PoolI) int {
			af, bf := inc.getFees(a), inc.getFees(b)
			return comparePassthroughField(af.Volume7d, af.IsError, bf.Volume7d, bf.IsError, desc, a, b)
		}, true
	case "market.volume24hUsd":
		return func(a, b ingesttypes.PoolI) int {
			af, bf := inc.getFees(a), inc.getFees(b)
			return comparePassthroughField(af.Volume24h, af.IsError, bf.Volume24h, bf.IsError, desc, a, b)
		}, true
	case "incentives.aprBreakdown.total.upper":
		return func(a, b ingesttypes.PoolI) int {
			aa, ba := inc.getAPR(a), inc.getAPR(b)
			return comparePassthroughField(aa.TotalAPR.Upper, aa.IsError, ba.TotalAPR.Upper, ba.IsError, desc, a, b)
		}, true
	default:
		return nil, false
	}
}

// GetPools implements mvc.PoolsUsecase.
func (p *poolsUseCase) GetPools(opts ...domain.PoolsOption) ([]ingesttypes.PoolI, uint64, error) {
	var options domain.PoolsOptions
	for _, opt := range opts {
		opt(&options)
	}

	f := options.Filter

	// If pool ID filter is empty, return empty result
	if f != nil && f.PoolId != nil && len(f.PoolId) == 0 {
		return nil, 0, nil
	}

	// Fetch pools: whenever PoolId filter is non-empty, look up only those IDs directly instead of
	// copying and scanning the entire pool map.
	var pools []ingesttypes.PoolI
	if f != nil && len(f.PoolId) > 0 {
		pools = make([]ingesttypes.PoolI, 0, len(f.PoolId))
		if len(f.PoolId) == 1 {
			if pool, err := p.GetPool(f.PoolId[0]); err == nil {
				pools = append(pools, pool)
			}
		} else {
			seen := make(map[uint64]struct{}, len(f.PoolId))
			for _, poolID := range f.PoolId {
				if _, dup := seen[poolID]; dup {
					continue
				}
				seen[poolID] = struct{}{}
				if pool, err := p.GetPool(poolID); err == nil {
					pools = append(pools, pool)
				}
			}
		}
		// Fast path when no other filters, sorting, pagination, or incentives are requested.
		if len(f.PoolIdNotIn) == 0 && len(f.Type) == 0 && len(f.Incentive) == 0 &&
			f.MinLiquidityCap == 0 && !f.WithMarketIncentives && len(f.Denom) == 0 &&
			len(f.Search) == 0 && options.Pagination == nil && options.Sort == nil {
			return pools, uint64(len(pools)), nil
		}
	} else {
		poolMap, err := p.pools.Load()
		if err == nil {
			pools = make([]ingesttypes.PoolI, 0, len(poolMap))
			for _, pool := range poolMap {
				pools = append(pools, pool)
			}
		}
	}

	if f != nil {
		if len(f.PoolIdNotIn) > 0 {
			excluded := uint64Set(f.PoolIdNotIn)
			pools = filterPoolsInPlace(pools, func(pool ingesttypes.PoolI) bool {
				_, ok := excluded[pool.GetId()]
				return !ok
			})
		}
		if len(f.Type) > 0 {
			allowedTypes := uint64Set(f.Type)
			pools = filterPoolsInPlace(pools, func(pool ingesttypes.PoolI) bool {
				_, ok := allowedTypes[uint64(pool.GetType())]
				return ok
			})
		}
		if f.MinLiquidityCap > 0 {
			pools = filterPoolsInPlace(pools, func(pool ingesttypes.PoolI) bool {
				// A pool with no capitalization yet counts as zero, and one above the uint64
				// range as the largest value; Uint64 panics on both.
				return sqsosmomath.SafeUint64(pool.GetLiquidityCap()) >= f.MinLiquidityCap
			})
		}
		if len(f.Denom) > 0 {
			lowerDenoms := make([]string, len(f.Denom))
			for i, d := range f.Denom {
				lowerDenoms[i] = strings.ToLower(d)
			}
			pools = filterPoolsInPlace(pools, func(pool ingesttypes.PoolI) bool {
				poolDenoms := pool.GetSQSPoolModel().PoolDenoms
				for _, poolDenom := range poolDenoms {
					token, err := p.tokenMetadataHolder.GetMetadataByChainDenom(poolDenom)
					if err != nil {
						continue
					}
					humanLower := strings.ToLower(token.HumanDenom)
					minLower := strings.ToLower(token.CoinMinimalDenom)
					for _, denom := range lowerDenoms {
						if denom == humanLower || denom == minLower {
							return true
						}
					}
				}
				return false
			})
		}
	}

	attachIncentives := f != nil && f.WithMarketIncentives
	sortNeedsAPR, sortNeedsFees := sortNeedsIncentives(options.Sort)
	needAPR := attachIncentives || (f != nil && len(f.Incentive) > 0) || sortNeedsAPR
	needFees := attachIncentives || sortNeedsFees
	incSnap := p.newIncentivesSnapshot(needAPR, needFees)

	// Filter by pool incentive type using the per-request snapshot without mutating shared pools.
	if f != nil && len(f.Incentive) > 0 {
		pools = filterPoolsInPlace(pools, func(pool ingesttypes.PoolI) bool {
			return slices.Contains(f.Incentive, ingesttypes.IncentiveFromAPR(incSnap.getAPR(pool)))
		})
	}

	if f != nil && len(f.Search) > 0 {
		if exact := filterPoolsMatching(pools, filterExactMatchSearch(p.tokenMetadataHolder, f.Search)); len(exact) > 0 {
			pools = exact
		} else {
			pools = filterPoolsInPlace(pools, filterPartialMatchSearch(p.tokenMetadataHolder, f.Search))
		}
	}

	// Sorting options for pool results using 3-way comparators (single evaluation per pair).
	var comparators []func(ingesttypes.PoolI, ingesttypes.PoolI) int
	if sortReq := options.Sort; sortReq != nil {
		comparators = make([]func(ingesttypes.PoolI, ingesttypes.PoolI) int, 0, len(sortReq.Fields)+1)
		for _, v := range sortReq.Fields {
			if cmpFn, ok := buildPoolSortComparator(v.Field, v.Direction == v1beta1.SortDirection_DESCENDING, &incSnap); ok {
				comparators = append(comparators, cmpFn)
			}
		}
	}
	// Pages are cut from the slice order, which starts as map iteration order and so differs
	// between requests. Pool ID breaks every tie left by the requested sort, so that
	// consecutive pages neither repeat nor skip pools.
	if options.Pagination != nil {
		comparators = append(comparators, func(a, b ingesttypes.PoolI) int {
			return cmp.Compare(a.GetId(), b.GetId())
		})
	}
	if len(comparators) == 1 {
		slices.SortFunc(pools, comparators[0])
	} else if len(comparators) > 1 {
		slices.SortFunc(pools, func(a, b ingesttypes.PoolI) int {
			for _, c := range comparators {
				if d := c(a, b); d != 0 {
					return d
				}
			}
			return 0
		})
	}

	totalCount := uint64(len(pools))
	page := paginatePools(pools, options.Pagination)

	// Attach per-request APR and fee data only to the returned page without mutating stored pools.
	if attachIncentives && (!incSnap.aprUnavailable || !incSnap.feesUnavailable) && len(page) > 0 {
		wrapped := make([]poolWithIncentives, len(page))
		result := make([]ingesttypes.PoolI, len(page))
		for i, pool := range page {
			wrapped[i] = poolWithIncentives{
				PoolI:    pool,
				aprData:  incSnap.getAPR(pool),
				feesData: incSnap.getFees(pool),
			}
			result[i] = &wrapped[i]
		}
		page = result
	}

	return page, totalCount, nil
}

// StorePools implements mvc.PoolsUsecase.
func (p *poolsUseCase) StorePools(pools []ingesttypes.PoolI) error {
	// The pools are stored in one write. The pool map is copied on every write, so storing
	// them one at a time copied the whole map once per pool, on every block.
	poolsByID := make(map[uint64]ingesttypes.PoolI, len(pools))
	for _, pool := range pools {
		// Set liquidity capitalization for the pool to previous value if it is nil or zero.
		// This value will be used for candidate route search and will be recomputed later.
		// The previous value is the one of an earlier entry for the same pool in this call,
		// if any, and of the stored pool otherwise.
		poolID := pool.GetId()
		oldPool, isInBatch := poolsByID[poolID]
		var err error
		if !isInBatch {
			oldPool, err = p.GetPool(poolID)
		}
		if err == nil {
			liquidityCap := pool.GetLiquidityCap()
			if liquidityCap.IsNil() || liquidityCap.Equal(osmomath.ZeroInt()) {
				pool.SetLiquidityCap(oldPool.GetLiquidityCap())
				pool.SetLiquidityCapError(oldPool.GetLiquidityCapError())
			}
		}

		poolsByID[poolID] = pool
	}

	p.pools.Store(poolsByID)

	// The orderbooks are processed once every pool is stored, so that electing a canonical
	// orderbook reads the current state of all of them.
	p.updateCanonicalOrderbooks(pools)
	return nil
}

// UpdateCanonicalOrderbooks implements mvc.PoolHandler.
//
// It runs the canonical orderbook election for the given pools with their current liquidity caps,
// without writing the pool map. A pool that is no longer the stored object for its ID, because a
// later block stored a newer version, is skipped: its capitalization is stale and the newer
// version is elected when it is priced.
func (p *poolsUseCase) UpdateCanonicalOrderbooks(pools []ingesttypes.PoolI) {
	current := make([]ingesttypes.PoolI, 0, len(pools))
	for _, pool := range pools {
		stored, err := p.GetPool(pool.GetId())
		if err != nil || stored != pool {
			continue
		}
		current = append(current, pool)
	}

	p.updateCanonicalOrderbooks(current)
}

// updateCanonicalOrderbooks elects the canonical orderbook for the base and quote denoms of every
// orderbook pool in the given pools, and records the orderbooks.
func (p *poolsUseCase) updateCanonicalOrderbooks(pools []ingesttypes.PoolI) {
	for _, pool := range pools {
		poolID := pool.GetId()

		// If orderbook, update top liquidity pool for base and quote denom if it has higher liquidity capitalization.
		sqsModel := pool.GetSQSPoolModel()
		cosmWasmPoolModel := sqsModel.CosmWasmPoolModel
		if cosmWasmPoolModel != nil && cosmWasmPoolModel.Data.Orderbook != nil && cosmWasmPoolModel.IsOrderbook() {
			baseDenom := cosmWasmPoolModel.Data.Orderbook.BaseDenom
			quoteDenom := cosmWasmPoolModel.Data.Orderbook.QuoteDenom
			poolLiquidityCapitalization := pool.GetLiquidityCap()

			// Get contract address from chain pool
			chainPool := pool.GetUnderlyingPool()
			chainCosmWasmPool, ok := chainPool.(*cosmwasmpoolmodel.CosmWasmPool)
			if !ok || chainCosmWasmPool == nil {
				p.logger.Error("failed to cast chain pool to CosmWasmPool", zap.Uint64("poolID", poolID))
				continue
			}
			contractAddress := chainCosmWasmPool.ContractAddress

			p.orderbookPools.Store(poolID, domain.CanonicalOrderBooksResult{
				Base:            baseDenom,
				Quote:           quoteDenom,
				PoolID:          poolID,
				ContractAddress: contractAddress,
			})

			// Process orderbook pool ID for base and quote denom
			_, err := p.processOrderbookPoolIDForBaseQuote(baseDenom, quoteDenom, poolID, poolLiquidityCapitalization, contractAddress)
			if err != nil {
				p.logger.Error(err.Error())
				// Continue to the next pool
				continue
			}
		}
	}
}

// processOrderbookPoolIDForBaseQuote processes the orderbook pool ID for the base and quote denom and pool liquidity
// capitalization. If the current pool has higher liquidity capitalization than the top liquidity pool, update the top liquidity pool
// for the given base and quote denom.
//
// If the given pool is the current top liquidity pool, its recorded capitalization is updated to the given value, up or down.
// When it goes down, the canonical orderbook is re-elected from the current capitalization of every orderbook for the pair,
// so that a drained canonical orderbook is replaced by a deeper one instead of staying canonical on its peak capitalization.
//
// Returns true if the top liquidity pool is updated, false otherwise.
// Returns an error if the previous top orderbook entry cannot be casted to the right type.
// CONTRACT: the given poolID is an orderbook pool.
func (p *poolsUseCase) processOrderbookPoolIDForBaseQuote(baseDenom, quoteDenom string, poolID uint64, poolLiquidityCapitalization osmomath.Int, contractAddress string) (updatedBool bool, err error) {
	p.canonicalOrderbookMu.Lock()
	defer p.canonicalOrderbookMu.Unlock()

	// A pool that has not been priced yet has no capitalization.
	if poolLiquidityCapitalization.IsNil() {
		poolLiquidityCapitalization = osmomath.ZeroInt()
	}

	// Format base and quote denom key.
	baseQuoteKey := formatBaseQuoteDenom(baseDenom, quoteDenom)

	// Determine there is an existing top liquidity pool for the base and quote denom.
	topLiquidityOrderBook, found := p.canonicalOrderBookForBaseQuoteDenom.Load(baseQuoteKey)
	if found {
		// Cast to orderBookEntry
		topLiquidityOrderBookEntry, ok := topLiquidityOrderBook.(orderBookEntry)
		if !ok {
			err = domain.FailCastCanonicalOrderbookEntryError{
				BaseQuoteKey: baseQuoteKey,
			}
			return false, err
		}

		if topLiquidityOrderBookEntry.PoolID == poolID {
			if poolLiquidityCapitalization.LT(topLiquidityOrderBookEntry.LiquidityCap) {
				// The canonical orderbook lost liquidity: another orderbook for the pair may now be deeper.
				return p.electCanonicalOrderbook(baseQuoteKey, baseDenom, quoteDenom, orderBookEntry{
					PoolID:          poolID,
					LiquidityCap:    poolLiquidityCapitalization,
					ContractAddress: contractAddress,
				}), nil
			}

			// Still the deepest: record its current capitalization.
			p.canonicalOrderBookForBaseQuoteDenom.Store(baseQuoteKey, orderBookEntry{
				PoolID:          poolID,
				LiquidityCap:    poolLiquidityCapitalization,
				ContractAddress: contractAddress,
			})
			return false, nil
		}

		// If the current pool has lower or equak liquidity capitalization than the top liquidity pool
		// continue to the next pool
		if poolLiquidityCapitalization.LTE(topLiquidityOrderBookEntry.LiquidityCap) {
			return false, nil
		}

		// Remove the old pool from the canonical map
		p.canonicalOrderbookPoolIDs.Delete(topLiquidityOrderBookEntry.PoolID)
	}

	// If not found or the current pool has higher liquidity capitalization than the top liquidity pool
	// update the top liquidity pool
	p.canonicalOrderBookForBaseQuoteDenom.Store(baseQuoteKey, orderBookEntry{
		PoolID:          poolID,
		LiquidityCap:    poolLiquidityCapitalization,
		ContractAddress: contractAddress,
	})

	// Store the pool ID in the canonical orderbook pool IDs
	p.canonicalOrderbookPoolIDs.Store(poolID, struct{}{})

	p.markCanonicalOrderbookChanged(baseDenom, quoteDenom)

	return true, nil
}

// markCanonicalOrderbookChanged records that the canonical orderbook of the given pair changed.
// CONTRACT: canonicalOrderbookMu is held.
func (p *poolsUseCase) markCanonicalOrderbookChanged(baseDenom, quoteDenom string) {
	if p.canonicalOrderbookChangedDenoms == nil {
		p.canonicalOrderbookChangedDenoms = map[string]struct{}{}
	}
	p.canonicalOrderbookChangedDenoms[baseDenom] = struct{}{}
	p.canonicalOrderbookChangedDenoms[quoteDenom] = struct{}{}
}

// TakeCanonicalOrderbookChangedDenoms implements mvc.PoolsUsecase.
func (p *poolsUseCase) TakeCanonicalOrderbookChangedDenoms() []string {
	p.canonicalOrderbookMu.Lock()
	defer p.canonicalOrderbookMu.Unlock()

	denoms := slices.Collect(maps.Keys(p.canonicalOrderbookChangedDenoms))
	p.canonicalOrderbookChangedDenoms = nil

	return denoms
}

// electCanonicalOrderbook re-selects the canonical orderbook for the given base and quote denom from the
// current liquidity capitalization of every stored orderbook pool for that pair. The incumbent, with its
// updated capitalization, keeps its place unless another orderbook is strictly deeper; among deeper
// orderbooks with equal capitalization the lowest pool ID wins, for a deterministic result.
// Returns true if the canonical orderbook changed.
// CONTRACT: canonicalOrderbookMu is held.
func (p *poolsUseCase) electCanonicalOrderbook(baseQuoteKey, baseDenom, quoteDenom string, incumbent orderBookEntry) bool {
	best := incumbent

	allPools, err := p.pools.Load()
	if err != nil {
		p.logger.Error("failed to load pools for canonical orderbook election", zap.String("base_quote", baseQuoteKey), zap.Error(err))
	}

	for poolID, pool := range allPools {
		if poolID == incumbent.PoolID {
			continue
		}

		cosmWasmPoolModel := pool.GetSQSPoolModel().CosmWasmPoolModel
		if cosmWasmPoolModel == nil || cosmWasmPoolModel.Data.Orderbook == nil || !cosmWasmPoolModel.IsOrderbook() {
			continue
		}

		orderbookData := cosmWasmPoolModel.Data.Orderbook
		if orderbookData.BaseDenom != baseDenom || orderbookData.QuoteDenom != quoteDenom {
			continue
		}

		liquidityCap := pool.GetLiquidityCap()
		if liquidityCap.IsNil() {
			continue
		}

		if liquidityCap.LT(best.LiquidityCap) {
			continue
		}

		if liquidityCap.Equal(best.LiquidityCap) && (best.PoolID == incumbent.PoolID || poolID > best.PoolID) {
			continue
		}

		chainCosmWasmPool, ok := pool.GetUnderlyingPool().(*cosmwasmpoolmodel.CosmWasmPool)
		if !ok || chainCosmWasmPool == nil {
			continue
		}

		best = orderBookEntry{
			PoolID:          poolID,
			LiquidityCap:    liquidityCap,
			ContractAddress: chainCosmWasmPool.ContractAddress,
		}
	}

	p.canonicalOrderBookForBaseQuoteDenom.Store(baseQuoteKey, best)

	if best.PoolID == incumbent.PoolID {
		return false
	}

	p.canonicalOrderbookPoolIDs.Delete(incumbent.PoolID)
	p.canonicalOrderbookPoolIDs.Store(best.PoolID, struct{}{})

	p.markCanonicalOrderbookChanged(baseDenom, quoteDenom)

	return true
}

// GetCanonicalOrderbookPool implements mvc.PoolsUsecase.
func (p *poolsUseCase) GetCanonicalOrderbookPool(baseDenom, quoteDenom string) (uint64, string, error) {
	baseQuote := formatBaseQuoteDenom(baseDenom, quoteDenom)
	topLiquidityOrderBook, found := p.canonicalOrderBookForBaseQuoteDenom.Load(baseQuote)
	if !found {
		return 0, "", fmt.Errorf("canonical orderbook not found for base %s and quote %s", baseDenom, quoteDenom)
	}

	topLiquidityOrderBookEntry, ok := topLiquidityOrderBook.(orderBookEntry)
	if !ok {
		return 0, "", fmt.Errorf("failed to cast orderbook entry with value %v", topLiquidityOrderBook)
	}

	return topLiquidityOrderBookEntry.PoolID, topLiquidityOrderBookEntry.ContractAddress, nil
}

// GetAllCanonicalOrderbookPoolIDs implements mvc.PoolsUsecase.
func (p *poolsUseCase) GetAllCanonicalOrderbookPoolIDs() ([]domain.CanonicalOrderBooksResult, error) {
	var (
		results []domain.CanonicalOrderBooksResult
		err     error
	)

	p.canonicalOrderBookForBaseQuoteDenom.Range(func(key, value any) bool {
		// Cast key to string
		baseQuoteKey, ok := key.(string)
		if !ok {
			err = domain.FailCastCanonicalOrderbookKeyError{
				BaseQuoteKey: baseQuoteKey,
			}
			return false
		}

		// split base and quote denom
		baseDenom, quoteDenom, ok := strings.Cut(baseQuoteKey, baseQuoteKeySeparator)
		if !ok || strings.Contains(quoteDenom, baseQuoteKeySeparator) {
			err = domain.FailSplitCanonicalOrderBookKeyError{
				BaseQuoteKey: baseQuoteKey,
			}
			return false
		}

		// Cast value to orderBookEntry
		topLiquidityOrderBook, ok := value.(orderBookEntry)
		if !ok {
			err = domain.FailCastCanonicalOrderbookEntryError{
				BaseQuoteKey: baseQuoteKey,
			}
			return false
		}

		results = append(results, domain.CanonicalOrderBooksResult{
			Base:            baseDenom,
			Quote:           quoteDenom,
			PoolID:          topLiquidityOrderBook.PoolID,
			ContractAddress: topLiquidityOrderBook.ContractAddress,
		})

		return true
	})

	// Sort by pool ID for deterministic results
	sort.Slice(results, func(i, j int) bool {
		return results[i].PoolID < results[j].PoolID
	})

	return results, err
}

// GetAllOrderbookPoolIDs implements mvc.PoolsUsecase.
func (p *poolsUseCase) GetAllOrderbookPoolIDs() ([]domain.CanonicalOrderBooksResult, error) {
	var results []domain.CanonicalOrderBooksResult

	p.orderbookPools.Range(func(_, value any) bool {
		if orderbook, ok := value.(domain.CanonicalOrderBooksResult); ok {
			results = append(results, orderbook)
		}
		return true
	})

	// Sort by pool ID for deterministic results
	sort.Slice(results, func(i, j int) bool {
		return results[i].PoolID < results[j].PoolID
	})

	return results, nil
}

// RegisterAPRFetcher registers the APR fetcher for the passthrough use case.
func (p *poolsUseCase) RegisterAPRFetcher(aprFetcher datafetchers.MapFetcher[uint64, sqspassthroughdomain.PoolAPR]) {
	p.aprPrefetcher = aprFetcher
}

// RegisterPoolFeesFetcher registers the pool fees fetcher for the passthrough use case.
func (p *poolsUseCase) RegisterPoolFeesFetcher(poolFeesFetcher datafetchers.MapFetcher[uint64, sqspassthroughdomain.PoolFee]) {
	p.poolFeesPrefetcher = poolFeesFetcher
}

// IsCanonicalOrderbookPool implements mvc.PoolsUsecase.
func (p *poolsUseCase) IsCanonicalOrderbookPool(poolID uint64) bool {
	_, exists := p.canonicalOrderbookPoolIDs.Load(poolID)
	return exists
}

// GetCosmWasmPoolConfig implements mvc.PoolsUsecase.
// SetTransmuterStatuses sets where routable transmuter pools read their paused and corrupted state.
// Must be called before the pool usecase is used.
func (p *poolsUseCase) SetTransmuterStatuses(statuses *domain.TransmuterStatuses) {
	p.cosmWasmPoolsParams.TransmuterStatuses = statuses
}

func (p *poolsUseCase) GetCosmWasmPoolConfig() domain.CosmWasmPoolRouterConfig {
	return p.cosmWasmPoolsParams.Config
}

// CalcExitCFMMPool implements mvc.PoolsUsecase.
func (p *poolsUseCase) CalcExitCFMMPool(poolID uint64, exitingSharesIn osmomath.Int) (sdk.Coins, error) {
	sqsPool, err := p.GetPool(poolID)
	if err != nil {
		return nil, err
	}

	if sqsPool.GetType() != poolmanagertypes.Balancer && sqsPool.GetType() != poolmanagertypes.Stableswap {
		return nil, fmt.Errorf("invalid pool type for pool ID %d, expected CFMM pool", poolID)
	}

	pool, ok := sqsPool.GetUnderlyingPool().(gammtypes.CFMMPoolI)
	if !ok {
		return nil, fmt.Errorf("failed to cast underlying pool to CFMMPoolI for ID: %d", poolID)
	}

	// fine to pass empty context as no data is mutated
	exitFee := pool.GetExitFee(sdk.Context{})

	return calcExitPool(sdk.Context{}, pool, exitingSharesIn, exitFee)
}

// errMsgFormatSharesLargerThanMax is the error message format for when the exiting shares are larger than the max allowed.
const errMsgFormatSharesLargerThanMax = "cannot exit all shares in a pool. Attempted to exit %s shares, max allowed is %s"

// calcExitPool is a helper function to calculate the exit pool.
// It is a direct port of the CalcExitPool function from the Gamm module, using exact
// integer and decimal maths so that amounts above the int64 range are not corrupted.
// @link https://github.com/osmosis-labs/osmosis/blob/fde1776476d9c2f849dcbfb30ca3ec64d0e12863/x/gamm/pool-models/internal/cfmm_common/lp.go#L18
func calcExitPool(ctx sdk.Context, pool gammtypes.CFMMPoolI, exitingSharesIn osmomath.Int, exitFee osmomath.Dec) (sdk.Coins, error) {
	totalShares := pool.GetTotalShares()
	if exitingSharesIn.GTE(totalShares) {
		return sdk.Coins{}, errorsmod.Wrapf(gammtypes.ErrLimitMaxAmount, errMsgFormatSharesLargerThanMax, exitingSharesIn, totalShares.Sub(osmomath.OneInt()))
	}

	// refundedShares = exitingShares * (1 - exit fee)
	// with 0 exit fee optimization
	var refundedShares osmomath.Dec
	if !exitFee.IsZero() {
		refundedShares = osmomath.OneDec().Sub(exitFee).MulInt(exitingSharesIn)
	} else {
		refundedShares = exitingSharesIn.ToLegacyDec()
	}

	shareOutRatio := refundedShares.QuoInt(totalShares)

	// exitedCoins = shareOutRatio * pool liquidity
	poolLiquidity := pool.GetTotalPoolLiquidity(ctx)
	exitedCoins := make(sdk.Coins, 0, len(poolLiquidity))

	for _, asset := range poolLiquidity {
		// round down here, due to not wanting to over-exit
		exitAmt := shareOutRatio.MulInt(asset.Amount).TruncateInt()
		if !exitAmt.IsPositive() {
			continue
		}

		if exitAmt.GTE(asset.Amount) {
			return sdk.Coins{}, errors.New("too many shares out")
		}

		exitedCoins = append(exitedCoins, sdk.Coin{
			Denom:  asset.Denom,
			Amount: exitAmt,
		})
	}

	return exitedCoins, nil
}

// formatBaseQuoteDenom formats the base and quote denom into a single string with a separator.
func formatBaseQuoteDenom(baseDenom, quoteDenom string) string {
	return baseDenom + baseQuoteKeySeparator + quoteDenom
}

// initializeWasmClient initializes the wasm client given the node URI
// Returns error if fails to initialize the client
func initializeWasmClient(grpcGatewayEndpoint string) (wasmtypes.QueryClient, error) {
	grpcClient, err := grpc.NewClient(grpcGatewayEndpoint,
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithStatsHandler(otelgrpc.NewClientHandler()),
	)
	if err != nil {
		return nil, err
	}

	wasmClient := wasmtypes.NewQueryClient(grpcClient)

	return wasmClient, nil
}
