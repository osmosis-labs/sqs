package usecase_test

import (
	"context"
	"maps"
	"slices"
	"testing"

	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/osmosis-labs/osmosis/osmomath"
	"github.com/osmosis-labs/sqs/domain"
	"github.com/osmosis-labs/sqs/domain/mvc"
	sqsatomic "github.com/osmosis-labs/sqs/domain/sync/atomic"
	ingesttypes "github.com/osmosis-labs/sqs/ingest/types"
	"github.com/osmosis-labs/sqs/log"
	"github.com/osmosis-labs/sqs/router/repository"
	"github.com/osmosis-labs/sqs/router/usecase"
	"github.com/osmosis-labs/sqs/router/usecase/routertesting"
)

var (
	pricingConfig = routertesting.DefaultPricingConfig
	noOpLogger    = &log.NoOpLogger{}

	one = osmomath.OneInt()
)

// TestCandidateRouteSearcher is a happy path test case of the candidate route search algorithm.
// For every token pair, it finds the candidate routes and validates that the routes are within the configured bounds.
// That is, that the number of routes are non-zero, less than or equal to the max number of routes.
// Additionally, for every route, the test validates that the denoms are indeed present in the pool denoms of each pool.
// Lastly, that the number of pools in route is less than or equal to the max number of pools per route and greater than zero
// while also above the minimum pool liquidity cap.
func (s *RouterTestSuite) TestCandidateRouteSearcherOutGivenIn_HappyPath() {

	mainnetState := s.SetupMainnetState()

	usecase := s.SetupRouterAndPoolsUsecase(mainnetState)

	tests := []struct {
		name          string
		tokenIn       sdk.Coin
		tokenOutDenom string
		uniquePoolIDs map[uint64]struct{}
		routes        int
	}{
		{
			name:          "UOSMO -> USDT",
			tokenIn:       sdk.NewCoin(UOSMO, one),
			tokenOutDenom: USDT,
			routes:        20,
			uniquePoolIDs: map[uint64]struct{}{
				1066: {},
				1077: {},
				1078: {},
				1079: {},
				1081: {},
				1094: {},
				1110: {},
				1133: {},
				1134: {},
				1135: {},
				1159: {},
				1189: {},
				1205: {},
				1220: {},
				1221: {},
				1261: {},
				1263: {},
				1265: {},
				1279: {},
				1281: {},
				1399: {},
				1400: {},
				1464: {},
				1477: {},
				1895: {},
			},
		},
		{
			name:          "UMEE -> AKT",
			tokenIn:       sdk.NewCoin(UMEE, one),
			tokenOutDenom: AKT,
			routes:        20,
			uniquePoolIDs: map[uint64]struct{}{
				1077: {},
				1078: {},
				1079: {},
				1093: {},
				1104: {},
				1110: {},
				1135: {},
				1205: {},
				1220: {},
				1221: {},
				1263: {},
				1265: {},
				1301: {},
				1368: {},
				1400: {},
				1464: {},
				1480: {},
				3:    {},
				4:    {},
				641:  {},
				643:  {},
			},
		},
		{
			name:          "ALLBTC -> USDC",
			tokenIn:       sdk.NewCoin(ALLBTC, one),
			tokenOutDenom: USDC,
			routes:        20,
			uniquePoolIDs: map[uint64]struct{}{
				1221: {},
				1253: {},
				1263: {},
				1264: {},
				1268: {},
				1277: {},
				1278: {},
				1422: {},
				1433: {},
				1434: {},
				1435: {},
				1436: {},
				1437: {},
				1440: {},
				1441: {},
				1464: {},
				1490: {},
				1705: {},
				1868: {},
				1904: {},
				1930: {},
				1942: {},
			},
		},
		{
			name:          "ALLBTC -> TIA",
			tokenIn:       sdk.NewCoin(ALLBTC, one),
			tokenOutDenom: TIA,
			routes:        20,
			uniquePoolIDs: map[uint64]struct{}{
				1247: {},
				1248: {},
				1249: {},
				1321: {},
				1347: {},
				1433: {},
				1434: {},
				1436: {},
				1437: {},
				1478: {},
				1579: {},
				1868: {},
				1904: {},
				1942: {},
			},
		},
	}

	for _, tc := range tests {
		s.T().Run(tc.name, func(t *testing.T) {

			routerConfig := usecase.Router.GetConfig()
			candidateRouteOptions := domain.CandidateRouteSearchOptions{
				MaxRoutes:           routerConfig.MaxRoutes,
				MaxPoolsPerRoute:    routerConfig.MaxPoolsPerRoute,
				MinPoolLiquidityCap: routerConfig.MinPoolLiquidityCap,
			}

			expectedMinPoolLiquidityCapInt := osmomath.NewInt(int64(routerConfig.MinPoolLiquidityCap))

			// System under test
			candidateRoutes, err := usecase.CandidateRouteSearcher.FindCandidateRoutesOutGivenIn(context.Background(), tc.tokenIn, tc.tokenOutDenom, candidateRouteOptions)
			s.Require().NoError(err)
			s.requireInGivenOutMirrors(usecase.CandidateRouteSearcher, tc.tokenIn, tc.tokenOutDenom, candidateRouteOptions, candidateRoutes)

			// Validate that number of routes found is equal to the expected number of routes.
			s.Require().Equal(len(candidateRoutes.Routes), tc.routes)
			// Validate that the number of routes found is less than or equal to the max number of routes.
			s.Require().LessOrEqual(len(candidateRoutes.Routes), candidateRouteOptions.MaxRoutes)
			// Validate that the unieque pools is equal to the expected unique pool IDs.
			s.Require().Equal(candidateRoutes.UniquePoolIDs, tc.uniquePoolIDs)

			// Validate each route and its pools to be within he configured bounds.
			for _, route := range candidateRoutes.Routes {
				// Validate that the route is non-empty.
				s.Require().Greater(len(route.Pools), 0)
				// Validate that the route is less than or equal to the max number of pools per route.
				s.Require().LessOrEqual(len(route.Pools), candidateRouteOptions.MaxPoolsPerRoute)

				curTokenInDenom := tc.tokenIn.Denom

				for _, pool := range route.Pools {
					// Validate that the pool ID is in the unique pool IDs.
					s.Require().Contains(candidateRoutes.UniquePoolIDs, pool.ID)

					// Validate that the pool ID is in the pools above min liquidity.
					poolInRoute, err := usecase.Pools.GetPool(pool.ID)
					s.Require().NoError(err)

					cosmwasmModel := poolInRoute.GetSQSPoolModel().CosmWasmPoolModel
					isOrderbook := cosmwasmModel != nil && cosmwasmModel.IsOrderbook()
					// Note: canonical order books are injected into routes, completely ignoring liquidity caps
					// so we don't need to check for liquidity caps for canonical order books
					if !isOrderbook {
						s.Require().True(poolInRoute.GetPoolLiquidityCap().GTE(expectedMinPoolLiquidityCapInt), "poolID: %d, expectedMinPoolLiquidityCapInt: %s, poolInRoute.GetPoolLiquidityCap(): %s", pool.ID, expectedMinPoolLiquidityCapInt, poolInRoute.GetPoolLiquidityCap())
					}

					// Pool contains token in
					poolDenoms := poolInRoute.GetPoolDenoms()
					s.Require().True(slices.Contains(poolDenoms, curTokenInDenom))

					// Pool contains token out
					tokenOut := pool.TokenOutDenom
					s.Require().True(slices.Contains(poolInRoute.GetPoolDenoms(), tokenOut))

					// Change tokenInDenom to tokenOutDenom for the next iteration
					curTokenInDenom = tokenOut
				}

				// Validate that the resulting token out denom equals to the one set by the test
				// Note that we set he curTokenInDenom to the tokenOutDenom of the last pool in the route
				s.Require().Equal(tc.tokenOutDenom, curTokenInDenom)
			}
		})
	}
}

