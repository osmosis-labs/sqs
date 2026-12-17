package worker

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/osmosis-labs/osmosis/osmomath"

	"github.com/osmosis-labs/sqs/domain"
	"github.com/osmosis-labs/sqs/domain/mvc"
	"github.com/osmosis-labs/sqs/domain/recovery"
	ingesttypes "github.com/osmosis-labs/sqs/ingest/types"
	"github.com/osmosis-labs/sqs/log"
	"go.uber.org/zap"
)

const (
	gammSharePrefix = "gamm/pool"
)

var (
	_ domain.PricingUpdateListener     = &poolLiquidityPricerWorker{}
	_ domain.PoolLiquidityPricerWorker = &poolLiquidityPricerWorker{}
)

type poolLiquidityPricerWorker struct {
	tokenPoolLiquidityHandler mvc.TokensPoolLiquidityHandler
	tokensUsecase             mvc.TokensUsecase
	poolHandler               mvc.PoolHandler

	updateListeners []domain.PoolLiquidityComputeListener

	liquidityPricer domain.LiquidityPricer

	logger log.Logger

	// Denom -> Last height of the pricing update.
	// This exists because pricing computations are asynchronous. As a result, a pricing update for a later
	// height might arrive before a pricing update for an earlier height. This map is used to ensure that
	// the latest height pricing update for a denom is used.
	latestHeightForDenom sync.Map

	// lastKnownPricesMu guards lastKnownPrices.
	lastKnownPricesMu sync.Mutex
	// lastKnownPrices holds the last non-zero price of each denom in the default quote denom,
	// keyed by denom. Pool liquidity caps use it for a denom that a block's pricing run did not
	// price. It holds at most one entry per denom ever priced.
	lastKnownPrices map[string]lastKnownPrice
	// now returns the current time. Tests replace it.
	now func() time.Time
}

// lastKnownPrice is a denom's last non-zero price and when it was computed.
type lastKnownPrice struct {
	price osmomath.BigDec
	at    time.Time
}

// lastKnownPriceMaxAge is how long a denom's last known price stands in for a missing one.
//
// A block's pricing run can fail to price a denom for a while, for example when its routes go
// through pools whose caps are not known yet. Without a price the denom adds nothing to the caps
// of its pools, and pools with a zero cap fall below the pricing floor, so its routes fail again:
// the caps would stay at zero. The last known price breaks that loop. Past this age the denom is
// treated as unpriced again, so a token that lost all its routes stops counting.
const lastKnownPriceMaxAge = time.Hour

func NewPoolLiquidityWorker(
	tokensUsecase mvc.TokensUsecase,
	tokensPoolLiquidityHandler mvc.TokensPoolLiquidityHandler,
	poolHandler mvc.PoolHandler,
	liquidityPricer domain.LiquidityPricer,
	logger log.Logger,
) *poolLiquidityPricerWorker {
	return &poolLiquidityPricerWorker{
		tokenPoolLiquidityHandler: tokensPoolLiquidityHandler,
		poolHandler:               poolHandler,
		tokensUsecase:             tokensUsecase,

		updateListeners: []domain.PoolLiquidityComputeListener{},

		liquidityPricer: liquidityPricer,

		logger: logger,

		latestHeightForDenom: sync.Map{},

		lastKnownPrices: make(map[string]lastKnownPrice),
		now:             time.Now,
	}
}

