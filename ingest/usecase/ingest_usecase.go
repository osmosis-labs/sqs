package usecase

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"maps"
	"runtime"
	"runtime/debug"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cosmos/cosmos-sdk/codec"
	"go.opentelemetry.io/otel"
	"go.uber.org/zap"

	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/osmosis-labs/osmosis/osmomath"
	ingesttypes "github.com/osmosis-labs/osmosis/v32/ingest/types"
	poolmanagertypes "github.com/osmosis-labs/osmosis/v32/x/poolmanager/types"
	"github.com/osmosis-labs/sqs/domain"
	"github.com/osmosis-labs/sqs/domain/mvc"
	sqsosmomath "github.com/osmosis-labs/sqs/domain/osmomath"
	"github.com/osmosis-labs/sqs/domain/recovery"
	sqsingesttypes "github.com/osmosis-labs/sqs/ingest/types"
	"github.com/osmosis-labs/sqs/log"
	"github.com/osmosis-labs/sqs/router/usecase/routertesting/parsing"

	"github.com/osmosis-labs/osmosis/v32/ingest/types/proto/types"
)

type ingestUseCase struct {
	codec codec.Codec

	poolsUseCase         mvc.PoolsUsecase
	routerUsecase        mvc.RouterUsecase
	pricingRouterUsecase mvc.RouterUsecase
	tokensUsecase        mvc.TokensUsecase
	chainInfoUseCase     mvc.ChainInfoUsecase
	orderBookUseCase     mvc.OrderBookUsecase

	// denomLiquidityMap is replaced (never mutated in place) on every block so that
	// async consumers holding a previous version can read it without synchronization.
	denomLiquidityMap   domain.DenomPoolLiquidityMap
	denomLiquidityMapMu sync.RWMutex

	// lastProcessedHeight is the height of the most recently processed block.
	lastProcessedHeight atomic.Uint64

	// Worker that computes prices for all tokens with the default quote.
	defaultQuotePriceUpdateWorker domain.PricingWorker

	// Worker that computes candidate routes for all tokens.
	candidateRouteSearchWorker domain.CandidateRouteSearchDataWorker

	// endBlockProcessPlugins are the plugins to execute at the end of the block.
	endBlockProcessPlugins []domain.EndBlockProcessPlugin

	// orderbookTickLoadSem bounds the concurrent orderbook tick loads (see startOrderbookTickLoad).
	orderbookTickLoadSem chan struct{}
	// orderbookTickLoads tracks the tick loads per orderbook pool ID.
	orderbookTickLoads map[uint64]orderbookTickLoad
	// orderbookTickLoadsPending is the number of tick loads queued or running, across all pools.
	orderbookTickLoadsPending int
	orderbookTickLoadsMu      sync.Mutex

	// transmuterStatusTracker keeps the paused and corrupted state of transmuters current. May be nil.
	transmuterStatusTracker TransmuterStatusTracker

	// The first height observed after start-up
	// See firstBlockPoolCountThreshold for details.
	firstHeightAfterStartUp atomic.Uint64
	// refusedPartialFirstBlock is set once a first block without all pools was refused.
	refusedPartialFirstBlock atomic.Bool
	// Wait group to wait for the first block to be processed.
	//
	firstBlockWg sync.WaitGroup

	logger log.Logger
}

type poolResult struct {
	pool sqsingesttypes.PoolI
	err  error
}

const (
	// The threshold for the number of pools in the first block
	// where we ingest all pools to be ingested.
	// The number is chosen to also be compatible with testnet where
	// the number of pools is 500.
	// In the future, it migth eb beneficial to remove this opinionated mechanism.
	// Today, having a clear way to identify first block
	//  is useful for debugging performance issues when processing it.
	// Note that the first block might arrive later than subsequent due to network or
	// data parsing delays.
	firstBlockPoolCountThreshold = 499

	tracerName = "sqs-ingest-usecase"
)

var tracer = otel.Tracer(tracerName)

var _ mvc.IngestUsecase = &ingestUseCase{}

// TransmuterStatusTracker reads the paused and corrupted state of transmuter pools without blocking the caller.
type TransmuterStatusTracker interface {
	// Observe refreshes the status of the pool if it is a transmuter.
	Observe(ctx context.Context, height uint64, pool sqsingesttypes.PoolI)
	// Maintain starts the retries and periodic refreshes that are due at the height.
	Maintain(ctx context.Context, height uint64)
}

