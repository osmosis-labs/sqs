package usecase

import (
	"context"
	"errors"
	"testing"

	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/osmosis-labs/osmosis/osmomath"
	"github.com/osmosis-labs/sqs/domain"
	"github.com/osmosis-labs/sqs/domain/mocks"
	ingesttypes "github.com/osmosis-labs/sqs/ingest/types"
	"github.com/osmosis-labs/sqs/log"
	"github.com/osmosis-labs/sqs/router/usecase/route"
	"github.com/stretchr/testify/require"
)

// The first two pools can fill the whole trade. The third is cheapest at
// half size, but fails above that. Both rankings use pool 1.
func TestSplitReusesRankingAndOverlappingRoutes(t *testing.T) {
	for _, exactIn := range []bool{true, false} {
		ctx := t.Context()
		token := sdk.NewInt64Coin("utoken", 1000)
		var routes route.RouteImpls
		for id := 1; id <= 3; id++ {
			calls := map[int64]int{}
			calculate := func(_ context.Context, coin sdk.Coin) (sdk.Coin, error) {
				amount := coin.Amount.Int64()
				calls[amount]++
				if calls[amount] > 1 {
					t.Errorf("exactIn=%t pool %d evaluated amount %d twice", exactIn, id, amount)
				}
				if id == 3 && amount > 500 {
					return sdk.Coin{}, errors.New("partial capacity")
				}
				rate := int64(id)
				if id == 3 {
					rate = 0
				}
				if exactIn {
					rate = 4 - rate
				} else {
					rate++
				}
				return sdk.NewInt64Coin("uother", amount*rate), nil
			}
			pool := &mocks.MockRoutablePool{
				ID:                             uint64(id),
				TakerFee:                       osmomath.ZeroDec(),
				TokenOutDenom:                  "uother",
				CalculateTokenOutByTokenInFunc: calculate,
				CalculateTokenInByTokenOutFunc: calculate,
			}
			routes = append(routes, route.RouteImpl{Pools: []domain.RoutablePool{pool}})
		}
		router := routerUseCaseImpl{logger: &log.NoOpLogger{}, poolsUsecase: &mocks.PoolsUsecaseMock{
			GetRoutesFromCandidatesFunc: func(ingesttypes.CandidateRoutes, string, string) ([]route.RouteImpl, error) { return routes, nil },
		}}
		if exactIn {
			_, ranking, err := router.rankRoutesByDirectQuoteOutGivenIn(ctx, ingesttypes.CandidateRoutes{}, token, "uother", 2, nil)
			require.NoError(t, err)
			quote, err := getBestSplitQuote(ctx, ranking, token, 2)
			require.NoError(t, err)
			require.Equal(t, int64(3500), quote.GetAmountOut().Amount.Int64())
		} else {
			_, ranking, err := router.rankRoutesByDirectQuoteInGivenOut(ctx, ingesttypes.CandidateRoutes{}, token, "uother", 2, nil)
			require.NoError(t, err)
			quote, err := getBestSplitQuoteInGivenOut(ctx, ranking, token, 2)
			require.NoError(t, err)
			require.Equal(t, int64(1500), quote.GetAmountIn().Amount.Int64())
		}
	}
}

func TestExactOutRequotesOnlyAdjustedLeg(t *testing.T) {
	var routes []route.RouteImpl
	var calls []int64
	for id := range 2 {
		pool := &mocks.MockRoutablePool{ID: uint64(id + 1), TakerFee: osmomath.ZeroDec(), CalculateTokenInByTokenOutFunc: func(_ context.Context, coin sdk.Coin) (sdk.Coin, error) {
			amount := coin.Amount.Int64()
			calls = append(calls, amount)
			return sdk.NewInt64Coin("uin", amount*amount), nil
		}}
		routes = append(routes, route.RouteImpl{Pools: []domain.RoutablePool{pool}})
	}
	out := sdk.NewInt64Coin("uout", 101)
	quote, err := getSplitQuoteInGivenOut(t.Context(), routes, out, newSplitCache(out, &routeRanking{routes: routes}, 0, false))
	require.NoError(t, err)
	require.Equal(t, int64(50*50+51*51), quote.GetAmountIn().Amount.Int64())
	require.Len(t, calls, 21)
	require.Equal(t, int64(51), calls[20])
}