// This test validates that the skip pool candidate route option works as intended
// by setting up a test between OSMO and ATOM and excluding pool ID 1 via an option filter.
func (s *RouterTestSuite) TestCandidateRouteSearcherOutGivenIn_SkipPoolOption() {
	mainnetState := s.SetupMainnetState()

	usecase := s.SetupRouterAndPoolsUsecase(mainnetState)

	oneOSMOIn := sdk.NewCoin(UOSMO, defaultAmount)

	routerConfig := usecase.Router.GetConfig()
	candidateRouteOptions := domain.CandidateRouteSearchOptions{
		MaxRoutes:           routerConfig.MaxRoutes,
		MaxPoolsPerRoute:    routerConfig.MaxPoolsPerRoute,
		MinPoolLiquidityCap: routerConfig.MinPoolLiquidityCap,
	}

	// OSMO/ATOM pool
	const expectedPoolID = uint64(1)

	// System under test #1
	candidateRoutes, err := usecase.CandidateRouteSearcher.FindCandidateRoutesOutGivenIn(context.Background(), oneOSMOIn, ATOM, candidateRouteOptions)
	s.Require().NoError(err)
	s.requireInGivenOutMirrors(usecase.CandidateRouteSearcher, oneOSMOIn, ATOM, candidateRouteOptions, candidateRoutes)

	// Contains default pool ID
	didFindExpectedPoolID := foundExpectedPoolID(expectedPoolID, candidateRoutes.Routes)

	s.Require().True(didFindExpectedPoolID)

	// Now, add a filter
	candidateRoutePoolIDFilter := domain.CandidateRoutePoolIDFilterOptionCb{
		PoolIDsToSkip: map[uint64]struct{}{
			expectedPoolID: {},
		},
	}

	candidateRouteOptions.PoolFiltersAnyOf = []domain.CandidateRoutePoolFiltrerCb{
		candidateRoutePoolIDFilter.ShouldSkipPool,
	}

	// System under test #2
	candidateRoutes, err = usecase.CandidateRouteSearcher.FindCandidateRoutesOutGivenIn(context.Background(), oneOSMOIn, ATOM, candidateRouteOptions)
	s.Require().NoError(err)
	s.requireInGivenOutMirrors(usecase.CandidateRouteSearcher, oneOSMOIn, ATOM, candidateRouteOptions, candidateRoutes)

	didFindExpectedPoolID = foundExpectedPoolID(expectedPoolID, candidateRoutes.Routes)
	s.Require().False(didFindExpectedPoolID)
}