// NewIngestUsecase will create a new pools use case object
func NewIngestUsecase(poolsUseCase mvc.PoolsUsecase, routerUseCase mvc.RouterUsecase, pricingRouterUsecase mvc.RouterUsecase, tokensUseCase mvc.TokensUsecase, chainInfoUseCase mvc.ChainInfoUsecase, codec codec.Codec, quotePriceUpdateWorker domain.PricingWorker, candidateRouteSearchWorker domain.CandidateRouteSearchDataWorker, orderBookUseCase mvc.OrderBookUsecase, transmuterStatusTracker TransmuterStatusTracker, logger log.Logger) (mvc.IngestUsecase, error) {
	return &ingestUseCase{
		transmuterStatusTracker: transmuterStatusTracker,

		codec: codec,

		chainInfoUseCase:     chainInfoUseCase,
		routerUsecase:        routerUseCase,
		pricingRouterUsecase: pricingRouterUsecase,
		tokensUsecase:        tokensUseCase,
		poolsUseCase:         poolsUseCase,

		denomLiquidityMap: make(domain.DenomPoolLiquidityMap),

		logger: logger,

		defaultQuotePriceUpdateWorker: quotePriceUpdateWorker,

		orderBookUseCase: orderBookUseCase,

		orderbookTickLoadSem: make(chan struct{}, orderbookTickLoadConcurrency),
		orderbookTickLoads:   make(map[uint64]orderbookTickLoad),

		candidateRouteSearchWorker: candidateRouteSearchWorker,

		firstHeightAfterStartUp: atomic.Uint64{},
	}, nil
}