// OnPricingUpdate implements worker.PricingUpdateListener.
func (p *poolLiquidityPricerWorker) OnPricingUpdate(ctx context.Context, height uint64, blockPoolMetadata domain.BlockPoolMetadata, baseDenomPriceUpdates domain.PricesResult, quoteDenom string) (err error) {
	start := time.Now()

	defer func() {
		// Measure duration
		domain.SQSPoolLiquidityPricingWorkerComputeDurationGauge.Set(float64(time.Since(start).Milliseconds()))
	}()

	wg := sync.WaitGroup{}

	wg.Go(func() {
		// The worker runs outside any recover, in the pricing goroutine of a block.
		defer recovery.Log(p.logger, "recovered panic while repricing denom metadata", nil, zap.Uint64("height", height))

		// Note: in the future, if we add pool liquidity pricing, we can process the computation in separate goroutines
		// for concurrency.
		repricedTokenMetadata := p.RepriceDenomsMetadata(height, baseDenomPriceUpdates, quoteDenom, blockPoolMetadata)

		// Update the pool denom metadata.
		p.tokenPoolLiquidityHandler.UpdatePoolDenomMetadata(repricedTokenMetadata)
	})

	wg.Go(func() {
		defer recovery.ToErrorf(&err, "repricing pool liquidity caps at height %d", height)

		// Note: the error is propagated to the caller because
		// the callee only errors on fatal issues that should invalidate health check.
		err = p.repricePoolLiquidityCap(blockPoolMetadata.PoolIDs, baseDenomPriceUpdates, quoteDenom, !blockPoolMetadata.PricedBelowFloor)
	})

	// Wait for goroutines to finish processing.
	wg.Wait()

	// Notify listeners.
	for _, listener := range p.updateListeners {
		// Avoid checking error since we want to execute all listeners.
		_ = listener.OnPoolLiquidityCompute(ctx, height, blockPoolMetadata)
	}

	return err
}

// RepriceDenomsMetadata implements domain.PoolLiquidityPricerWorker
func (p *poolLiquidityPricerWorker) RepriceDenomsMetadata(updateHeight uint64, blockPriceUpdates domain.PricesResult, quoteDenom string, blockPoolMetadata domain.BlockPoolMetadata) domain.PoolDenomMetaDataMap {
	blockTokenMetadataUpdates := make(domain.PoolDenomMetaDataMap, len(blockPoolMetadata.UpdatedDenoms))

	// Updated denoms can have balances in pools that did not change this block.
	// Collect those IDs from the liquidity map, not just blockPoolMetadata.PoolIDs.
	effects := make(poolEffects)
	for denom := range blockPoolMetadata.UpdatedDenoms {
		if !p.shouldSkipDenomRepricing(denom, updateHeight) && !blockPriceUpdates.GetPriceForDenom(denom, quoteDenom).IsZero() {
			effects.collect(blockPoolMetadata.DenomPoolLiquidityMap[denom])
		}
	}
	p.pricePoolEffects(effects, blockPriceUpdates, quoteDenom)

	for updatedBlockDenom := range blockPoolMetadata.UpdatedDenoms {
		if p.shouldSkipDenomRepricing(updatedBlockDenom, updateHeight) {
			continue
		}
		poolDenomMetaData, err := p.createPoolDenomMetaData(updatedBlockDenom, blockPriceUpdates, quoteDenom, blockPoolMetadata, effects)
		if err != nil {
			p.logger.Debug("error creating denom meta data", zap.Error(err))
		}

		blockTokenMetadataUpdates.Set(updatedBlockDenom, poolDenomMetaData)

		// Store the height for the denom.
		p.StoreHeightForDenom(updatedBlockDenom, updateHeight)
	}

	// Return the updated token metadata for testability
	return blockTokenMetadataUpdates
}

// CreatePoolDenomMetaData implements domain.PoolLiquidityPricerWorker
func (p *poolLiquidityPricerWorker) CreatePoolDenomMetaData(updatedBlockDenom string, updateHeight uint64, blockPriceUpdates domain.PricesResult, quoteDenom string, blockPoolMetadata domain.BlockPoolMetadata) (domain.PoolDenomMetaData, error) {
	return p.createPoolDenomMetaData(updatedBlockDenom, blockPriceUpdates, quoteDenom, blockPoolMetadata, nil)
}