// requireInGivenOutMirrors checks that the in given out search for the same coin and denom finds
// the out given in routes with each pool's token in and token out swapped, which is how it is
// defined, so that the out given in tests cover both directions.
func (s *RouterTestSuite) requireInGivenOutMirrors(searcher domain.CandidateRouteSearcher, coin sdk.Coin, denom string, options domain.CandidateRouteSearchOptions, outGivenIn ingesttypes.CandidateRoutes) {
	inGivenOut, err := searcher.FindCandidateRoutesInGivenOut(context.Background(), coin, denom, options)
	s.Require().NoError(err)

	s.Require().Equal(outGivenIn.UniquePoolIDs, inGivenOut.UniquePoolIDs)
	s.Require().Equal(outGivenIn.ContainsCanonicalOrderbook, inGivenOut.ContainsCanonicalOrderbook)
	s.Require().Len(inGivenOut.Routes, len(outGivenIn.Routes))
	for i, route := range outGivenIn.Routes {
		s.Require().Equal(route.IsCanonicalOrderboolRoute, inGivenOut.Routes[i].IsCanonicalOrderboolRoute)
		s.Require().Len(inGivenOut.Routes[i].Pools, len(route.Pools))
		for j, pool := range route.Pools {
			s.Require().Equal(ingesttypes.CandidatePool{ID: pool.ID, TokenInDenom: pool.TokenOutDenom, TokenOutDenom: pool.TokenInDenom}, inGivenOut.Routes[i].Pools[j])
		}
	}
}

// foundExpectedPoolID returns true if at least one route contains a one-hop route with the expected pool ID.
func foundExpectedPoolID(expectedPoolID uint64, routes []ingesttypes.CandidateRoute) bool {
	for _, route := range routes {
		routePools := route.Pools

		for _, pool := range routePools {
			if pool.ID == expectedPoolID {
				return true
			}
		}
	}

	return false
}