func (p *ingestUseCase) ProcessBlockData(ctx context.Context, height uint64, takerFeesMap ingesttypes.TakerFeeMap, poolData []*types.PoolData) (err error) {
	ctx, span := tracer.Start(ctx, "ingestUseCase.ProcessBlockData")
	defer span.End()

	// Blocks carry deltas, so applying an older block after a newer one would
	// regress pool state. Returning an error triggers the node's full re-ingest fallback.
	if lastHeight := p.lastProcessedHeight.Load(); height < lastHeight {
		return fmt.Errorf("received block height %d lower than last processed height %d", height, lastHeight)
	}
	// firstBlockPending is true from the moment this call marks its block as the first one
	// until the first block branch below takes over signalling its completion.
	firstBlockPending := false
	defer func() {
		if err == nil {
			p.lastProcessedHeight.Store(height)
			return
		}

		if firstBlockPending {
			// The first block failed before reaching the first block branch. Forget it and
			// release the wait group: otherwise every later block would wait forever for a
			// first block that never completes. The next block carrying all pools, which the
			// node sends after an error, is then treated as the first one.
			p.firstHeightAfterStartUp.Store(0)
			p.firstBlockWg.Done()
		}
	}()

	// The node sends all pools only on its own start-up and after a block that SQS failed.
	// If SQS restarts between two blocks, the node does not notice, and SQS would get only the
	// pools that changed since: every other pool would be missing until it changes, and the
	// pricing of the first block would never run. So a first block that does not carry all pools
	// is refused once, which makes the node send all of them with the next block. It is refused
	// only once, so a chain with fewer pools than the threshold still starts.
	if p.firstHeightAfterStartUp.Load() == 0 && len(poolData) <= firstBlockPoolCountThreshold && p.lastProcessedHeight.Load() == 0 && p.refusedPartialFirstBlock.CompareAndSwap(false, true) {
		p.logger.Info("refusing a partial first block to make the node send all pools", zap.Uint64("height", height), zap.Int("num_pools", len(poolData)))
		return fmt.Errorf("block %d is the first after start-up but carries %d pools, not all of them: waiting for the node to send all pools", height, len(poolData))
	}

	if p.firstHeightAfterStartUp.Load() == 0 && len(poolData) > firstBlockPoolCountThreshold {
		p.logger.Info("setting first block height", zap.Uint64("height", height))
		p.firstHeightAfterStartUp.Store(height)
		p.firstBlockWg.Add(1)
		firstBlockPending = true
	}

	p.logger.Info("starting block processing", zap.Uint64("height", height))

	startProcessingTime := time.Now()

	p.routerUsecase.SetTakerFees(takerFeesMap)

	// Parse the pools
	pools, uniqueBlockPoolMetadata, err := p.parsePoolData(ctx, height, poolData)
	if err != nil {
		return err
	}

	// Store the pools
	if err := p.poolsUseCase.StorePools(pools); err != nil {
		return err
	}

	// Reload orderbooks whose ticks failed to load in an earlier block.
	p.retryOrderbooksWithoutTicks(ctx, height)

	// Retry and periodically refresh transmuter statuses, in the background.
	if p.transmuterStatusTracker != nil {
		p.transmuterStatusTracker.Maintain(ctx, height)
	}

	// A canonical orderbook change affects the candidate routes of both denoms of its pair,
	// even when only one of them is in this block's balances. This also picks up changes made
	// by the previous block's asynchronous liquidity repricing.
	for _, denom := range p.poolsUseCase.TakeCanonicalOrderbookChangedDenoms() {
		uniqueBlockPoolMetadata.UpdatedDenoms[denom] = struct{}{}
	}

	// If an error occurs, we should return it and not proceed with the next steps.
	// The pricing relies on the search data. As a result, by returnining an error we trigger a fallback mechanism
	// Note that compute search data is always synchronous because it is needed for all subsequent pre-computations within a block.
	// Its latency is estimated to be negligile. As a result, it is not a concern.
	if err := p.candidateRouteSearchWorker.ComputeSearchDataSync(ctx, height, uniqueBlockPoolMetadata); err != nil {
		p.logger.Error("failed to compute search data", zap.Error(err))
		return err
	}

	if height == p.firstHeightAfterStartUp.Load() {
		// For the first block, we need to update the prices synchronously.
		// and let any subsequent block wait before starting its computation
		// to avoid overloading the system.
		firstBlockPending = false
		defer p.firstBlockWg.Done()

		// Set the first block flag.
		uniqueBlockPoolMetadata.IsFirstBlock = true

		// Pre-compute the prices for all tokens.
		// This waits for any background pricing run in progress, which can exist if smaller
		// blocks were ingested before this one, so it can block ingest for up to the pricing
		// timeout. Blocks arriving meanwhile are merged by the ingest handler's queue.
		p.defaultQuotePriceUpdateWorker.UpdatePricesSync(ctx, height, uniqueBlockPoolMetadata)

		// Recompute search data given the availability of pool liquidity pricing.
		// This must happen before the background run below: candidate route search reads the
		// pool liquidity caps from the search data, not from the pools. With the search data of
		// before the synchronous run, every cap is still zero, the worker's min liquidity floor
		// skips the pools, and the background run writes zero caps back.
		if err := p.candidateRouteSearchWorker.ComputeSearchDataSync(ctx, height, uniqueBlockPoolMetadata); err != nil {
			p.logger.Error("failed to compute search data", zap.Error(err))
			return err
		}

		// Completely reprice the pool liquidity for the first block asyncronously
		// second time.
		// This is necessary because the initial pricing is computed without the min liquidity
		// capitalization floor. That results in a suboptimal price.
		p.defaultQuotePriceUpdateWorker.UpdatePricesAsync(ctx, height, uniqueBlockPoolMetadata)
	} else {
		// Wait for the first block to be processed before
		// updating the prices for the next block.
		p.firstBlockWg.Wait()

		// For any block after the first block, we can update the prices asynchronously.
		p.defaultQuotePriceUpdateWorker.UpdatePricesAsync(ctx, height, uniqueBlockPoolMetadata)
	}

	// Store the latest ingested height.
	p.chainInfoUseCase.StoreLatestHeight(height)

	p.logger.Info("completed block processing", zap.Uint64("height", height), zap.Duration("duration_since_start", time.Since(startProcessingTime)))

	// We update the assets at the height interval asynchronously to avoid blocking the processing of the next block.
	p.updateAssetsAtHeightIntervalAsync(height)

	// Execute the end block process plugins.
	go p.executeEndBlockProcessPlugins(ctx, height, uniqueBlockPoolMetadata)

	// Observe the processing duration with height
	domain.SQSIngestHandlerProcessBlockHeightGauge.Set(float64(height))
	domain.SQSIngestHandlerProcessBlockDurationGauge.Set(float64(time.Since(startProcessingTime).Milliseconds()))

	return nil
}