func (p *poolLiquidityPricerWorker) createPoolDenomMetaData(updatedBlockDenom string, blockPriceUpdates domain.PricesResult, quoteDenom string, blockPoolMetadata domain.BlockPoolMetadata, effects poolEffects) (domain.PoolDenomMetaData, error) {
	price := blockPriceUpdates.GetPriceForDenom(updatedBlockDenom, quoteDenom)

	// Retrieve liquidity from block pool metadata.
	// Assumed zero if does not exist.
	totalLiquidityForDenom := osmomath.ZeroInt()
	blockPoolDenomLiquidityData, ok := blockPoolMetadata.DenomPoolLiquidityMap[updatedBlockDenom]
	if ok {
		totalLiquidityForDenom = blockPoolDenomLiquidityData.TotalLiquidity
	}

	liquidityCapitalization := p.liquidityPricer.PriceCoin(sdk.NewCoin(updatedBlockDenom, totalLiquidityForDenom), price)

	result := domain.PoolDenomMetaData{
		TotalLiquidity:    totalLiquidityForDenom,
		TotalLiquidityCap: liquidityCapitalization.TruncateInt(),
		Price:             price,
	}

	if !ok {
		return result, domain.DenomPoolLiquidityDataNotFoundError{
			Denom: updatedBlockDenom,
		}
	}

	if price.IsZero() {
		return result, domain.PriceNotFoundForPoolLiquidityCapError{
			Denom: updatedBlockDenom,
		}
	}

	if effects == nil {
		// Standalone calls have no batch to reuse.
		effects = make(poolEffects)
		effects.collect(blockPoolDenomLiquidityData)
		p.pricePoolEffects(effects, blockPriceUpdates, quoteDenom)
	}
	total, err := p.computeEffectiveLiquidityCap(blockPoolDenomLiquidityData, effects, updatedBlockDenom, price)
	if err == nil {
		result.TotalEffectiveLiquidityCap = total.TruncateInt()
	}
	return result, nil
}

// Effectiveness depends on the pool and this update's prices, not the denom
// whose cap is being computed. A partial pricing error can coexist with a
// usable balance ratio, so keep both until the denom total is known.
type poolEffect struct {
	effective bool
	err       error
}
type poolEffects map[uint64]poolEffect

func (effects poolEffects) collect(data domain.DenomPoolLiquidityData) {
	for id, balance := range data.Pools {
		if !balance.IsNil() && !balance.IsZero() {
			effects[id] = poolEffect{}
		}
	}
}

func (p *poolLiquidityPricerWorker) pricePoolEffects(effects poolEffects, prices domain.PricesResult, quoteDenom string) {
	if len(effects) == 0 {
		return
	}
	pools, _, err := p.poolHandler.GetPools(domain.WithPoolIDFilter(slices.Collect(maps.Keys(effects))))
	if err != nil {
		for id := range effects {
			effects[id] = poolEffect{err: err}
		}
		return
	}
	threshold := osmomath.NewBigDecWithPrec(1, 2)
	for _, pool := range pools {
		var effect poolEffect
		var minBalance, maxBalance osmomath.BigDec
		for _, coin := range pool.GetSQSPoolModel().Balances {
			// The scaling lookup also checks that metadata is available.
			scale, err := p.tokensUsecase.GetChainScalingFactorByDenomMut(coin.Denom)
			if err == nil && (scale.IsNil() || !scale.IsPositive()) {
				err = fmt.Errorf("invalid scaling factor for %s", coin.Denom)
			}
			if err != nil {
				if effect.err == nil {
					effect.err = err
				}
				continue
			}
			price := prices.GetPriceForDenom(coin.Denom, quoteDenom)
			normalized := osmomath.BigDecFromSDKInt(coin.Amount).QuoMut(osmomath.BigDecFromDec(scale)).MulMut(price)
			if minBalance.IsNil() || normalized.LT(minBalance) {
				minBalance = normalized
			}
			if maxBalance.IsNil() || normalized.GT(maxBalance) {
				maxBalance = normalized
			}
		}
		// Empty pools and pools with only zero prices contribute nothing.
		effect.effective = !maxBalance.IsNil() && !maxBalance.IsZero() && minBalance.Quo(maxBalance).GT(threshold)
		effects[pool.GetId()] = effect
	}
}

func (p *poolLiquidityPricerWorker) computeEffectiveLiquidityCap(data domain.DenomPoolLiquidityData, effects poolEffects, denom string, price osmomath.BigDec) (osmomath.Dec, error) {
	total := osmomath.ZeroDec()
	var firstErr error
	for id, balance := range data.Pools {
		if balance.IsNil() || balance.IsZero() {
			continue
		}
		effect := effects[id]
		if firstErr == nil {
			firstErr = effect.err
		}
		if effect.effective {
			total = total.AddMut(p.liquidityPricer.PriceCoin(sdk.NewCoin(denom, balance), price))
		}
	}
	if total.IsZero() {
		return total, firstErr
	}
	return total, nil
}

