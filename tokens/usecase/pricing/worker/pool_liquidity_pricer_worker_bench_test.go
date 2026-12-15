package worker_test

import (
	"testing"

	"github.com/osmosis-labs/osmosis/osmomath"
	"github.com/osmosis-labs/sqs/domain"
	"github.com/osmosis-labs/sqs/log"
	"github.com/osmosis-labs/sqs/router/usecase/routertesting"
	"github.com/osmosis-labs/sqs/tokens/usecase/pricing/worker"
)

func BenchmarkPoolLiquidityPricerOnPricingUpdateMainnet(b *testing.B) {
	s := PoolLiquidityComputeWorkerSuite{}
	s.SetT(&testing.T{})
	state := s.SetupMainnetState()
	uc := s.SetupRouterAndPoolsUsecase(state, routertesting.WithLoggerDisabled())
	block := domain.BlockPoolMetadata{
		PoolIDs:               map[uint64]struct{}{},
		UpdatedDenoms:         map[string]struct{}{},
		DenomPoolLiquidityMap: domain.DenomPoolLiquidityMap{},
	}
	prices := domain.PricesResult{}
	for denom, metadata := range state.PoolDenomsMetaData {
		block.UpdatedDenoms[denom] = struct{}{}
		prices[denom] = map[string]domain.PriceResult{USDC: domain.NewPriceResult(metadata.Price, nil)}
	}
	for _, pool := range state.Pools {
		id := pool.GetId()
		block.PoolIDs[id] = struct{}{}
		for _, coin := range pool.GetSQSPoolModel().Balances {
			data := block.DenomPoolLiquidityMap[coin.Denom]
			if data.Pools == nil {
				data.Pools = map[uint64]osmomath.Int{}
				data.TotalLiquidity = osmomath.ZeroInt()
			}
			data.Pools[id] = coin.Amount
			data.TotalLiquidity = data.TotalLiquidity.Add(coin.Amount)
			block.DenomPoolLiquidityMap[coin.Denom] = data
		}
	}
	pricer := worker.NewLiquidityPricer(USDC, uc.Tokens.GetChainScalingFactorByDenomMut)
	w := worker.NewPoolLiquidityWorker(uc.Tokens, uc.Tokens, uc.Pools, pricer, &log.NoOpLogger{})
	for b.Loop() {
		if err := w.OnPricingUpdate(b.Context(), 1, block, prices, USDC); err != nil {
			b.Fatal(err)
		}
	}
}