// RegisterEndBlockProcessPlugin implements mvc.IngestUsecase.
func (p *ingestUseCase) RegisterEndBlockProcessPlugin(plugin domain.EndBlockProcessPlugin) {
	p.endBlockProcessPlugins = append(p.endBlockProcessPlugins, plugin)
}

// updateAssetsAtHeightIntervalAsync updates the assets at the height interval asynchronously.
// Any error that occurs during the update is recorded in the error counter.
func (p *ingestUseCase) updateAssetsAtHeightIntervalAsync(height uint64) {
	go func() {
		defer recovery.Log(p.logger, "recovered panic while updating assets", domain.SQSUpdateAssetsAtHeightIntervalErrorCounter, zap.Uint64("height", height))

		if err := p.tokensUsecase.UpdateAssetsAtHeightIntervalSync(height); err != nil {
			p.logger.Error(domain.SQSUpdateAssetsAtHeightIntervalMetricName, zap.Uint64("height", height), zap.Error(err))
			domain.SQSUpdateAssetsAtHeightIntervalErrorCounter.Inc()
		}
	}()
}

// parsePoolData parses the pool data and returns the pool objects.
func (p *ingestUseCase) parsePoolData(ctx context.Context, height uint64, poolData []*types.PoolData) ([]sqsingesttypes.PoolI, domain.BlockPoolMetadata, error) {
	poolResultChan := make(chan poolResult, len(poolData))

	// Parse the pools concurrently with a bounded number of workers.
	// poolResultChan is sized to len(poolData), so workers never block on send.
	poolDataChan := make(chan *types.PoolData, len(poolData))
	for _, pool := range poolData {
		poolDataChan <- pool
	}
	close(poolDataChan)

	numParseWorkers := min(runtime.GOMAXPROCS(0), len(poolData))
	for range numParseWorkers {
		go func() {
			for pool := range poolDataChan {
				poolResultData, err := p.parsePool(pool)

				poolResultChan <- poolResult{
					pool: poolResultData,
					err:  err,
				}
			}
		}()
	}

	parsedPools := make([]sqsingesttypes.PoolI, 0, len(poolData))

	uniqueData := domain.BlockPoolMetadata{
		PoolIDs:       make(map[uint64]struct{}, len(poolData)),
		UpdatedDenoms: make(map[string]struct{}),
	}

	currentBlockLiquidityMap := domain.DenomPoolLiquidityMap{}

	// Collect the parsed pools
	for range poolData {
		select {
		case poolResult := <-poolResultChan:
			if poolResult.err != nil {
				// Increment parse pool error counter
				p.logger.Error(domain.SQSIngestUsecaseParsePoolErrorMetricName, zap.Error(poolResult.err))
				domain.SQSIngestHandlerPoolParseErrorCounter.Inc()
				continue
			}

			// Get balances and pool ID.
			sqsModel := poolResult.pool.GetSQSPoolModel()
			currentPoolBalances := sqsModel.Balances
			poolID := poolResult.pool.GetId()

			// Update block liquidity map.
			currentBlockLiquidityMap = updateCurrentBlockLiquidityMapFromBalances(currentBlockLiquidityMap, currentPoolBalances, poolID)

			// Separately update unique denoms.
			for _, balance := range currentPoolBalances {
				if balance.Validate() != nil {
					p.logger.Debug("invalid pool balance", zap.Uint64("pool_id", poolID), zap.String("denom", balance.Denom), zap.String("amount", balance.Amount.String()))
					continue
				}

				uniqueData.UpdatedDenoms[balance.Denom] = struct{}{}
			}

			// Handle the alloyed LP share stemming from the "minting" pools.
			// See updateCurrentBlockLiquidityMapAlloyed for details.
			cosmWasmModel := sqsModel.CosmWasmPoolModel
			if cosmWasmModel != nil && cosmWasmModel.IsAlloyTransmuter() {
				alloyedDenom := cosmWasmModel.Data.AlloyTransmuter.AlloyedDenom
				uniqueData.UpdatedDenoms[alloyedDenom] = struct{}{}

				currentBlockLiquidityMap = updateCurrentBlockLiquidityMapAlloyed(currentBlockLiquidityMap, poolID, alloyedDenom)
			}

			// Process the orderbook pool.
			if cosmWasmModel != nil && cosmWasmModel.IsOrderbook() {
				// Process the orderbook pool asynchronously as to avoid blocking the main ingest goroutine
				// and to avoid potential deadlock.
				p.startOrderbookTickLoad(ctx, height, poolResult.pool, false)
			}

			// Read the transmuter's paused and corrupted state in the background.
			if p.transmuterStatusTracker != nil {
				p.transmuterStatusTracker.Observe(ctx, height, poolResult.pool)
			}

			// Update unique pools.
			uniqueData.PoolIDs[poolID] = struct{}{}

			parsedPools = append(parsedPools, poolResult.pool)
		case <-ctx.Done():
			return nil, domain.BlockPoolMetadata{}, ctx.Err()
		}
	}

	// Transfer the updated block denom liquidity data to the global map.
	// Note, the updated liquidity data contains updates only for the pools updated
	// in the current block. We need to merge this data with the holistic existing data.
	p.denomLiquidityMapMu.Lock()
	var drainedDenoms map[string]struct{}
	p.denomLiquidityMap, drainedDenoms = transferDenomLiquidityMap(p.denomLiquidityMap, currentBlockLiquidityMap, uniqueData.PoolIDs)

	// A denom drained from a pool is not in that pool's balances, so it has to be
	// marked as updated for its liquidity and candidate routes to be recomputed.
	for denom := range drainedDenoms {
		uniqueData.UpdatedDenoms[denom] = struct{}{}
	}

	// Update unique denoms.
	uniqueData.DenomPoolLiquidityMap = p.denomLiquidityMap
	p.denomLiquidityMapMu.Unlock()

	return parsedPools, uniqueData, nil
}