// This test validates that pools listed in the router config's excluded pool IDs
// are never returned by the candidate route search, without any per-call pool filter option.
// In-given-out search reuses the out-given-in search, so one direction covers both.
func (s *RouterTestSuite) TestCandidateRouteSearcher_ExcludedPoolIDs() {
	mainnetState := s.SetupMainnetState()

	// OSMO/ATOM pool
	const excludedPoolID = uint64(1)

	routerConfig := routertesting.DefaultRouterConfig
	routerConfig.ExcludedPoolIDs = []uint64{excludedPoolID}

	defaultUsecase := s.SetupRouterAndPoolsUsecase(mainnetState)
	excludingUsecase := s.SetupRouterAndPoolsUsecase(mainnetState, routertesting.WithRouterConfig(routerConfig))

	candidateRouteOptions := domain.CandidateRouteSearchOptions{
		MaxRoutes:           routerConfig.MaxRoutes,
		MaxPoolsPerRoute:    routerConfig.MaxPoolsPerRoute,
		MinPoolLiquidityCap: routerConfig.MinPoolLiquidityCap,
	}

	oneOSMO := sdk.NewCoin(UOSMO, defaultAmount)

	// Without the exclusion, the pool is a candidate.
	candidateRoutes, err := defaultUsecase.CandidateRouteSearcher.FindCandidateRoutesOutGivenIn(context.Background(), oneOSMO, ATOM, candidateRouteOptions)
	s.Require().NoError(err)
	s.Require().True(foundExpectedPoolID(excludedPoolID, candidateRoutes.Routes))

	// System under test.
	candidateRoutes, err = excludingUsecase.CandidateRouteSearcher.FindCandidateRoutesOutGivenIn(context.Background(), oneOSMO, ATOM, candidateRouteOptions)
	s.Require().NoError(err)
	s.Require().NotEmpty(candidateRoutes.Routes)
	s.Require().False(foundExpectedPoolID(excludedPoolID, candidateRoutes.Routes))
}

// Validates that a transmuter reported as paused by its contract is never returned by the candidate route search,
// and is a candidate again once the contract reports it active.
func (s *RouterTestSuite) TestCandidateRouteSearcher_InactiveTransmuter() {
	mainnetState := s.SetupMainnetState()

	// OSMO/ATOM pool. The status is keyed by pool ID, so any pool stands in for a transmuter.
	const pausedPoolID = uint64(1)

	routerRepository := routerrepo.New(&log.NoOpLogger{})
	routerRepository.SetCandidateRouteSearchData(mainnetState.CandidateRouteSearchData)

	statuses := domain.NewTransmuterStatuses()
	finder := usecase.NewCandidateRouteFinder(routerRepository, nil, &log.NoOpLogger{}).WithTransmuterStatuses(statuses)

	candidateRouteOptions := domain.CandidateRouteSearchOptions{
		MaxRoutes:           routertesting.DefaultRouterConfig.MaxRoutes,
		MaxPoolsPerRoute:    routertesting.DefaultRouterConfig.MaxPoolsPerRoute,
		MinPoolLiquidityCap: routertesting.DefaultRouterConfig.MinPoolLiquidityCap,
	}
	oneOSMO := sdk.NewCoin(UOSMO, defaultAmount)

	statuses.SetActive(pausedPoolID, true)
	candidateRoutes, err := finder.FindCandidateRoutesOutGivenIn(context.Background(), oneOSMO, ATOM, candidateRouteOptions)
	s.Require().NoError(err)
	s.Require().True(foundExpectedPoolID(pausedPoolID, candidateRoutes.Routes))

	// System under test.
	statuses.SetActive(pausedPoolID, false)
	candidateRoutes, err = finder.FindCandidateRoutesOutGivenIn(context.Background(), oneOSMO, ATOM, candidateRouteOptions)
	s.Require().NoError(err)
	s.Require().NotEmpty(candidateRoutes.Routes)
	s.Require().False(foundExpectedPoolID(pausedPoolID, candidateRoutes.Routes))
}

