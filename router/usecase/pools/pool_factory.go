package pools

import (
	cosmwasmdomain "github.com/osmosis-labs/sqs/domain/cosmwasm"
	"github.com/osmosis-labs/sqs/domain/recovery"
	ingesttypes "github.com/osmosis-labs/sqs/ingest/types"

	"github.com/osmosis-labs/sqs/domain"
	"github.com/osmosis-labs/sqs/router/usecase/pools/balancer"

	"github.com/osmosis-labs/osmosis/osmomath"
	concentratedmodel "github.com/osmosis-labs/osmosis/v32/x/concentrated-liquidity/model"
	cwpoolmodel "github.com/osmosis-labs/osmosis/v32/x/cosmwasmpool/model"
	"github.com/osmosis-labs/osmosis/v32/x/gamm/pool-models/stableswap"
	poolmanagertypes "github.com/osmosis-labs/osmosis/v32/x/poolmanager/types"
)

// NewRoutablePool creates a new RoutablePool.
// Returns an error if the pool is of an invalid type, does not contain tick data when it is a
// concentrated pool, or cannot be constructed from its chain model.
func NewRoutablePool(pool ingesttypes.PoolI, tokenInDenom string, tokenOutDenom string, takerFee osmomath.Dec, cosmWasmPoolsParams cosmwasmdomain.CosmWasmPoolsParams) (_ domain.RoutablePool, err error) {
	// Constructing a pool from malformed chain data must fail that pool, not the caller: callers
	// skip a route whose pool cannot be built, and several of them run outside any recover.
	defer recovery.ToErrorf(&err, "constructing routable pool")

	poolType := pool.GetType()
	chainPool := pool.GetUnderlyingPool()
	if poolType == poolmanagertypes.Concentrated {
		// Check if pools is concentrated
		concentratedPool, ok := chainPool.(*concentratedmodel.Pool)
		if !ok {
			return nil, domain.FailedToCastPoolModelError{
				ExpectedModel: poolmanagertypes.PoolType_name[int32(poolmanagertypes.Concentrated)],
				ActualModel:   poolmanagertypes.PoolType_name[int32(poolType)],
			}
		}

		tickModel, err := pool.GetTickModel()
		if err != nil {
			return nil, err
		}

		wrapper, _ := pool.(*ingesttypes.PoolWrapper)
		return &routableConcentratedPoolImpl{
			wrapper:       wrapper,
			ChainPool:     concentratedPool,
			TickModel:     tickModel,
			TokenInDenom:  tokenInDenom,
			TokenOutDenom: tokenOutDenom,
			TakerFee:      takerFee,
			LiquidityCap:  pool.GetPoolLiquidityCap(),
		}, nil
	}

	if poolType == poolmanagertypes.Balancer {
		return balancer.New(pool, tokenInDenom, tokenOutDenom, takerFee), nil
	}

	if pool.GetType() == poolmanagertypes.Stableswap {
		// Must be stableswap
		if poolType != poolmanagertypes.Stableswap {
			return nil, domain.InvalidPoolTypeError{
				PoolType: int32(poolType),
			}
		}

		// Check if pools is stableswap
		stableswapPool, ok := chainPool.(*stableswap.Pool)
		if !ok {
			return nil, domain.FailedToCastPoolModelError{
				ExpectedModel: poolmanagertypes.PoolType_name[int32(poolmanagertypes.Stableswap)],
				ActualModel:   poolmanagertypes.PoolType_name[int32(poolType)],
			}
		}

		return &routableStableswapPoolImpl{
			ChainPool:     stableswapPool,
			TokenInDenom:  tokenInDenom,
			TokenOutDenom: tokenOutDenom,
			TakerFee:      takerFee,
			LiquidityCap:  pool.GetPoolLiquidityCap(),
		}, nil
	}

	return newRoutableCosmWasmPool(pool, tokenInDenom, tokenOutDenom, takerFee, cosmWasmPoolsParams)
}