// shouldSkipDenomRepricing returns true if the denom repricing should be skipped.
// Specifically, if the denom is a gamm share denom or
// if the pool liquidity pricing worker already observed a later update
// than the given updateHeight.
func (p *poolLiquidityPricerWorker) shouldSkipDenomRepricing(denom string, updateHeight uint64) bool {
	return strings.Contains(denom, gammSharePrefix) || p.hasLaterUpdateThanHeight(denom, updateHeight)
}

// GetHeightForDenom implements domain.PoolLiquidityPricerWorker.
func (p *poolLiquidityPricerWorker) GetHeightForDenom(denom string) uint64 {
	heightObj, ok := p.latestHeightForDenom.Load(denom)
	if !ok {
		return 0
	}

	height, ok := heightObj.(uint64)
	if !ok {
		return 0
	}

	return height
}

// StoreHeightForDenom implements domain.PoolLiquidityPricerWorker.
func (p *poolLiquidityPricerWorker) StoreHeightForDenom(denom string, height uint64) {
	p.latestHeightForDenom.Store(denom, height)
}

// hasLaterUpdateThanHeight checks if the given denom has a later update than the current height.
// Returns true if the denom has a later update than the current height.
// False otherwise.
func (p *poolLiquidityPricerWorker) hasLaterUpdateThanHeight(denom string, height uint64) bool {
	latestHeightForDenomObj, ok := p.latestHeightForDenom.Load(denom)

	if ok {
		latestHeightForDenom, ok := latestHeightForDenomObj.(uint64)
		return ok && height < latestHeightForDenom
	}

	return false
}

// repricePoolLiquidityCap reprices pool liquidity capitalization for the given poolIDs, block price updates and quote denom.
// A denom that the block's prices miss is priced at its last known price, if it has one no older than
// lastKnownPriceMaxAge. Otherwise the liquidity capitalization for that denom is zero.
//
// keepPrices is false if the block's prices were computed below the pricing worker's min pool
// liquidity cap floor, as in the first block's synchronous run. Such prices can come from pools
// with almost no liquidity, so they set the caps of this run only and are not kept as last known
// prices: the floored run that follows could not replace the price of a denom it does not price.
func (p *poolLiquidityPricerWorker) repricePoolLiquidityCap(poolIDs map[uint64]struct{}, blockPriceUpdates domain.PricesResult, quoteDenom string, keepPrices bool) error {
	now := time.Now()
	if p.now != nil {
		now = p.now()
	}
	if keepPrices {
		p.recordLastKnownPrices(blockPriceUpdates, quoteDenom, now)
	}

	// A block that changed no pool has nothing to reprice. This must not reach GetPools:
	// it reads a nil pool ID filter as "no filter", and the IDs collected from an empty set are
	// nil, so every pool would be repriced with the prices of a block that priced none of them,
	// which sets every cap to zero.
	if len(poolIDs) == 0 {
		return nil
	}

	blockPoolIDs := slices.Collect(maps.Keys(poolIDs))

	pools, _, err := p.poolHandler.GetPools(domain.WithPoolIDFilter(blockPoolIDs))
	if err != nil {
		return err
	}

	p.setLiquidityCaps(pools, p.withLastKnownPrices(pools, blockPriceUpdates, quoteDenom, now))

	// The pricer never writes the pool map. Pricing runs alongside ingest, so a later block may
	// have stored a newer version of a pool while it was being priced, and storing the version
	// read above would put its older balances back. SetLiquidityCap and SetLiquidityCapError
	// above mutate the pool object that was stored when it was read.
	//
	// A pool that was replaced meanwhile must still get its cap: ingest gives a new version the
	// cap of the version it replaces, which the pricer had not set yet. A pool that changes in
	// almost every block is replaced before every run finishes, so without this its cap would
	// stay at its value from start-up, zero, and routes and prices that need it would fail.
	// So the newer version is priced with the same prices. Its balances are newer than the
	// prices, as for any pool, and the run of the block that replaced it reprices it again.
	current, _, err := p.poolHandler.GetPools(domain.WithPoolIDFilter(blockPoolIDs))
	if err != nil {
		return err
	}

	priced := make(map[uint64]ingesttypes.PoolI, len(pools))
	for _, pool := range pools {
		priced[pool.GetId()] = pool
	}

	replaced := make([]ingesttypes.PoolI, 0, len(current))
	for _, pool := range current {
		if priced[pool.GetId()] != pool {
			replaced = append(replaced, pool)
		}
	}

	p.setLiquidityCaps(replaced, p.withLastKnownPrices(replaced, blockPriceUpdates, quoteDenom, now))

	// The canonical orderbook election uses the new liquidity caps. It skips a pool replaced
	// again since the read above; the run of the block that replaced it elects it.
	p.poolHandler.UpdateCanonicalOrderbooks(current)

	return nil
}