// Check early exits, a binding queue limit, and parity with an unbounded search.
func (s *RouterTestSuite) TestCandidateRouteSearcher_QueuedPathBound() {
	mainnetState := s.SetupMainnetState()
	mainnetUsecase := s.SetupRouterAndPoolsUsecase(mainnetState)

	candidateRouteOptions := domain.CandidateRouteSearchOptions{
		MaxRoutes:           20,
		MaxPoolsPerRoute:    4,
		MinPoolLiquidityCap: 0,
		PoolFiltersAnyOf:    []domain.CandidateRoutePoolFiltrerCb{domain.ShouldSkipOrderbookPool},
	}
	tenUSDC := sdk.NewCoin(USDC, osmomath.NewInt(10_000_000))

	// No final pool exists for this token.
	const bound = 1_000
	routes, queuedPaths, capped, err := usecase.FindCandidateRoutesOutGivenInWithBound(context.Background(), mainnetUsecase.CandidateRouteSearcher, tenUSDC, "unroutable", candidateRouteOptions, bound)
	s.Require().NoError(err)
	s.Require().Empty(routes)
	s.Require().Zero(queuedPaths)
	s.Require().False(capped)

	// This target has an eligible pool, but its component is disconnected from USDC.
	isolated := domain.CandidatePoolWrapper{ID: 100_000, PoolDenoms: []string{"uisolated", "uother"}, PoolLiquidityCap: sqsatomic.NewUint64(1)}
	mainnetState.CandidateRouteSearchData["uisolated"] = &domain.CandidateRouteDenomData{SortedPools: []domain.CandidatePoolWrapper{isolated}}
	holder := routerrepo.New(noOpLogger)
	holder.SetCandidateRouteSearchData(mainnetState.CandidateRouteSearchData)
	finder := usecase.NewCandidateRouteFinder(holder, nil, noOpLogger)
	routes, queuedPaths, capped, err = usecase.FindCandidateRoutesOutGivenInWithBound(context.Background(), finder, tenUSDC, "uisolated", candidateRouteOptions, bound)
	s.Require().NoError(err)
	s.Require().Empty(routes)
	s.Require().Equal(bound, queuedPaths)
	s.Require().True(capped)

	// A search whose request is gone stops with the context's error.
	cancelledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	_, _, _, err = usecase.FindCandidateRoutesOutGivenInWithBound(cancelledCtx, mainnetUsecase.CandidateRouteSearcher, tenUSDC, "unroutable", candidateRouteOptions, bound)
	s.Require().ErrorIs(err, context.Canceled)

	// Routable tokens find the same routes with the default bound as without one. These searches
	// also reuse the nodes slices of the earlier searches, including the bounded one.
	previousBound := usecase.SetMaxCandidateRouteSearchPaths(1 << 30)
	unbounded := map[string]ingesttypes.CandidateRoutes{}
	for _, denom := range routertesting.MainnetDenoms {
		candidateRoutes, err := mainnetUsecase.CandidateRouteSearcher.FindCandidateRoutesOutGivenIn(context.Background(), tenUSDC, denom, candidateRouteOptions)
		s.Require().NoError(err)
		unbounded[denom] = candidateRoutes
	}
	usecase.SetMaxCandidateRouteSearchPaths(previousBound)

	for _, denom := range routertesting.MainnetDenoms {
		candidateRoutes, err := mainnetUsecase.CandidateRouteSearcher.FindCandidateRoutesOutGivenIn(context.Background(), tenUSDC, denom, candidateRouteOptions)
		s.Require().NoError(err)
		s.Require().Equal(unbounded[denom], candidateRoutes, denom)
	}
}