// newRoutableCosmWasmPool creates a new RoutablePool for CosmWasm pools.
// Panics if the given pool is not a cosmwasm pool or if the
func newRoutableCosmWasmPool(pool ingesttypes.PoolI, tokenInDenom string, tokenOutDenom string, takerFee osmomath.Dec, cosmWasmPoolsParams cosmwasmdomain.CosmWasmPoolsParams) (domain.RoutablePool, error) {
	chainPool := pool.GetUnderlyingPool()
	poolType := pool.GetType()
	liquidityCap := pool.GetPoolLiquidityCap()

	cosmwasmPool, ok := chainPool.(*cwpoolmodel.CosmWasmPool)
	if !ok {
		return nil, domain.FailedToCastPoolModelError{
			ExpectedModel: poolmanagertypes.PoolType_name[int32(poolmanagertypes.CosmWasm)],
			ActualModel:   poolmanagertypes.PoolType_name[int32(poolType)],
		}
	}

	balances := pool.GetSQSPoolModel().Balances

	// Check if the pool is a transmuter pool
	_, isTransmuter := cosmWasmPoolsParams.Config.TransmuterCodeIDs[cosmwasmPool.CodeId]
	if isTransmuter {
		spreadFactor := pool.GetSQSPoolModel().SpreadFactor

		// Transmuter has a custom implementation since it does not need to interact with the chain.
		return &routableTransmuterPoolImpl{
			ChainPool:     cosmwasmPool,
			Balances:      balances,
			TokenInDenom:  tokenInDenom,
			TokenOutDenom: tokenOutDenom,
			TakerFee:      takerFee,
			SpreadFactor:  spreadFactor,
			LiquidityCap:  liquidityCap,
			Statuses:      cosmWasmPoolsParams.TransmuterStatuses,
		}, nil
	}

	_, isGeneralizedCosmWasmPool := cosmWasmPoolsParams.Config.GeneralCosmWasmCodeIDs[cosmwasmPool.CodeId]
	if isGeneralizedCosmWasmPool {
		spreadFactor := pool.GetSQSPoolModel().SpreadFactor

		// for most other CosmWasm pools, interaction with the chain will
		// be required. As a result, we have a custom implementation.
		return NewRoutableCosmWasmPool(cosmwasmPool, balances, tokenOutDenom, takerFee, spreadFactor, liquidityCap, cosmWasmPoolsParams), nil
	}

	return newRoutableCosmWasmPoolWithCustomModel(pool, cosmwasmPool, cosmWasmPoolsParams, tokenInDenom, tokenOutDenom, takerFee, liquidityCap)
}

// newRoutableCosmWasmPoolWithCustomModel creates a new RoutablePool for CosmWasm pools that require a custom CosmWasmPoolModel.
// errors if:
// - the pool matched criteria for a custom model, but the model does not have the required data.
// - the pool's `CosmWasmPoolModel` is nil
// returns a routable pool constructed with custom model otherwise
func newRoutableCosmWasmPoolWithCustomModel(
	pool ingesttypes.PoolI,
	cosmwasmPool *cwpoolmodel.CosmWasmPool,
	cosmWasmPoolsParams cosmwasmdomain.CosmWasmPoolsParams,
	tokenInDenom string,
	tokenOutDenom string,
	takerFee osmomath.Dec,
	liquidityCap osmomath.Int,
) (domain.RoutablePool, error) {
	sqsPoolModel := pool.GetSQSPoolModel()

	// Check if the pool is a transmuter pool with alloyed assets
	model := sqsPoolModel.CosmWasmPoolModel
	balances := sqsPoolModel.Balances
	spreadFactor := sqsPoolModel.SpreadFactor
	if model != nil {
		// since v2, we introduce concept of alloyed assets but not yet actively used
		// since v3, we introduce concept of normalization factor
		// `routableAlloyTransmuterPoolImpl` is v3 compatible
		_, isAlloyedTransmuterCodeId := cosmWasmPoolsParams.Config.AlloyedTransmuterCodeIDs[cosmwasmPool.CodeId]
		if isAlloyedTransmuterCodeId && model.IsAlloyTransmuter() {
			if model.Data.AlloyTransmuter == nil {
				return nil, domain.CosmWasmPoolDataMissingError{
					CosmWasmPoolType: domain.CosmWasmPoolAlloyTransmuter,
					PoolId:           pool.GetId(),
				}
			}

			return &routableAlloyTransmuterPoolImpl{
				ChainPool:           cosmwasmPool,
				AlloyTransmuterData: model.Data.AlloyTransmuter,
				Balances:            balances,
				TokenInDenom:        tokenInDenom,
				TokenOutDenom:       tokenOutDenom,
				TakerFee:            takerFee,
				SpreadFactor:        spreadFactor,
				LiquidityCap:        liquidityCap,
				Statuses:            cosmWasmPoolsParams.TransmuterStatuses,
			}, nil
		}

		_, isOrderbookCodeId := cosmWasmPoolsParams.Config.OrderbookCodeIDs[cosmwasmPool.CodeId]
		if isOrderbookCodeId && model.IsOrderbook() {
			if model.Data.Orderbook == nil {
				return nil, domain.CosmWasmPoolDataMissingError{
					CosmWasmPoolType: domain.CosmWasmPoolOrderbook,
					PoolId:           pool.GetId(),
				}
			}

			return &routableOrderbookPoolImpl{
				ChainPool:     cosmwasmPool,
				Balances:      balances,
				TokenOutDenom: tokenOutDenom,
				TakerFee:      takerFee,
				SpreadFactor:  spreadFactor,
				LiquidityCap:  liquidityCap,
				OrderbookData: model.Data.Orderbook,
			}, nil
		}
	}

	return nil, domain.UnsupportedCosmWasmPoolError{
		PoolId: cosmwasmPool.PoolId,
	}
}