// updateCurrentBlockLiquidityMapFromBalances updates the current block liquidity map with the balance from the pool of the supplied ID.
// For each denom, if there is pre-existent denom data, it is updated, if there is no denom dat, it is initialized to the given balances.
// CONTRACT: if thehere is a liqudiity entry for a denom, it must have been previously initialized by calling this function.
// Returns the updated map.
func updateCurrentBlockLiquidityMapFromBalances(currentBlockLiquidityMap domain.DenomPoolLiquidityMap, currentPoolBalances sdk.Coins, poolID uint64) domain.DenomPoolLiquidityMap {
	if len(currentPoolBalances) == 0 {
		return currentBlockLiquidityMap
	}

	// For evey coin in balance
	for _, coin := range currentPoolBalances {
		if coin.Validate() != nil {
			// Skip invalid coins.
			// Example: pool 1176 (transmuter v1 pool) has invalid coins.
			// https://celatone.osmosis.zone/osmosis-1/contracts/osmo136f4pv283yywv3t56d5zdkhq43uucw462rt3qfpm2s84vvr7rrasn3kllg
			continue
		}

		// Get denom data for this denom
		denomData, ok := currentBlockLiquidityMap[coin.Denom]
		if !ok {
			// Initialize if does not exist
			denomData = domain.DenomPoolLiquidityData{
				TotalLiquidity: osmomath.ZeroInt(),
				Pools:          map[uint64]osmomath.Int{},
			}
		}

		// Set the denom liquidity contribution from the given pool
		denomData.Pools[poolID] = coin.Amount

		// Update total liquidity
		denomData.TotalLiquidity = denomData.TotalLiquidity.Add(coin.Amount)

		// Update the block liquidity map
		currentBlockLiquidityMap[coin.Denom] = denomData
	}

	return currentBlockLiquidityMap
}