// TestCandidateRouteSearcherInGivenOut_FirstPoolCapacity checks the first pool balance check of the exact-out search:
// a pool holding a split share of the token out is kept, an alloy transmuter is checked for the token out balance
// unless the token out is its alloyed LP share, and the pools of a route stay ordered from the token out side.
func (s *RouterTestSuite) TestCandidateRouteSearcherInGivenOut_FirstPoolCapacity() {
	const out, mid, in = "uout", "umid", "uinn"
	pool := func(id uint64, denoms []string, balances sdk.Coins, alloyedDenom string) domain.CandidatePoolWrapper {
		return domain.CandidatePoolWrapper{
			ID: id, PoolDenoms: denoms, Balances: balances, PoolLiquidityCap: sqsatomic.NewUint64(1_000_000),
			IsAlloyTransmuter: alloyedDenom != "", AlloyedDenom: alloyedDenom,
		}
	}
	tokenOut := sdk.NewCoin(out, osmomath.NewInt(100))

	find := func(pools map[string][]domain.CandidatePoolWrapper, maxSplitRoutes int) [][]uint64 {
		holder := routerrepo.New(noOpLogger)
		data := map[string]*domain.CandidateRouteDenomData{}
		for denom, p := range pools {
			data[denom] = &domain.CandidateRouteDenomData{SortedPools: p}
		}
		holder.SetCandidateRouteSearchData(data)
		options := domain.CandidateRouteSearchOptions{MaxRoutes: 5, MaxPoolsPerRoute: 3, MaxSplitRoutes: maxSplitRoutes}
		routes, err := usecase.NewCandidateRouteFinder(holder, nil, noOpLogger).FindCandidateRoutesInGivenOut(context.Background(), tokenOut, in, options)
		if err != nil {
			return nil
		}
		ids := [][]uint64{}
		for _, r := range routes.Routes {
			poolIDs := []uint64{}
			for _, p := range r.Pools {
				poolIDs = append(poolIDs, p.ID)
			}
			ids = append(ids, poolIDs)
		}
		return ids
	}

	// Pool 1 holds 40 of the 100 out, pool 2 links mid to in.
	partial := pool(1, []string{out, mid}, sdk.NewCoins(sdk.NewInt64Coin(out, 40), sdk.NewInt64Coin(mid, 1000)), "")
	link := pool(2, []string{mid, in}, sdk.NewCoins(sdk.NewInt64Coin(mid, 1000), sdk.NewInt64Coin(in, 1000)), "")
	pools := map[string][]domain.CandidatePoolWrapper{out: {partial}, mid: {partial, link}, in: {link}}

	s.Require().Empty(find(pools, 0), "a pool short of the whole amount is skipped when the search has no split share")
	s.Require().Equal([][]uint64{{1, 2}}, find(pools, 3), "kept with its pool order from the token out side")

	// An alloy transmuter holding 10 of the out variant is skipped, but kept when out is its alloyed LP share.
	alloy := func(alloyedDenom string) map[string][]domain.CandidatePoolWrapper {
		t := pool(3, []string{out, in}, sdk.NewCoins(sdk.NewInt64Coin(in, 1000), sdk.NewInt64Coin(out, 10)), alloyedDenom)
		return map[string][]domain.CandidatePoolWrapper{out: {t}, in: {t}}
	}
	s.Require().Empty(find(alloy("other"), 3))
	s.Require().Equal([][]uint64{{3}}, find(alloy(out), 3))
}

// TestCandidateRouteSearcher_ExcludedOutDenoms checks that no route pays out an excluded denom, as the
// token out or at an intermediate hop, in either swap direction, while the denom can still be swapped in.
func (s *RouterTestSuite) TestCandidateRouteSearcher_ExcludedOutDenoms() {
	const retired, mid, other = "uretired", "umid", "uother"
	pool := func(id uint64, a, b string) domain.CandidatePoolWrapper {
		return domain.CandidatePoolWrapper{
			ID: id, PoolDenoms: []string{a, b}, Balances: sdk.NewCoins(sdk.NewInt64Coin(a, 1_000_000), sdk.NewInt64Coin(b, 1_000_000)),
			PoolLiquidityCap: sqsatomic.NewUint64(1_000_000),
		}
	}
	// other <-> retired <-> mid, and a direct other <-> mid pool.
	p1, p2, p3 := pool(1, other, retired), pool(2, retired, mid), pool(3, other, mid)
	holder := routerrepo.New(noOpLogger)
	holder.SetCandidateRouteSearchData(map[string]*domain.CandidateRouteDenomData{
		other: {SortedPools: []domain.CandidatePoolWrapper{p1, p3}}, retired: {SortedPools: []domain.CandidatePoolWrapper{p1, p2}}, mid: {SortedPools: []domain.CandidatePoolWrapper{p2, p3}},
	})
	finder := usecase.NewCandidateRouteFinder(holder, nil, noOpLogger).WithExcludedOutDenoms([]string{retired})
	options := domain.CandidateRouteSearchOptions{MaxRoutes: 5, MaxPoolsPerRoute: 3}
	poolIDs := func(routes ingesttypes.CandidateRoutes, err error) [][]uint64 {
		s.Require().NoError(err)
		ids := [][]uint64{}
		for _, r := range routes.Routes {
			route := []uint64{}
			for _, p := range r.Pools {
				route = append(route, p.ID)
			}
			ids = append(ids, route)
		}
		return ids
	}
	coin := func(denom string) sdk.Coin { return sdk.NewInt64Coin(denom, 100) }

	// The retired denom is never the token out.
	s.Require().Empty(poolIDs(finder.FindCandidateRoutesOutGivenIn(context.Background(), coin(other), retired, options)))
	s.Require().Empty(poolIDs(finder.FindCandidateRoutesInGivenOut(context.Background(), coin(retired), other, options)))
	// Routing other to mid skips the path through the retired denom.
	s.Require().Equal([][]uint64{{3}}, poolIDs(finder.FindCandidateRoutesOutGivenIn(context.Background(), coin(other), mid, options)))
	s.Require().Equal([][]uint64{{3}}, poolIDs(finder.FindCandidateRoutesInGivenOut(context.Background(), coin(mid), other, options)))
	// The retired denom can still be swapped in.
	s.Require().Equal([][]uint64{{1}, {2, 3}}, poolIDs(finder.FindCandidateRoutesOutGivenIn(context.Background(), coin(retired), other, options)))
	s.Require().Equal([][]uint64{{1}, {3, 2}}, poolIDs(finder.FindCandidateRoutesInGivenOut(context.Background(), coin(other), retired, options)))
}

