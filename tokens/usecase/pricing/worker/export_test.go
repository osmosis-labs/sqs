package worker

import (
	"time"

	"github.com/osmosis-labs/sqs/domain"
)

type PoolLiquidityPricerWorker = poolLiquidityPricerWorker

const (
	LiquidityCapErrorSeparator = liquidityCapErrorSeparator
	GammSharePrefix            = gammSharePrefix
)

func (p *poolLiquidityPricerWorker) HasLaterUpdateThanHeight(denom string, height uint64) bool {
	return p.hasLaterUpdateThanHeight(denom, height)
}

func FormatLiquidityCapErrorStr(denom string) string {
	return formatLiquidityCapErrorStr(denom)
}

// RepricePoolLiquidityCap reprices the pools and keeps the block's prices as last known prices,
// as a floored pricing run does.
func (p *poolLiquidityPricerWorker) RepricePoolLiquidityCap(poolIDs map[uint64]struct{}, blockPriceUpdates domain.PricesResult, quoteDenom string) error {
	return p.repricePoolLiquidityCap(poolIDs, blockPriceUpdates, quoteDenom, true)
}

// RepricePoolLiquidityCapUnfloored reprices the pools without keeping the block's prices,
// as the first block's unfloored pricing run does.
func (p *poolLiquidityPricerWorker) RepricePoolLiquidityCapUnfloored(poolIDs map[uint64]struct{}, blockPriceUpdates domain.PricesResult, quoteDenom string) error {
	return p.repricePoolLiquidityCap(poolIDs, blockPriceUpdates, quoteDenom, false)
}

func (p *poolLiquidityPricerWorker) ShouldSkipDenomRepricing(denom string, updateHeight uint64) bool {
	return p.shouldSkipDenomRepricing(denom, updateHeight)
}

// SetNow replaces the clock of the pool liquidity pricer.
func (p *poolLiquidityPricerWorker) SetNow(now func() time.Time) {
	p.now = now
}

const LastKnownPriceMaxAge = lastKnownPriceMaxAge