// updateCurrentBlockLiquidityMapAlloyed updates the current block liquidity map with the alloyed LP share.
// Since the LP share is not present in the balances for the "minting" pool, we treat its contribution to
// the liqudity as zero. However, we still create a mapping from the LP share to the pool ID so that
// we can find routes over the minting pools.
// CONTRACT: the pool ID is validated to be an alloyed pool that mints the LP share.
// See `docs/architecture/COSMWASM_POOLS.md` for details.
func updateCurrentBlockLiquidityMapAlloyed(currentBlockLiquidityMap domain.DenomPoolLiquidityMap, poolID uint64, alloyedDenom string) domain.DenomPoolLiquidityMap {
	denomPoolLiquidityData, ok := currentBlockLiquidityMap[alloyedDenom]

	// Note: we do not update the total liquidity since this is
	// a contribution of the "minting" LP share pool.
	// We only update the total liquidity for an alloyed
	// whenever it is included in the balances as part of the "non-minting" pools.
	// However, for the purposes of finding candidate routes, we treate as if the LP
	// share is contributing zero to the liquidity of the pool it is minted from.
	// See `docs/architecture/COSMWASM_POOLS.md` for details.
	if ok {
		denomPoolLiquidityData.Pools[poolID] = osmomath.ZeroInt()
		currentBlockLiquidityMap[alloyedDenom] = denomPoolLiquidityData
	} else {
		currentBlockLiquidityMap[alloyedDenom] = domain.DenomPoolLiquidityData{
			// Note: we do not update the total liquidity since it is not present in the balances.
			TotalLiquidity: osmomath.ZeroInt(),
			Pools: map[uint64]osmomath.Int{
				poolID: osmomath.ZeroInt(),
			},
		}
	}

	return currentBlockLiquidityMap
}

// transferDenomLiquidityMap transfer the updated block denom liquidity data from transferFrom to
// transferTo map.
//
// Note, the updated liquidity data contains updates only for the pools updated
// in the current block. We need to merge this data with the holistic existing data.
//
// Returns the updated map.
//
// Transfer process:
// If there is an entry in transferFrom map that does not exist in transferTo, it is copied to the transferTo map.
// If there is an entry for the same denom in both maps, it is merged from one map to the other.
//
// Merge process:
// For all pools in the transfer from map, if there is an entry for that pool in the transferTo map, we subtract
// that pools liquidity contribution from total in the transferTo map.
//
// We then simply add the transferFrom liquidity map to the total to reflect the new total.
// the updated denom liquidity data is then set for that denom.
//
// Drain process:
// updatedPoolIDs are the pools updated in the current block. Their transferFrom entries are their
// complete current balances, so any entry an updated pool still has in transferTo for a denom that is
// absent from its transferFrom entries is a denom the pool no longer holds. Such an entry's liquidity is
// subtracted from the denom total and set to zero. The entry itself is kept: a pool with no balance of a
// denom can still take that denom in (for example an orderbook with asks but no quote balance), so it must
// stay a route candidate for the denom.
// Returns the denoms that had at least one pool entry drained to zero.
//
// transferTo is not mutated: the previous map may still be read by the asynchronous pricing workers of an
// earlier block. A new top-level map is returned, and every changed denom entry gets its own pools map.
func transferDenomLiquidityMap(transferTo, transferFrom domain.DenomPoolLiquidityMap, updatedPoolIDs map[uint64]struct{}) (domain.DenomPoolLiquidityMap, map[string]struct{}) {
	result := make(domain.DenomPoolLiquidityMap, len(transferTo)+len(transferFrom))
	maps.Copy(result, transferTo)

	drainedDenoms := map[string]struct{}{}

	// Zero the entries of updated pools for denoms they no longer hold.
	if len(updatedPoolIDs) > 0 {
		for denom, transferToLiquidityDataForDenom := range transferTo {
			currentPools := transferFrom[denom].Pools

			var drainedPoolIDs []uint64
			for poolID, liquidity := range transferToLiquidityDataForDenom.Pools {
				if _, updated := updatedPoolIDs[poolID]; !updated {
					continue
				}
				if _, held := currentPools[poolID]; held {
					continue
				}
				if liquidity.IsNil() || liquidity.IsZero() {
					// Already drained in an earlier block.
					continue
				}
				drainedPoolIDs = append(drainedPoolIDs, poolID)
			}

			if len(drainedPoolIDs) == 0 {
				continue
			}

			drained := copyDenomPoolLiquidityData(transferToLiquidityDataForDenom)
			for _, poolID := range drainedPoolIDs {
				drained.TotalLiquidity = drained.TotalLiquidity.Sub(drained.Pools[poolID])
				drained.Pools[poolID] = osmomath.ZeroInt()
			}

			result[denom] = drained
			drainedDenoms[denom] = struct{}{}
		}
	}

	for denom, transferFromDenomLiquidityData := range transferFrom {
		existingLiquidityDataForDenom, ok := result[denom]
		if !ok {
			result[denom] = transferFromDenomLiquidityData
			continue
		}

		transferToLiquidityDataForDenom := copyDenomPoolLiquidityData(existingLiquidityDataForDenom)

		// Transfer pools
		for transferFromPoolID, transferFromLiquidity := range transferFromDenomLiquidityData.Pools {
			// Current pool data
			transferToPoolLiquidity, ok := transferToLiquidityDataForDenom.Pools[transferFromPoolID]
			if ok {
				// Subtract the existing liquidity from the total liquidity.
				transferToLiquidityDataForDenom.TotalLiquidity = transferToLiquidityDataForDenom.TotalLiquidity.Sub(transferToPoolLiquidity)
			}

			// Add the new liquidity to the total liquidity.
			transferToLiquidityDataForDenom.TotalLiquidity = transferToLiquidityDataForDenom.TotalLiquidity.Add(transferFromLiquidity)
			// Overwrite liquidity for the pool or set it if it doesn't exist.
			transferToLiquidityDataForDenom.Pools[transferFromPoolID] = transferFromLiquidity
		}

		// Update the global map with the updated data.
		result[denom] = transferToLiquidityDataForDenom
	}

	return result, drainedDenoms
}