// Only umid can reach the target in one more hop. The dead end comes first
// so enqueuing it would exhaust the budget and hide the valid route.
func (s *RouterTestSuite) TestCandidateRouteSearcher_LastHopPruning() {
	const in, mid, out = "uin", "umid", "uout"
	first := domain.CandidatePoolWrapper{
		ID: 100_000, PoolDenoms: []string{in, "udead", mid}, PoolLiquidityCap: sqsatomic.NewUint64(10),
		Balances: sdk.Coins{sdk.NewInt64Coin(mid, 100), sdk.NewInt64Coin(in, 100)},
	}
	last := domain.CandidatePoolWrapper{ID: ^uint64(0), PoolDenoms: []string{mid, out}, PoolLiquidityCap: sqsatomic.NewUint64(5)}
	holder := routerrepo.New(noOpLogger)
	holder.SetCandidateRouteSearchData(map[string]*domain.CandidateRouteDenomData{
		in:  {SortedPools: []domain.CandidatePoolWrapper{first}},
		mid: {SortedPools: []domain.CandidatePoolWrapper{first, last}},
		out: {SortedPools: []domain.CandidatePoolWrapper{last}},
	})
	finder := usecase.NewCandidateRouteFinder(holder, nil, noOpLogger)
	opts := domain.CandidateRouteSearchOptions{MaxRoutes: 5, MaxPoolsPerRoute: 2}
	token := sdk.NewInt64Coin(in, 100)
	for _, tc := range []struct {
		hops  int
		floor uint64
		want  int
	}{{2, 5, 1}, {1, 5, 0}, {2, 6, 0}, {2, 5, 1}} {
		opts.MaxPoolsPerRoute, opts.MinPoolLiquidityCap = tc.hops, tc.floor
		routes, queued, capped, err := usecase.FindCandidateRoutesOutGivenInWithBound(s.T().Context(), finder, token, out, opts, 1)
		s.Require().NoError(err)
		s.Require().Len(routes, tc.want)
		s.Require().Equal(tc.want, queued)
		s.Require().False(capped)
	}
}

// Hide the optional reverse index to exercise the original breadth-first
// search against exactly the same published pool lists.
func (s *RouterTestSuite) TestCandidateRouteSearcher_MainnetIndexParity() {
	state := s.SetupMainnetState()
	repo := routerrepo.New(noOpLogger)
	repo.SetCandidateRouteSearchData(state.CandidateRouteSearchData)
	plain := struct {
		mvc.CandidateRouteSearchDataHolder
	}{repo}
	excluded := routertesting.DefaultRouterConfig.ExcludedPoolIDs
	reference := usecase.NewCandidateRouteFinder(plain, excluded, noOpLogger)
	indexed := usecase.NewCandidateRouteFinder(repo, excluded, noOpLogger)
	token := sdk.NewInt64Coin(USDC, 10_000_000)
	denoms := slices.Sorted(maps.Keys(state.TokensMetadata))
	for _, floor := range []uint64{0, 1000} {
		opts := domain.CandidateRouteSearchOptions{
			MaxRoutes: 20, MaxPoolsPerRoute: 4, MinPoolLiquidityCap: floor,
			PoolFiltersAnyOf: []domain.CandidateRoutePoolFiltrerCb{domain.ShouldSkipOrderbookPool},
		}
		for _, denom := range denoms {
			want, err := reference.FindCandidateRoutesOutGivenIn(s.T().Context(), token, denom, opts)
			s.Require().NoError(err)
			got, err := indexed.FindCandidateRoutesOutGivenIn(s.T().Context(), token, denom, opts)
			s.Require().NoError(err)
			s.Require().Equalf(want, got, "target %s, floor %d", denom, floor)
		}
	}
}

