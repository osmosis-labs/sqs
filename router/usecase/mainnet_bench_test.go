package usecase_test

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"sync"
	"testing"

	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/osmosis-labs/sqs/domain"
	"github.com/osmosis-labs/sqs/router/usecase/routertesting"
)

// Each operation searches the entire token registry, including unroutable denoms.
func BenchmarkCandidateRoutesMainnet(b *testing.B) {
	s := RouterTestSuite{}
	s.SetT(&testing.T{})
	state := s.SetupMainnetState()
	denoms := slices.Sorted(maps.Keys(state.TokensMetadata))
	finder := s.SetupRouterAndPoolsUsecase(state, routertesting.WithLoggerDisabled()).CandidateRouteSearcher
	in := sdk.NewInt64Coin(USDC, 10_000_000)
	for _, minLiq := range []uint64{0, 1000} {
		b.Run(fmt.Sprintf("minLiq=%d", minLiq), func(b *testing.B) {
			opts := domain.CandidateRouteSearchOptions{
				MaxRoutes:           20,
				MaxPoolsPerRoute:    4,
				MinPoolLiquidityCap: minLiq,
				PoolFiltersAnyOf:    []domain.CandidateRoutePoolFiltrerCb{domain.ShouldSkipOrderbookPool},
			}
			for b.Loop() {
				for _, denom := range denoms {
					if _, err := finder.FindCandidateRoutesOutGivenIn(b.Context(), in, denom, opts); err != nil {
						b.Fatal(err)
					}
				}
			}
		})
	}
}

func BenchmarkGetOptimalQuoteOutGivenInMainnet(b *testing.B) {
	s := RouterTestSuite{}
	s.SetT(&testing.T{})
	state := s.SetupMainnetState()
	pairs := []struct {
		in  sdk.Coin
		out string
	}{
		{sdk.NewInt64Coin(UOSMO, 1_000_000), ATOM},
		{sdk.NewInt64Coin(USDC, 10_000_000), UOSMO},
		{sdk.NewInt64Coin(ATOM, 1_000_000), USDC},
	}
	for _, cached := range []bool{false, true} {
		cfg := routertesting.DefaultRouterConfig
		cfg.RouteCacheEnabled = cached
		cfg.RankedRouteCacheExpirySeconds = 3600
		cfg.CandidateRouteCacheExpirySeconds = 3600
		router := s.SetupRouterAndPoolsUsecase(state, routertesting.WithLoggerDisabled(), routertesting.WithRouterConfig(cfg)).Router
		for _, workers := range []int{1, 10} {
			b.Run(fmt.Sprintf("cached=%t/workers=%d", cached, workers), func(b *testing.B) {
				ctx := context.Background()
				quote := func(i int) {
					pair := pairs[i%len(pairs)]
					if _, err := router.GetOptimalQuoteOutGivenIn(ctx, pair.in, pair.out); err != nil {
						b.Error(err)
					}
				}
				for i := range pairs {
					quote(i)
				}
				b.ResetTimer()
				if workers == 1 {
					for i := range b.N {
						quote(i)
					}
					return
				}
				var wg sync.WaitGroup
				for worker := range workers {
					wg.Go(func() {
						for i := worker; i < b.N; i += workers {
							quote(i)
						}
					})
				}
				wg.Wait()
			})
		}
	}
}