// copyDenomPoolLiquidityData returns a copy of the given denom liquidity data with its own pools map.
func copyDenomPoolLiquidityData(data domain.DenomPoolLiquidityData) domain.DenomPoolLiquidityData {
	pools := make(map[uint64]osmomath.Int, len(data.Pools))
	maps.Copy(pools, data.Pools)

	data.Pools = pools
	return data
}

// parsePool parses the pool data and returns the pool object
// For concentrated pools, it also processes the tick model
//
// The chain model is a protobuf Any and goes through the interface registry codec. The SQS and
// tick models are plain JSON written by the Osmosis node's ingester (jsoniter, standard-library
// compatible) and are decoded with encoding/json/v2 and sqsosmomath.JSONUnmarshalOptions.
// The Osmosis models use exact JSON field names and string-encoded integers and decimals.
//
// A panic while parsing is recovered and returned as an error, so one malformed pool
// is skipped like any other parse error instead of crashing SQS. Nothing is stored
// by this function, so a skipped pool keeps its previously stored state.
func (p *ingestUseCase) parsePool(pool *types.PoolData) (_ sqsingesttypes.PoolI, err error) {
	var poolID uint64
	defer func() {
		if r := recover(); r != nil {
			domain.SQSIngestUsecasePanicRecoveredCounter.WithLabelValues("parse_pool").Inc()
			p.logger.Error("recovered panic while parsing pool", zap.Uint64("pool_id", poolID), zap.Any("panic", r), zap.ByteString("stack", debug.Stack()))
			err = fmt.Errorf("panic while parsing pool %d: %v", poolID, r)
		}
	}()

	var chainModel poolmanagertypes.PoolI
	if err := p.codec.UnmarshalInterfaceJSON(pool.ChainModel, &chainModel); err != nil {
		return nil, err
	}
	poolID = chainModel.GetId()

	var sqsModel ingesttypes.SQSPool
	if err := json.Unmarshal(pool.SqsModel, &sqsModel, sqsosmomath.JSONUnmarshalOptions); err != nil {
		return nil, err
	}

	// Process the SQS model
	if err := processSQSModelMut(&sqsModel); err != nil {
		p.logger.Error("error processing SQS model", zap.Error(err))
	}

	poolWrapper := sqsingesttypes.NewPool(chainModel, sqsModel)
	if poolWrapper.GetType() == poolmanagertypes.Concentrated {
		var tickModel ingesttypes.TickModel
		if err := json.Unmarshal(pool.TickModel, &tickModel, sqsosmomath.JSONUnmarshalOptions); err != nil {
			return nil, err
		}
		if err := poolWrapper.SetTickModel(&tickModel); err != nil {
			return nil, err
		}
	}

	return poolWrapper, nil
}

// executeEndBlockProcessPlugins executes the end block process plugins.
func (p *ingestUseCase) executeEndBlockProcessPlugins(ctx context.Context, blockHeight uint64, metadata domain.BlockPoolMetadata) {
	for _, plugin := range p.endBlockProcessPlugins {
		p.executeEndBlockProcessPlugin(ctx, plugin, blockHeight, metadata)
	}
}