// setLiquidityCaps sets the liquidity capitalization of each pool, and its error if any, from its balances.
func (p *poolLiquidityPricerWorker) setLiquidityCaps(pools []ingesttypes.PoolI, blockPriceUpdates domain.PricesResult) {
	for _, pool := range pools {
		poolLiquidityCapitalization, poolLiquidityCapError := p.liquidityPricer.PriceBalances(pool.GetSQSPoolModel().Balances, blockPriceUpdates)

		pool.SetLiquidityCap(poolLiquidityCapitalization)
		pool.SetLiquidityCapError(poolLiquidityCapError)
	}
}

// recordLastKnownPrices keeps the non-zero prices in the quote denom from the block's prices.
func (p *poolLiquidityPricerWorker) recordLastKnownPrices(blockPriceUpdates domain.PricesResult, quoteDenom string, now time.Time) {
	p.lastKnownPricesMu.Lock()
	defer p.lastKnownPricesMu.Unlock()

	if p.lastKnownPrices == nil {
		p.lastKnownPrices = make(map[string]lastKnownPrice)
	}

	for denom := range blockPriceUpdates {
		price := blockPriceUpdates.GetPriceForDenom(denom, quoteDenom)
		if price.IsNil() || !price.IsPositive() {
			continue
		}
		p.lastKnownPrices[denom] = lastKnownPrice{price: price, at: now}
	}
}

// withLastKnownPrices returns the block's prices with the last known price added for every denom
// held by the pools that the block's prices miss, if that price is no older than lastKnownPriceMaxAge.
// It never changes blockPriceUpdates, which other listeners read at the same time: when a price is
// added, it returns a copy.
func (p *poolLiquidityPricerWorker) withLastKnownPrices(pools []ingesttypes.PoolI, blockPriceUpdates domain.PricesResult, quoteDenom string, now time.Time) domain.PricesResult {
	p.lastKnownPricesMu.Lock()
	defer p.lastKnownPricesMu.Unlock()

	var prices domain.PricesResult
	for _, pool := range pools {
		for _, balance := range pool.GetSQSPoolModel().Balances {
			denom := balance.Denom
			if price := blockPriceUpdates.GetPriceForDenom(denom, quoteDenom); !price.IsNil() && price.IsPositive() {
				continue
			}
			if prices != nil && prices.GetPriceForDenom(denom, quoteDenom).IsPositive() {
				continue
			}

			known, ok := p.lastKnownPrices[denom]
			if !ok {
				continue
			}
			if now.Sub(known.at) > lastKnownPriceMaxAge {
				delete(p.lastKnownPrices, denom)
				continue
			}

			if prices == nil {
				prices = make(domain.PricesResult, len(blockPriceUpdates)+1)
				maps.Copy(prices, blockPriceUpdates)
			}
			// The quote map of the denom may be shared with blockPriceUpdates: copy it before adding.
			quotePrices := maps.Clone(prices[denom])
			if quotePrices == nil {
				quotePrices = make(map[string]domain.PriceResult, 1)
			}
			quotePrices[quoteDenom] = domain.NewPriceResult(known.price.Clone(), nil)
			prices[denom] = quotePrices

			domain.SQSPoolLiquidityLastKnownPriceCounter.Inc()
		}
	}

	if prices == nil {
		return blockPriceUpdates
	}
	return prices
}

// RegisterListener implements PoolLiquidityPricerWorker.
func (p *poolLiquidityPricerWorker) RegisterListener(listener domain.PoolLiquidityComputeListener) {
	p.updateListeners = append(p.updateListeners, listener)
}