func (s *RouterTestSuite) TestCandidateRouteSearcher_FourHopFrontier() {
	data := make(map[string]*domain.CandidateRouteDenomData)
	add := func(id uint64, from, to string) {
		pool := domain.CandidatePoolWrapper{
			ID: id, PoolDenoms: []string{from, to}, PoolLiquidityCap: sqsatomic.NewUint64(1),
			Balances: sdk.Coins{sdk.NewInt64Coin(from, 100)},
		}
		for _, d := range pool.PoolDenoms {
			if data[d] == nil {
				data[d] = &domain.CandidateRouteDenomData{}
			}
			data[d].SortedPools = append(data[d].SortedPools, pool)
		}
	}
	// Dead ends precede the only viable four-hop route at both broad
	// expansions. A small queue should hold just the three useful prefixes.
	for i := range uint64(32) {
		add(100+i, "uin", "udead")
		add(200+i, "uone", "uother")
	}
	add(1, "uin", "uone")
	add(2, "uone", "utwo")
	add(3, "utwo", "uthree")
	add(4, "uthree", "uout")
	repo := routerrepo.New(noOpLogger)
	repo.SetCandidateRouteSearchData(data)
	finder := usecase.NewCandidateRouteFinder(repo, nil, noOpLogger)
	opts := domain.CandidateRouteSearchOptions{MaxRoutes: 2, MaxPoolsPerRoute: 4}
	routes, queued, capped, err := usecase.FindCandidateRoutesOutGivenInWithBound(s.T().Context(), finder, sdk.NewInt64Coin("uin", 10), "uout", opts, 3)
	s.Require().NoError(err)
	s.Require().False(capped)
	s.Require().Equal(3, queued)
	s.Require().Len(routes, 1)
	s.Require().Len(routes[0].Pools, 4)
	for i, pool := range routes[0].Pools {
		s.Require().Equal(uint64(i+1), pool.ID)
	}
}

func (s *RouterTestSuite) TestCandidateRouteSearcher_AsymmetricFinalPool() {
	data := make(map[string]*domain.CandidateRouteDenomData)
	add := func(id uint64, from, to string, symmetric bool) {
		pool := domain.CandidatePoolWrapper{
			ID: id, PoolDenoms: []string{from, to}, PoolLiquidityCap: sqsatomic.NewUint64(1),
			Balances: sdk.Coins{sdk.NewInt64Coin(from, 100)},
		}
		if data[from] == nil {
			data[from] = &domain.CandidateRouteDenomData{}
		}
		data[from].SortedPools = append(data[from].SortedPools, pool)
		if symmetric {
			if data[to] == nil {
				data[to] = &domain.CandidateRouteDenomData{}
			}
			data[to].SortedPools = append(data[to].SortedPools, pool)
		}
	}
	for i := range uint64(32) {
		add(100+i, "uin", "udead", true)
	}
	add(1, "uin", "uone", true)
	add(2, "uone", "utwo", true)
	// Final pool appears only on utwo's forward list, not uout's list.
	add(3, "utwo", "uout", false)
	// Ensure uout has an unrelated eligible pool so search proceeds past the target check.
	add(4, "uother", "uout", true)

	repo := routerrepo.New(noOpLogger)
	repo.SetCandidateRouteSearchData(data)
	finder := usecase.NewCandidateRouteFinder(repo, nil, noOpLogger)
	// MaxRoutes=2 forces the 3-hop probe (which finds 1 route) to fall through to the 4-hop walk.
	opts := domain.CandidateRouteSearchOptions{MaxRoutes: 2, MaxPoolsPerRoute: 4}
	routes, err := finder.FindCandidateRoutesOutGivenIn(s.T().Context(), sdk.NewInt64Coin("uin", 10), "uout", opts)
	s.Require().NoError(err)
	s.Require().Len(routes.Routes, 1)
	s.Require().Len(routes.Routes[0].Pools, 3)
	s.Require().Equal(uint64(1), routes.Routes[0].Pools[0].ID)
	s.Require().Equal(uint64(2), routes.Routes[0].Pools[1].ID)
	s.Require().Equal(uint64(3), routes.Routes[0].Pools[2].ID)
}