// executeEndBlockProcessPlugin runs one plugin. A panic in the plugin is recovered, so it
// neither crashes SQS nor stops the plugins after it.
func (p *ingestUseCase) executeEndBlockProcessPlugin(ctx context.Context, plugin domain.EndBlockProcessPlugin, blockHeight uint64, metadata domain.BlockPoolMetadata) {
	defer recovery.Log(p.logger, "recovered panic in end block process plugin", domain.SQSIngestUsecasePanicRecoveredCounter.WithLabelValues("end_block_plugin"), zap.String("plugin", fmt.Sprintf("%T", plugin)), zap.Uint64("block_height", blockHeight))

	if err := plugin.ProcessEndBlock(ctx, blockHeight, metadata); err != nil {
		p.logger.Error("error executing end block process plugin", zap.Error(err), zap.Uint64("block_height", blockHeight))
	}
}

func (p *ingestUseCase) StoreIngestStateFiles() error {
	p.denomLiquidityMapMu.RLock()
	denomLiquidityMap := p.denomLiquidityMap
	p.denomLiquidityMapMu.RUnlock()

	return parsing.StoreIngest(denomLiquidityMap, "ingest.json")
}

func (p *ingestUseCase) LoadIngestStateFiles() error {
	denomliquidityCap, err := parsing.LoadIngest("./state/ingest.json")
	if err != nil {
		return fmt.Errorf("failed to load ingest state files: %w", err)
	}

	p.denomLiquidityMapMu.Lock()
	p.denomLiquidityMap = denomliquidityCap
	p.denomLiquidityMapMu.Unlock()

	return nil
}

// processSQSModelMut processes the SQS model and updates it.
// Specifically, it removes the gamm shares from the balances and pool denoms.
// Additionally it updates the alloyed denom if it is an alloy transmuter.
func processSQSModelMut(sqsModel *ingesttypes.SQSPool) error {
	// Update alloyed denom since it is not in the balances.
	cosmWasmModel := sqsModel.CosmWasmPoolModel
	if cosmWasmModel != nil && cosmWasmModel.IsAlloyTransmuter() {
		if cosmWasmModel.Data.AlloyTransmuter == nil {
			return fmt.Errorf("alloy transmuter data is nil, skipping silently, contract %s, version %s", cosmWasmModel.ContractInfo.Contract, cosmWasmModel.ContractInfo.Version)
		}

		alloyedDenom := cosmWasmModel.Data.AlloyTransmuter.AlloyedDenom

		sqsModel.PoolDenoms = append(sqsModel.PoolDenoms, alloyedDenom)

		// Process the alloyed pool
		if err := processAlloyedPool(sqsModel); err != nil {
			return err
		}
	}

	// Remove gamm shares from balances
	newBalances := make([]sdk.Coin, 0, len(sqsModel.Balances))

	balancesMap := make(map[string]osmomath.Int)
	for i, balance := range sqsModel.Balances {
		if balance.Validate() != nil {
			continue
		}

		if strings.HasPrefix(balance.Denom, domain.GAMMSharePrefix) {
			continue
		}

		newBalances = append(newBalances, sqsModel.Balances[i])

		balancesMap[balance.Denom] = balance.Amount
	}

	sqsModel.Balances = newBalances

	// Remove gamm shares from pool denoms
	newPoolDenoms := make([]string, 0, len(sqsModel.PoolDenoms))
	for _, denom := range sqsModel.PoolDenoms {
		if strings.HasPrefix(denom, domain.GAMMSharePrefix) {
			continue
		}

		newPoolDenoms = append(newPoolDenoms, denom)
	}

	// Sort the pool denoms by balance amount
	// This is useful for edge case handling for certain pools such as alloyed
	// where the token amounts might get imbalanced, making the liquidity of one denom completely zero.
	// In that case, we would like to deprioritize the out-of-liquidity denoms.
	// Denoms without a balance sort last. Stable sort keeps the original order for ties.
	sort.SliceStable(newPoolDenoms, func(i, j int) bool {
		amountI, okI := balancesMap[newPoolDenoms[i]]
		amountJ, okJ := balancesMap[newPoolDenoms[j]]
		if !okI || !okJ {
			return okI && !okJ
		}
		return amountI.GT(amountJ)
	})

	sqsModel.PoolDenoms = newPoolDenoms

	return nil
}
