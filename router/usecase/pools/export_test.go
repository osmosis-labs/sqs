package pools

import (
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/osmosis-labs/osmosis/osmomath"
	cwpoolmodel "github.com/osmosis-labs/osmosis/v32/x/cosmwasmpool/model"
	"github.com/osmosis-labs/sqs/domain"
	cosmwasmdomain "github.com/osmosis-labs/sqs/domain/cosmwasm"
	ingesttypes "github.com/osmosis-labs/sqs/ingest/types"
)

type (
	RoutableConcentratedPoolImpl    = routableConcentratedPoolImpl
	RoutableAlloyTransmuterPoolImpl = routableAlloyTransmuterPoolImpl
	RoutableOrderbookPoolImpl       = routableOrderbookPoolImpl
)

func NewRoutableCosmWasmPoolWithCustomModel(
	pool ingesttypes.PoolI,
	cosmwasmPool *cwpoolmodel.CosmWasmPool,
	cosmWasmPoolsParams cosmwasmdomain.CosmWasmPoolsParams,
	tokenInDenom string,
	tokenOutDenom string,
	takerFee osmomath.Dec,
	liquidityCap osmomath.Int,
) (domain.RoutablePool, error) {
	return newRoutableCosmWasmPoolWithCustomModel(pool, cosmwasmPool, cosmWasmPoolsParams, tokenInDenom, tokenOutDenom, takerFee, liquidityCap)
}

func (r *routableAlloyTransmuterPoolImpl) CheckStaticRateLimiter(tokenInCoin, tokenOutCoin sdk.Coin) error {
	return r.checkStaticRateLimiter(tokenInCoin, tokenOutCoin)
}

func GetTickToSqrtPrice(tick int64) (osmomath.BigDec, error) {
	return tickToSqrtPriceCache.get(tick)
}

func IsTickToSqrtPriceCached(tick int64) bool {
	entry := tickToSqrtPriceCache.slot(tick).Load()
	return entry != nil && entry.tick == tick
}
