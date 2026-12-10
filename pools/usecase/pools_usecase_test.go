package usecase_test

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/osmosis-labs/osmosis/osmomath"
	"github.com/osmosis-labs/osmosis/v32/ingest/types/cosmwasmpool"
	ingesttypes "github.com/osmosis-labs/sqs/ingest/types"
	"github.com/osmosis-labs/sqs/log"
	"github.com/stretchr/testify/suite"

	sqspassthroughdomain "github.com/osmosis-labs/osmosis/v32/ingest/types/passthroughdomain"
	cosmwasmpoolmodel "github.com/osmosis-labs/osmosis/v32/x/cosmwasmpool/model"
	"github.com/osmosis-labs/osmosis/v32/x/gamm/pool-models/balancer"
	"github.com/osmosis-labs/osmosis/v32/x/gamm/pool-models/stableswap"
	gammtypes "github.com/osmosis-labs/osmosis/v32/x/gamm/types"
	poolmanagertypes "github.com/osmosis-labs/osmosis/v32/x/poolmanager/types"
	cosmwasmdomain "github.com/osmosis-labs/sqs/domain/cosmwasm"

	"github.com/osmosis-labs/sqs/domain"
	"github.com/osmosis-labs/sqs/domain/mocks"
	v1beta1 "github.com/osmosis-labs/sqs/pkg/api/v1beta1"
	api "github.com/osmosis-labs/sqs/pkg/api/v1beta1/pools"
	"github.com/osmosis-labs/sqs/pools/usecase"
	routerrepo "github.com/osmosis-labs/sqs/router/repository"
	"github.com/osmosis-labs/sqs/router/usecase/pools"
	"github.com/osmosis-labs/sqs/router/usecase/route"
	"github.com/osmosis-labs/sqs/router/usecase/routertesting"
	"github.com/osmosis-labs/sqs/sqsutil/datafetchers"
)

type PoolsUsecaseTestSuite struct {
	routertesting.RouterTestHelper
}

const (
	defaultPoolID = uint64(1)
)

var (
	denomOne   = routertesting.DenomOne
	denomTwo   = routertesting.DenomTwo
	denomThree = routertesting.DenomThree
	denomFour  = routertesting.DenomFour
	denomFive  = routertesting.DenomFive

	defaultTakerFee = routertesting.DefaultTakerFee

	defaultAmt0 = routertesting.DefaultAmt0
	defaultAmt1 = routertesting.DefaultAmt1

	defaultPoolLiquidityCap = osmomath.NewInt(100)

	// Default values
	defaultTime  = time.Unix(0, 0)
	defaultError = fmt.Errorf("forced error")

	// Default APR and fee data
	defaultAPRData = sqspassthroughdomain.PoolAPRDataStatusWrap{
		PoolID: defaultPoolID,
		SwapFees: sqspassthroughdomain.PoolDataRange{
			Lower: 0.01,
			Upper: 0.02,
		}}
	defaultFeeData = sqspassthroughdomain.PoolFeesDataStatusWrap{
		PoolID: fmt.Sprintf("%d", defaultPoolID),
	}
)

func TestPoolsUsecaseTestSuite(t *testing.T) {
	suite.Run(t, new(PoolsUsecaseTestSuite))
}

// Validates that candidate routes are correctly converted into routes with all the pool data.
// Check that:
// - pool data is correctly set on routable pools.
// - taker fee is correctly set.
// - token out denom is correctly set.
func (s *PoolsUsecaseTestSuite) TestGetRoutesFromCandidatesOutGivenIn() {
	s.Setup()

	// Setup default chain pool
	poolID := s.PrepareBalancerPoolWithCoins(sdk.NewCoin(denomOne, defaultAmt0), sdk.NewCoin(denomTwo, defaultAmt1))
	balancerPool, err := s.App.GAMMKeeper.GetPool(s.Ctx, poolID)
	s.Require().NoError(err)

	defaultPool := &mocks.MockRoutablePool{
		ChainPoolModel: balancerPool,
		ID:             defaultPoolID,
	}

	validPools := []ingesttypes.PoolI{
		defaultPool,
	}

	// We break the pool by changing the pool type
	// to the wrong type. Note that the default is balancer.
	brokenChainPool := *defaultPool
	brokenChainPool.PoolType = poolmanagertypes.CosmWasm

	cosmWasmPoolsParams := cosmwasmdomain.CosmWasmPoolsParams{
		ScalingFactorGetterCb: domain.UnsetScalingFactorGetterCb,
	}
	_, err = pools.NewRoutablePool(&brokenChainPool, denomOne, denomTwo, defaultTakerFee, cosmWasmPoolsParams)
	// Validate that it is indeed broken.
	s.Require().Error(err)

	validCandidateRoutes := ingesttypes.CandidateRoutes{
		Routes: []ingesttypes.CandidateRoute{
			{
				Pools: []ingesttypes.CandidatePool{
					{
						ID:            defaultPoolID,
						TokenInDenom:  denomOne,
						TokenOutDenom: denomTwo,
					},
				},
			},
		},
	}

	validTakerFeeMap := ingesttypes.TakerFeeMap{
		ingesttypes.DenomPair{
			Denom0: denomOne,
			Denom1: denomTwo,
		}: defaultTakerFee,
	}

	tests := []struct {
		name string

		pools           []ingesttypes.PoolI
		candidateRoutes ingesttypes.CandidateRoutes
		takerFeeMap     ingesttypes.TakerFeeMap
		tokenInDenom    string
		tokenOutDenom   string

		expectedError error

		expectedRoutes []route.RouteImpl
	}{
		{
			name:  "valid conversion of single route",
			pools: validPools,

			candidateRoutes: validCandidateRoutes,
			takerFeeMap:     validTakerFeeMap,

			tokenInDenom:  denomOne,
			tokenOutDenom: denomTwo,

			expectedRoutes: []route.RouteImpl{
				{
					Pools: []domain.RoutablePool{
						s.newRoutablePool(defaultPool, denomOne, denomTwo, defaultTakerFee),
					},
				},
			},
		},
		{
			name:  "no taker fee - use default",
			pools: validPools,

			candidateRoutes: validCandidateRoutes,

			// empty map
			takerFeeMap: ingesttypes.TakerFeeMap{},

			tokenInDenom:  denomOne,
			tokenOutDenom: denomTwo,

			expectedRoutes: []route.RouteImpl{
				{
					Pools: []domain.RoutablePool{
						s.newRoutablePool(defaultPool, denomOne, denomTwo, ingesttypes.DefaultTakerFee),
					},
				},
			},
		},
		{
			name:  "error: no pool in state",
			pools: []ingesttypes.PoolI{},

			candidateRoutes: validCandidateRoutes,

			// empty map
			takerFeeMap: validTakerFeeMap,

			tokenInDenom:  denomOne,
			tokenOutDenom: denomTwo,

			expectedError: domain.PoolNotFoundError{
				PoolID: defaultPoolID,
			},
		},
		{
			name:  "broken chain pool is skipped without failing the whole conversion",
			pools: []ingesttypes.PoolI{&brokenChainPool, defaultPool},

			candidateRoutes: validCandidateRoutes,
			takerFeeMap:     validTakerFeeMap,

			tokenInDenom:  denomOne,
			tokenOutDenom: denomTwo,

			expectedRoutes: []route.RouteImpl{
				{
					Pools: []domain.RoutablePool{
						s.newRoutablePool(defaultPool, denomOne, denomTwo, defaultTakerFee),
					},
				},
			},
		},

		// TODO:
		// Valid conversion of single multi-hop route
		// Valid conversion of two routes where one is multi hop
	}

	for _, tc := range tests {
		s.Run(tc.name, func() {
			logger := &log.NoOpLogger{}
			// Create router repository
			routerRepo := routerrepo.New(&log.NoOpLogger{})
			routerRepo.SetTakerFees(tc.takerFeeMap)

			// Create pools use case
			poolsUsecase, err := usecase.NewPoolsUsecase(&domain.PoolsConfig{}, "node-uri-placeholder", routerRepo, domain.UnsetScalingFactorGetterCb, nil, logger)
			s.Require().NoError(err)

			poolsUsecase.StorePools(tc.pools)

			// System under test
			actualRoutes, err := poolsUsecase.GetRoutesFromCandidates(tc.candidateRoutes, tc.tokenInDenom, tc.tokenOutDenom)

			if tc.expectedError != nil {
				s.Require().Error(err)
				s.Require().Equal(tc.expectedError, err)
				return
			}

			s.Require().NoError(err)

			// Validate routes
			s.Require().Equal(len(tc.expectedRoutes), len(actualRoutes))
			for i, actualRoute := range actualRoutes {
				expectedRoute := tc.expectedRoutes[i]

				// Note: this is only done to be able to use the ValidateRoutePools
				// helper method for validation.
				// Note token in is chosen arbitrarily since it is irrelevant for this test
				tokenIn := sdk.NewCoin(tc.tokenInDenom, osmomath.NewInt(100))
				actualPools, _, _, err := actualRoute.PrepareResultPoolsOutGivenIn(context.TODO(), tokenIn, nil, logger)
				s.Require().NoError(err)
				expectedPools, _, _, err := expectedRoute.PrepareResultPoolsOutGivenIn(context.TODO(), tokenIn, nil, logger)
				s.Require().NoError(err)

				// Validates:
				// 1. Correct pool data
				// 2. Correct taker fee
				// 3. Correct token out denom
				s.ValidateRoutePools(expectedPools, actualPools)
			}
		})
	}
}

// Validates that GetRoutesFromCandidatesInGivenOut assigns each hop the directional taker fee of
// its own (token in, token out) pair.
//
// In-given-out candidate routes are ordered from the output side, so the route's first hop
// outputs the desired token and its token in is the next hop's token out. A lookup keyed by the
// route's starting denom assigns the default or another hop's fee, which misstates exact-out
// amount_in and fee metadata.
func (s *PoolsUsecaseTestSuite) TestGetRoutesFromCandidatesInGivenOut_DirectionalTakerFeePerHop() {
	s.Setup()

	// Pool one: denomOne <> denomTwo. Pool two: denomTwo <> denomThree.
	poolOneID := s.PrepareBalancerPoolWithCoins(sdk.NewCoin(denomOne, defaultAmt0), sdk.NewCoin(denomTwo, defaultAmt1))
	poolOne, err := s.App.GAMMKeeper.GetPool(s.Ctx, poolOneID)
	s.Require().NoError(err)
	poolTwoID := s.PrepareBalancerPoolWithCoins(sdk.NewCoin(denomTwo, defaultAmt0), sdk.NewCoin(denomThree, defaultAmt1))
	poolTwo, err := s.App.GAMMKeeper.GetPool(s.Ctx, poolTwoID)
	s.Require().NoError(err)

	var (
		oneToTwoFee   = osmomath.MustNewDecFromStr("0.001")
		twoToThreeFee = osmomath.MustNewDecFromStr("0.002")
	)

	// Directional fees. The reverse-direction, cross-hop and same-denom pairs are decoys that a
	// wrong lookup would pick up.
	routerRepo := routerrepo.New(&log.NoOpLogger{})
	routerRepo.SetTakerFees(ingesttypes.TakerFeeMap{
		{Denom0: denomOne, Denom1: denomTwo}:     oneToTwoFee,
		{Denom0: denomTwo, Denom1: denomThree}:   twoToThreeFee,
		{Denom0: denomTwo, Denom1: denomOne}:     osmomath.MustNewDecFromStr("0.007"),
		{Denom0: denomThree, Denom1: denomTwo}:   osmomath.MustNewDecFromStr("0.008"),
		{Denom0: denomThree, Denom1: denomThree}: osmomath.MustNewDecFromStr("0.009"),
	})

	poolsUsecase, err := usecase.NewPoolsUsecase(&domain.PoolsConfig{}, "node-uri-placeholder", routerRepo, domain.UnsetScalingFactorGetterCb, nil, &log.NoOpLogger{})
	s.Require().NoError(err)
	poolsUsecase.StorePools([]ingesttypes.PoolI{
		&mocks.MockRoutablePool{ChainPoolModel: poolOne, ID: poolOneID},
		&mocks.MockRoutablePool{ChainPoolModel: poolTwo, ID: poolTwoID},
	})

	// Exact out of denomThree paying denomOne: denomOne -> denomTwo (pool one), then
	// denomTwo -> denomThree (pool two), listed from the output side.
	routes, err := poolsUsecase.GetRoutesFromCandidatesInGivenOut(ingesttypes.CandidateRoutes{
		Routes: []ingesttypes.CandidateRoute{{Pools: []ingesttypes.CandidatePool{
			{ID: poolTwoID, TokenInDenom: denomTwo, TokenOutDenom: denomThree},
			{ID: poolOneID, TokenInDenom: denomOne, TokenOutDenom: denomTwo},
		}}},
	})
	s.Require().NoError(err)
	s.Require().Len(routes, 1)

	routePools := routes[0].GetPools()
	s.Require().Len(routePools, 2)

	s.Require().Equal(poolTwoID, routePools[0].GetId())
	s.Require().Equal(denomTwo, routePools[0].GetTokenInDenom())
	s.Require().Equal(twoToThreeFee.String(), routePools[0].GetTakerFee().String())

	s.Require().Equal(poolOneID, routePools[1].GetId())
	s.Require().Equal(denomOne, routePools[1].GetTokenInDenom())
	s.Require().Equal(oneToTwoFee.String(), routePools[1].GetTakerFee().String())

	// The input denom of the route is the last hop's token in.
	s.Require().Equal(denomOne, routes[0].GetTokenInDenom())
}

// Validates that GetRoutesFromCandidates assigns each hop of an out-given-in route the
// directional taker fee of its own (token in, token out) pair, where a hop's token in is the
// previous hop's token out. A lookup keyed by the route's starting denom charges later hops the
// (start, hop out) pair's fee instead, which misstates exact-in amount_out.
//
// The candidate pools carry only the token out denom, as cached ranked routes do.
func (s *PoolsUsecaseTestSuite) TestGetRoutesFromCandidatesOutGivenIn_DirectionalTakerFeePerHop() {
	s.Setup()

	// Pool one: denomOne <> denomTwo. Pool two: denomTwo <> denomThree.
	poolOneID := s.PrepareBalancerPoolWithCoins(sdk.NewCoin(denomOne, defaultAmt0), sdk.NewCoin(denomTwo, defaultAmt1))
	poolOne, err := s.App.GAMMKeeper.GetPool(s.Ctx, poolOneID)
	s.Require().NoError(err)
	poolTwoID := s.PrepareBalancerPoolWithCoins(sdk.NewCoin(denomTwo, defaultAmt0), sdk.NewCoin(denomThree, defaultAmt1))
	poolTwo, err := s.App.GAMMKeeper.GetPool(s.Ctx, poolTwoID)
	s.Require().NoError(err)

	var (
		oneToTwoFee   = osmomath.MustNewDecFromStr("0.001")
		twoToThreeFee = osmomath.MustNewDecFromStr("0.008")
	)

	// The (start, hop out) pair is the decoy a route-start lookup would pick up for hop two.
	routerRepo := routerrepo.New(&log.NoOpLogger{})
	routerRepo.SetTakerFees(ingesttypes.TakerFeeMap{
		{Denom0: denomOne, Denom1: denomTwo}:   oneToTwoFee,
		{Denom0: denomTwo, Denom1: denomThree}: twoToThreeFee,
		{Denom0: denomOne, Denom1: denomThree}: osmomath.MustNewDecFromStr("0.003"),
	})

	poolsUsecase, err := usecase.NewPoolsUsecase(&domain.PoolsConfig{}, "node-uri-placeholder", routerRepo, domain.UnsetScalingFactorGetterCb, nil, &log.NoOpLogger{})
	s.Require().NoError(err)
	poolsUsecase.StorePools([]ingesttypes.PoolI{
		&mocks.MockRoutablePool{ChainPoolModel: poolOne, ID: poolOneID},
		&mocks.MockRoutablePool{ChainPoolModel: poolTwo, ID: poolTwoID},
	})

	// Exact in of denomOne for denomThree: denomOne -> denomTwo (pool one), then
	// denomTwo -> denomThree (pool two).
	routes, err := poolsUsecase.GetRoutesFromCandidates(ingesttypes.CandidateRoutes{
		Routes: []ingesttypes.CandidateRoute{{Pools: []ingesttypes.CandidatePool{
			{ID: poolOneID, TokenOutDenom: denomTwo},
			{ID: poolTwoID, TokenOutDenom: denomThree},
		}}},
	}, denomOne, denomThree)
	s.Require().NoError(err)
	s.Require().Len(routes, 1)

	routePools := routes[0].GetPools()
	s.Require().Len(routePools, 2)

	s.Require().Equal(poolOneID, routePools[0].GetId())
	s.Require().Equal(oneToTwoFee.String(), routePools[0].GetTakerFee().String())

	s.Require().Equal(poolTwoID, routePools[1].GetId())
	s.Require().Equal(twoToThreeFee.String(), routePools[1].GetTakerFee().String())
}

// Validates that the generalized CosmWasm flag is set per route: a route that follows one through
// a generalized CosmWasm pool must not inherit the flag, or it is dropped from split quotes.
func (s *PoolsUsecaseTestSuite) TestGetRoutesFromCandidates_GeneralizedCosmWasmFlagPerRoute() {
	s.Setup()

	balancerPoolID := s.PrepareBalancerPoolWithCoins(sdk.NewCoin(denomOne, defaultAmt0), sdk.NewCoin(denomTwo, defaultAmt1))
	balancerPool, err := s.App.GAMMKeeper.GetPool(s.Ctx, balancerPoolID)
	s.Require().NoError(err)

	cwPool := s.PrepareCustomTransmuterPoolCustomProject(s.TestAccs[0], []string{denomOne, denomTwo}, "sqs", "scripts")

	poolsUsecase, err := usecase.NewPoolsUsecase(&domain.PoolsConfig{GeneralCosmWasmCodeIDs: []uint64{cwPool.GetCodeId()}}, "node-uri-placeholder", routerrepo.New(&log.NoOpLogger{}), domain.UnsetScalingFactorGetterCb, nil, &log.NoOpLogger{})
	s.Require().NoError(err)
	poolsUsecase.StorePools([]ingesttypes.PoolI{
		&mocks.MockRoutablePool{ChainPoolModel: balancerPool, ID: balancerPoolID},
		&mocks.MockRoutablePool{ChainPoolModel: cwPool.AsSerializablePool(), PoolType: poolmanagertypes.CosmWasm, ID: cwPool.GetId()},
	})

	// Candidate order: generalized CosmWasm route first, balancer route second.
	routes, err := poolsUsecase.GetRoutesFromCandidates(ingesttypes.CandidateRoutes{
		Routes: []ingesttypes.CandidateRoute{
			{Pools: []ingesttypes.CandidatePool{{ID: cwPool.GetId(), TokenOutDenom: denomTwo}}},
			{Pools: []ingesttypes.CandidatePool{{ID: balancerPoolID, TokenOutDenom: denomTwo}}},
		},
	}, denomOne, denomTwo)
	s.Require().NoError(err)
	s.Require().Len(routes, 2)

	s.Require().True(routes[0].HasGeneralizedCosmWasmPool)
	s.Require().False(routes[1].HasGeneralizedCosmWasmPool)
}

func (s *PoolsUsecaseTestSuite) TestProcessOrderbookPoolIDForBaseQuote() {
	const (
		differentPoolID        = defaultPoolID + 1
		defaultContractAddress = "default-address"
	)

	testCases := []struct {
		name                        string
		base                        string
		quote                       string
		poolID                      uint64
		poolLiquidityCapitalization osmomath.Int

		preStoreValidEntryCap osmomath.Int
		preStoreInvalidEntry  bool

		expectedError   bool
		expectedUpdated bool

		expectedCanonicalOrderbookPoolID uint64
		expectedContractAddress          string
	}{
		{
			name:  "valid entry - no pre set",
			base:  denomOne,
			quote: denomTwo,

			poolID:                      defaultPoolID,
			poolLiquidityCapitalization: defaultPoolLiquidityCap,

			expectedUpdated:                  true,
			expectedCanonicalOrderbookPoolID: defaultPoolID,
			expectedContractAddress:          defaultContractAddress,
		},
		{
			name:  "valid entry - pre set with smaller cap -> overriden",
			base:  denomOne,
			quote: denomTwo,

			poolID:                      defaultPoolID,
			poolLiquidityCapitalization: defaultPoolLiquidityCap,

			preStoreValidEntryCap: defaultPoolLiquidityCap.Sub(osmomath.OneInt()),

			expectedUpdated:                  true,
			expectedCanonicalOrderbookPoolID: defaultPoolID,
			expectedContractAddress:          defaultContractAddress,
		},
		{
			name:  "valid entry - pre set with larger cap -> not overriden",
			base:  denomOne,
			quote: denomTwo,

			poolID:                      defaultPoolID,
			poolLiquidityCapitalization: defaultPoolLiquidityCap,

			preStoreValidEntryCap: defaultPoolLiquidityCap.Add(osmomath.OneInt()),

			expectedUpdated:                  false,
			expectedCanonicalOrderbookPoolID: differentPoolID,
			expectedContractAddress:          usecase.OriginalOrderbookAddress,
		},
		{
			name:  "invalid entry - pre set with larger cap -> not overriden",
			base:  denomOne,
			quote: denomTwo,

			poolID:                      defaultPoolID,
			poolLiquidityCapitalization: defaultPoolLiquidityCap,

			preStoreInvalidEntry: true,

			expectedError: true,
		},
	}

	for _, tc := range testCases {
		s.Run(tc.name, func() {
			poolsUsecase := s.newDefaultPoolsUseCase()

			// Pre-set invalid data for the base/quote
			if tc.preStoreInvalidEntry {
				poolsUsecase.StoreInvalidOrderBookEntry(tc.base, tc.quote)
			}

			// Pre-set valid data for the base/quote
			if !tc.preStoreValidEntryCap.IsNil() {
				// Note that we store the entry with different pool ID to make sure that the
				// poolID is updated to the new value.
				poolsUsecase.StoreValidOrdeBookEntry(tc.base, tc.quote, differentPoolID, tc.preStoreValidEntryCap)
			}

			// System under test
			updatedBool, err := poolsUsecase.ProcessOrderbookPoolIDForBaseQuote(tc.base, tc.quote, tc.poolID, tc.poolLiquidityCapitalization, defaultContractAddress)

			if tc.expectedError {
				s.Require().Error(err)
				return
			}

			s.Require().NoError(err)
			s.Require().Equal(tc.expectedUpdated, updatedBool)

			canonicalPoolID, contractAddress, err := poolsUsecase.GetCanonicalOrderbookPool(tc.base, tc.quote)
			s.Require().NoError(err)

			s.Require().Equal(tc.expectedCanonicalOrderbookPoolID, canonicalPoolID)
			s.Require().Equal(tc.expectedContractAddress, contractAddress)

			// Validate that the canonical orderbook pool ID is correctly set
			s.Require().Equal(tc.expectedCanonicalOrderbookPoolID == defaultPoolID, poolsUsecase.IsCanonicalOrderbookPool(defaultPoolID))
			s.Require().Equal(tc.expectedCanonicalOrderbookPoolID == differentPoolID, poolsUsecase.IsCanonicalOrderbookPool(differentPoolID))
		})
	}
}

// Happy path test for StorePools validating that
// for orderbook pools, we also update the canonical orderbook pool ID.
// We also validate that any errors stemming from orderbook handling logic are silently skipped
func (s *PoolsUsecaseTestSuite) TestStorePools() {
	const (
		validOrderBookPoolID   = defaultPoolID + 1
		invalidOrderBookPoolID = defaultPoolID + 2

		imaginaryAddress = "imaginary-address"
	)

	var (
		defaultBalancerPool = &mocks.MockRoutablePool{
			ChainPoolModel: &mocks.ChainPoolMock{
				ID:   defaultPoolID,
				Type: poolmanagertypes.Balancer,
			},
			ID: defaultPoolID,
		}

		validBaseDenom      = denomOne
		orderBookQuoteDenom = denomTwo

		invalidBaseDenom = denomThree

		defaultOrderbookContractInfo = cosmwasmpool.ContractInfo{
			Contract: cosmwasmpool.ORDERBOOK_CONTRACT_NAME,
			Version:  cosmwasmpool.ORDERBOOK_MIN_CONTRACT_VERSION,
		}

		validOrderBookPool = &mocks.MockRoutablePool{
			ChainPoolModel: &cosmwasmpoolmodel.CosmWasmPool{
				PoolId:          defaultPoolID + 1,
				ContractAddress: imaginaryAddress,
			},
			ID: defaultPoolID + 1,
			CosmWasmPoolModel: &cosmwasmpool.CosmWasmPoolModel{
				ContractInfo: defaultOrderbookContractInfo,

				Data: cosmwasmpool.CosmWasmPoolData{
					Orderbook: &cosmwasmpool.OrderbookData{
						BaseDenom:  validBaseDenom,
						QuoteDenom: orderBookQuoteDenom,
					},
				},
			},
		}

		invalidOrderBookPool = &mocks.MockRoutablePool{
			ChainPoolModel: &cosmwasmpoolmodel.CosmWasmPool{
				PoolId:          defaultPoolID + 2,
				ContractAddress: imaginaryAddress,
			},
			ID: defaultPoolID + 2,
			CosmWasmPoolModel: &cosmwasmpool.CosmWasmPoolModel{
				ContractInfo: defaultOrderbookContractInfo,

				Data: cosmwasmpool.CosmWasmPoolData{
					Orderbook: &cosmwasmpool.OrderbookData{
						BaseDenom:  invalidBaseDenom,
						QuoteDenom: orderBookQuoteDenom,
					},
				},
			},
		}

		validPools = []ingesttypes.PoolI{
			defaultBalancerPool,
			validOrderBookPool,
			invalidOrderBookPool,
		}
	)

	poolsUsecase := s.newDefaultPoolsUseCase()

	// Pre-set invalid data for the base/quote
	poolsUsecase.StoreInvalidOrderBookEntry(invalidBaseDenom, orderBookQuoteDenom)

	// System under test
	poolsUsecase.StorePools(validPools)

	// Validate that the pools are stored
	actualBalancerPool, err := poolsUsecase.GetPool(defaultPoolID)
	s.Require().NoError(err)
	s.Require().Equal(defaultBalancerPool, actualBalancerPool)

	actualOrderBookPool, err := poolsUsecase.GetPool(validOrderBookPoolID)
	s.Require().NoError(err)
	s.Require().Equal(validOrderBookPool, actualOrderBookPool)

	// Validate that the canonical orderbook pool ID is correctly set
	canonicalPoolID, orderbookAddress, err := poolsUsecase.GetCanonicalOrderbookPool(validBaseDenom, orderBookQuoteDenom)
	s.Require().NoError(err)
	s.Require().Equal(validOrderBookPool.ID, canonicalPoolID)
	s.Require().Equal(imaginaryAddress, orderbookAddress)

	// Validae that the invalid orderbook is saved as the pool but it is not used for the canonical orderbook pool ID
	actualOrderBookPool, err = poolsUsecase.GetPool(invalidOrderBookPoolID)
	s.Require().NoError(err)
	s.Require().Equal(invalidOrderBookPool, actualOrderBookPool)

	_, _, err = poolsUsecase.GetCanonicalOrderbookPool(invalidBaseDenom, orderBookQuoteDenom)
	s.Require().Error(err)
}

// Validates that a canonical orderbook that loses liquidity is replaced by a deeper orderbook
// for the same pair, even though the deeper one never exceeded the drained book's peak capitalization.
func (s *PoolsUsecaseTestSuite) TestStorePools_DrainedCanonicalOrderbookReplaced() {
	const (
		drainedPoolID = defaultPoolID + 1
		deeperPoolID  = defaultPoolID + 2

		drainedAddress = "drained-address"
		deeperAddress  = "deeper-address"
	)

	newOrderbookPool := func(poolID uint64, contractAddress string, liquidityCap int64) *mocks.MockRoutablePool {
		return &mocks.MockRoutablePool{
			ChainPoolModel: &cosmwasmpoolmodel.CosmWasmPool{
				PoolId:          poolID,
				ContractAddress: contractAddress,
			},
			ID: poolID,
			CosmWasmPoolModel: &cosmwasmpool.CosmWasmPoolModel{
				ContractInfo: cosmwasmpool.ContractInfo{
					Contract: cosmwasmpool.ORDERBOOK_CONTRACT_NAME,
					Version:  cosmwasmpool.ORDERBOOK_MIN_CONTRACT_VERSION,
				},
				Data: cosmwasmpool.CosmWasmPoolData{
					Orderbook: &cosmwasmpool.OrderbookData{
						BaseDenom:  denomOne,
						QuoteDenom: denomTwo,
					},
				},
			},
			PoolLiquidityCap: osmomath.NewInt(liquidityCap),
		}
	}

	poolsUsecase := s.newDefaultPoolsUseCase()

	// The first book is the deepest and becomes canonical.
	s.Require().NoError(poolsUsecase.StorePools([]ingesttypes.PoolI{
		newOrderbookPool(drainedPoolID, drainedAddress, 1_000),
		newOrderbookPool(deeperPoolID, deeperAddress, 500),
	}))

	canonicalPoolID, _, err := poolsUsecase.GetCanonicalOrderbookPool(denomOne, denomTwo)
	s.Require().NoError(err)
	s.Require().Equal(uint64(drainedPoolID), canonicalPoolID)

	// System under test: the canonical book drains below the other book.
	s.Require().NoError(poolsUsecase.StorePools([]ingesttypes.PoolI{
		newOrderbookPool(drainedPoolID, drainedAddress, 10),
	}))

	canonicalPoolID, contractAddress, err := poolsUsecase.GetCanonicalOrderbookPool(denomOne, denomTwo)
	s.Require().NoError(err)
	s.Require().Equal(uint64(deeperPoolID), canonicalPoolID)
	s.Require().Equal(deeperAddress, contractAddress)
	s.Require().True(poolsUsecase.IsCanonicalOrderbookPool(deeperPoolID))
	s.Require().False(poolsUsecase.IsCanonicalOrderbookPool(drainedPoolID))

	// Both denoms of the pair are reported for candidate route recomputation, once.
	s.Require().ElementsMatch([]string{denomOne, denomTwo}, poolsUsecase.TakeCanonicalOrderbookChangedDenoms())
	s.Require().Empty(poolsUsecase.TakeCanonicalOrderbookChangedDenoms())

	// The demoted book is no longer canonical but its orders must still be discoverable.
	allOrderbooks, err := poolsUsecase.GetAllOrderbookPoolIDs()
	s.Require().NoError(err)
	s.Require().Equal([]domain.CanonicalOrderBooksResult{
		{Base: denomOne, Quote: denomTwo, PoolID: drainedPoolID, ContractAddress: drainedAddress},
		{Base: denomOne, Quote: denomTwo, PoolID: deeperPoolID, ContractAddress: deeperAddress},
	}, allOrderbooks)

	// The demoted book only returns once it is strictly deeper than the new canonical book.
	s.Require().NoError(poolsUsecase.StorePools([]ingesttypes.PoolI{
		newOrderbookPool(drainedPoolID, drainedAddress, 500),
	}))
	canonicalPoolID, _, err = poolsUsecase.GetCanonicalOrderbookPool(denomOne, denomTwo)
	s.Require().NoError(err)
	s.Require().Equal(uint64(deeperPoolID), canonicalPoolID)
}

// newTestOrderbookPool returns an orderbook pool of the denomOne/denomTwo pair with the given liquidity cap.
func newTestOrderbookPool(poolID uint64, contractAddress string, liquidityCap int64) *mocks.MockRoutablePool {
	return &mocks.MockRoutablePool{
		ChainPoolModel: &cosmwasmpoolmodel.CosmWasmPool{
			PoolId:          poolID,
			ContractAddress: contractAddress,
		},
		ID: poolID,
		CosmWasmPoolModel: &cosmwasmpool.CosmWasmPoolModel{
			ContractInfo: cosmwasmpool.ContractInfo{
				Contract: cosmwasmpool.ORDERBOOK_CONTRACT_NAME,
				Version:  cosmwasmpool.ORDERBOOK_MIN_CONTRACT_VERSION,
			},
			Data: cosmwasmpool.CosmWasmPoolData{
				Orderbook: &cosmwasmpool.OrderbookData{
					BaseDenom:  denomOne,
					QuoteDenom: denomTwo,
				},
			},
		},
		PoolLiquidityCap: osmomath.NewInt(liquidityCap),
	}
}

// Validates that UpdateCanonicalOrderbooks re-elects the canonical orderbook from the updated liquidity cap of
// a pool that is still the stored one, without writing the pool map.
func (s *PoolsUsecaseTestSuite) TestUpdateCanonicalOrderbooks_ReElectsWithUpdatedCap() {
	const (
		firstPoolID  = defaultPoolID + 1
		secondPoolID = defaultPoolID + 2
	)

	poolsUsecase := s.newDefaultPoolsUseCase()

	first := newTestOrderbookPool(firstPoolID, "first-address", 1_000)
	second := newTestOrderbookPool(secondPoolID, "second-address", 500)
	s.Require().NoError(poolsUsecase.StorePools([]ingesttypes.PoolI{first, second}))
	s.Require().ElementsMatch([]string{denomOne, denomTwo}, poolsUsecase.TakeCanonicalOrderbookChangedDenoms())

	canonicalPoolID, _, err := poolsUsecase.GetCanonicalOrderbookPool(denomOne, denomTwo)
	s.Require().NoError(err)
	s.Require().Equal(uint64(firstPoolID), canonicalPoolID)

	// The pricer sets the new cap on the stored object, then asks for the election.
	first.SetLiquidityCap(osmomath.NewInt(10))
	poolsUsecase.UpdateCanonicalOrderbooks([]ingesttypes.PoolI{first})

	canonicalPoolID, contractAddress, err := poolsUsecase.GetCanonicalOrderbookPool(denomOne, denomTwo)
	s.Require().NoError(err)
	s.Require().Equal(uint64(secondPoolID), canonicalPoolID)
	s.Require().Equal("second-address", contractAddress)
	s.Require().ElementsMatch([]string{denomOne, denomTwo}, poolsUsecase.TakeCanonicalOrderbookChangedDenoms())

	// The pool map is untouched.
	storedFirst, err := poolsUsecase.GetPool(firstPoolID)
	s.Require().NoError(err)
	s.Require().Same(first, storedFirst)
}

// Validates that UpdateCanonicalOrderbooks ignores a pool object that was replaced in the store, as its
// liquidity cap is stale, and that it never stores it back.
func (s *PoolsUsecaseTestSuite) TestUpdateCanonicalOrderbooks_IgnoresReplacedPool() {
	const (
		firstPoolID  = defaultPoolID + 1
		secondPoolID = defaultPoolID + 2
	)

	poolsUsecase := s.newDefaultPoolsUseCase()

	older := newTestOrderbookPool(firstPoolID, "first-address", 1_000)
	second := newTestOrderbookPool(secondPoolID, "second-address", 500)
	s.Require().NoError(poolsUsecase.StorePools([]ingesttypes.PoolI{older, second}))
	s.Require().ElementsMatch([]string{denomOne, denomTwo}, poolsUsecase.TakeCanonicalOrderbookChangedDenoms())

	// A later block stores a newer version of the first pool.
	newer := newTestOrderbookPool(firstPoolID, "first-address", 1_000)
	s.Require().NoError(poolsUsecase.StorePools([]ingesttypes.PoolI{newer}))
	s.Require().Empty(poolsUsecase.TakeCanonicalOrderbookChangedDenoms())

	// The older version, priced meanwhile, would demote the first pool if it were elected.
	older.SetLiquidityCap(osmomath.NewInt(10))
	poolsUsecase.UpdateCanonicalOrderbooks([]ingesttypes.PoolI{older})

	canonicalPoolID, _, err := poolsUsecase.GetCanonicalOrderbookPool(denomOne, denomTwo)
	s.Require().NoError(err)
	s.Require().Equal(uint64(firstPoolID), canonicalPoolID)
	s.Require().Empty(poolsUsecase.TakeCanonicalOrderbookChangedDenoms())

	stored, err := poolsUsecase.GetPool(firstPoolID)
	s.Require().NoError(err)
	s.Require().Same(newer, stored)
}

// This test validates that the canonical orderbook pool IDs are returned as intended
// if they are correctly set. The correctness of setting them is ensured
// by the StorePools and ProcessOrderbookPoolIDForBaseQuote tests.
func (s *PoolsUsecaseTestSuite) TestGetAllCanonicalOrderbooks_HappyPath() {
	poolsUseCase := s.newDefaultPoolsUseCase()

	// Denom one and denom two
	poolsUseCase.StoreValidOrdeBookEntry(denomOne, denomTwo, defaultPoolID, defaultPoolLiquidityCap)

	// Denom three and denom four
	poolsUseCase.StoreValidOrdeBookEntry(denomThree, denomFour, defaultPoolID+1, defaultPoolLiquidityCap.Add(osmomath.OneInt()))

	expectedCanonicalOrderbookPoolIDs := []domain.CanonicalOrderBooksResult{
		{
			Base:            denomOne,
			Quote:           denomTwo,
			PoolID:          defaultPoolID,
			ContractAddress: usecase.OriginalOrderbookAddress,
		},
		{
			Base:            denomThree,
			Quote:           denomFour,
			PoolID:          defaultPoolID + 1,
			ContractAddress: usecase.OriginalOrderbookAddress,
		},
	}

	// System under test
	canonicalOrderbooks, err := poolsUseCase.GetAllCanonicalOrderbookPoolIDs()
	s.Require().NoError(err)

	// Validate that the correct number of canonical orderbook pool IDs are returned
	s.Require().Equal(len(canonicalOrderbooks), 2)

	// Validate that the correct canonical orderbook pool IDs are returned
	s.Require().Equal(expectedCanonicalOrderbookPoolIDs, canonicalOrderbooks)
}

// Happy path test to vaidate that no panics/errors occur and coins are returned
// as intended.
// The correctness of math is ensured at a different layer of abstraction.
func (s *PoolsUsecaseTestSuite) TestCalcExitCFMMPool_HappyPath() {
	s.Setup()

	// Create pool
	poolID := s.PrepareBalancerPool()
	cfmmPool, err := s.App.GAMMKeeper.GetCFMMPool(s.Ctx, poolID)
	s.Require().NoError(err)

	// Get balances
	poolBalances := s.App.BankKeeper.GetAllBalances(s.Ctx, cfmmPool.GetAddress())
	s.Require().NoError(err)

	// Create sqs pool
	sqsPool := ingesttypes.NewPool(cfmmPool, ingesttypes.SQSPool{
		SpreadFactor: cfmmPool.GetSpreadFactor(s.Ctx),
		Balances:     poolBalances,
	})

	// Create default use case
	poolsUseCase := s.newDefaultPoolsUseCase()

	// Store pool
	poolsUseCase.StorePools([]ingesttypes.PoolI{sqsPool})

	// Arbitrary large number.
	numSharesExiting := osmomath.NewInt(1_000_000_000_000_000_000)

	// System under test
	actualCoins, err := poolsUseCase.CalcExitCFMMPool(poolID, numSharesExiting)

	// Validate
	s.Require().NoError(err)
	s.Require().False(actualCoins.Empty())
}

// TestCalcExitPool is a copy of node's TestCalcExitPool
// @link https://github.com/osmosis-labs/osmosis/blob/fde1776476d9c2f849dcbfb30ca3ec64d0e12863/x/gamm/pool-models/internal/cfmm_common/lp_test.go#L31
func (s *PoolsUsecaseTestSuite) TestCalcExitPool() {
	emptyContext := sdk.Context{}

	twoStablePoolAssets := sdk.NewCoins(
		sdk.NewInt64Coin("foo", 1000000000),
		sdk.NewInt64Coin("bar", 1000000000),
	)

	threeBalancerPoolAssets := []balancer.PoolAsset{
		{Token: sdk.NewInt64Coin("foo", 20000000000000), Weight: osmomath.NewIntFromUint64(5)},
		{Token: sdk.NewInt64Coin("bar", 30000000000000), Weight: osmomath.NewIntFromUint64(5)},
		{Token: sdk.NewInt64Coin("baz", 40000000000000), Weight: osmomath.NewIntFromUint64(5)},
	}

	fourthBalancerPoolAssets := []balancer.PoolAsset{
		{Token: sdk.NewInt64Coin("foo", 9000000000000000000).AddAmount(osmomath.NewInt(9000000000000000000)), Weight: osmomath.NewIntFromUint64(5)},
	}

	// create these pools used for testing
	twoAssetPool, err := stableswap.NewStableswapPool(
		1,
		stableswap.PoolParams{ExitFee: osmomath.ZeroDec()},
		twoStablePoolAssets,
		[]uint64{1, 1},
		"",
		"",
	)
	s.Assert().NoError(err)

	threeAssetPool, err := balancer.NewBalancerPool(
		1,
		balancer.PoolParams{SwapFee: osmomath.ZeroDec(), ExitFee: osmomath.ZeroDec()},
		threeBalancerPoolAssets,
		"",
		time.Now(),
	)
	s.Assert().NoError(err)

	twoAssetPoolWithExitFee, err := stableswap.NewStableswapPool(
		1,
		stableswap.PoolParams{ExitFee: osmomath.MustNewDecFromStr("0.0001")},
		twoStablePoolAssets,
		[]uint64{1, 1},
		"",
		"",
	)
	s.Assert().NoError(err)

	threeAssetPoolWithExitFee, err := balancer.NewBalancerPool(
		1,
		balancer.PoolParams{SwapFee: osmomath.ZeroDec(), ExitFee: osmomath.MustNewDecFromStr("0.0002")},
		threeBalancerPoolAssets,
		"",
		time.Now(),
	)
	s.Assert().NoError(err)

	fourthAssetPoolWithExitFee, err := balancer.NewBalancerPool(
		1,
		balancer.PoolParams{SwapFee: osmomath.ZeroDec(), ExitFee: osmomath.MustNewDecFromStr("0.0002")},
		fourthBalancerPoolAssets,
		"",
		time.Now(),
	)
	s.Assert().NoError(err)

	tests := []struct {
		name          string
		pool          gammtypes.CFMMPoolI
		exitingShares osmomath.Int
		expError      bool
	}{
		{
			name:          "two-asset pool, exiting shares grater than total shares",
			pool:          &twoAssetPool,
			exitingShares: twoAssetPool.GetTotalShares().AddRaw(1),
			expError:      true,
		},
		{
			name:          "three-asset pool, exiting shares grater than total shares",
			pool:          &threeAssetPool,
			exitingShares: threeAssetPool.GetTotalShares().AddRaw(1),
			expError:      true,
		},
		{
			name:          "two-asset pool, valid exiting shares",
			pool:          &twoAssetPool,
			exitingShares: twoAssetPool.GetTotalShares().QuoRaw(2),
			expError:      false,
		},
		{
			name:          "three-asset pool, valid exiting shares",
			pool:          &threeAssetPool,
			exitingShares: osmomath.NewIntFromUint64(3000000000000),
			expError:      false,
		},
		{
			name:          "two-asset pool with exit fee, valid exiting shares",
			pool:          &twoAssetPoolWithExitFee,
			exitingShares: twoAssetPoolWithExitFee.GetTotalShares().QuoRaw(2),
			expError:      false,
		},
		{
			name:          "three-asset pool with exit fee, valid exiting shares",
			pool:          &threeAssetPoolWithExitFee,
			exitingShares: osmomath.NewIntFromUint64(7000000000000),
			expError:      false,
		},
		{
			name:          "fourth-asset pool with exit fee, valid exiting shares, overflow amount",
			pool:          &fourthAssetPoolWithExitFee,
			exitingShares: osmomath.NewIntFromUint64(7000000000000),
			expError:      false,
		},
		{
			name:          "fourth-asset pool with exit fee, exit amount above int64 range",
			pool:          &fourthAssetPoolWithExitFee,
			exitingShares: fourthAssetPoolWithExitFee.GetTotalShares().MulRaw(6).QuoRaw(10),
			expError:      false,
		},
	}

	// Create default use case
	poolsUseCase := s.newDefaultPoolsUseCase()

	for _, test := range tests {
		// using empty context since, currently, the context is not used anyway. This might be changed in the future

		exitFee := test.pool.GetExitFee(emptyContext)
		exitCoins, err := poolsUseCase.CalcExitPool(emptyContext, test.pool, test.exitingShares, exitFee)
		if test.expError {
			s.Require().Error(err, "test: %v", test.name)
		} else {
			s.Require().NoError(err, "test: %v", test.name)

			// exitCoins = ( (1 - exitFee) * exitingShares / poolTotalShares ) * poolTotalLiquidity
			expExitCoins := mulCoins(test.pool.GetTotalPoolLiquidity(emptyContext), (osmomath.OneDec().Sub(exitFee)).MulInt(test.exitingShares).QuoInt(test.pool.GetTotalShares()))
			s.Assert().Equal(expExitCoins.Sort().String(), exitCoins.Sort().String(), "test: %v", test.name)
		}
	}
}

// a helper function used to multiply coins
func mulCoins(coins sdk.Coins, multiplier osmomath.Dec) sdk.Coins {
	outCoins := sdk.Coins{}
	for _, coin := range coins {
		outCoin := sdk.NewCoin(coin.Denom, multiplier.MulInt(coin.Amount).TruncateInt())
		if !outCoin.Amount.IsZero() {
			outCoins = append(outCoins, outCoin)
		}
	}
	return outCoins
}

func (s *PoolsUsecaseTestSuite) TestGetPools() {
	mainnetState := s.SetupMainnetState()
	usecase := s.SetupRouterAndPoolsUsecase(mainnetState)

	// Define test cases
	tests := []struct {
		name         string
		options      []domain.PoolsOption
		expectedLen  int
		minExpected  int // Minimum expected pools count (for > tests)
		expectError  bool
		validateFunc func(s *PoolsUsecaseTestSuite, pools []ingesttypes.PoolI)
	}{
		{
			name:         "No filter",
			options:      nil,
			expectedLen:  0,    // Not validated strictly
			minExpected:  1500, // Expect more than 1500 pools
			expectError:  false,
			validateFunc: nil,
		},
		{
			name:         "Pool ID filter",
			options:      []domain.PoolsOption{domain.WithPoolIDFilter([]uint64{32, 1, 1066})},
			expectedLen:  3,
			expectError:  false,
			validateFunc: nil,
		},
		{
			name:         "Incentive filter",
			options:      []domain.PoolsOption{domain.WithMarketIncentives(true)},
			expectedLen:  1957,
			expectError:  false,
			validateFunc: nil,
		},
		{
			name:         "Denom filter ( multi denom )",
			options:      []domain.PoolsOption{domain.WithDenom([]string{"osmo", "atom"})},
			expectedLen:  1099,
			expectError:  false,
			validateFunc: nil,
		},
		{
			name:         "Min liquidity cap filter",
			options:      []domain.PoolsOption{domain.WithMinPoolsLiquidityCap(1_000_000)},
			expectedLen:  0, // Not validated strictly
			minExpected:  0, // Expect less than 100 pools
			expectError:  false,
			validateFunc: nil,
		},
		{
			name: "Min liquidity cap and pool ID filter",
			options: []domain.PoolsOption{
				domain.WithMinPoolsLiquidityCap(1),
				domain.WithPoolIDFilter([]uint64{32, 1, 1066}),
			},
			expectedLen: 2,
			expectError: false,
			validateFunc: func(s *PoolsUsecaseTestSuite, pools []ingesttypes.PoolI) {
				s.Require().Contains([]uint64{1, 1066}, pools[0].GetId())
				s.Require().Contains([]uint64{1, 1066}, pools[1].GetId())
			},
		},
		{
			name:         "Empty filter",
			options:      []domain.PoolsOption{domain.WithPoolIDFilter([]uint64{})},
			expectedLen:  0,
			expectError:  false,
			validateFunc: nil,
		},
		{
			name: "Exact match search filter: Pool ID",
			options: []domain.PoolsOption{
				domain.WithSearch("143"), // Pool ID
			},
			expectedLen: 1,
			expectError: false,
			validateFunc: func(s *PoolsUsecaseTestSuite, pools []ingesttypes.PoolI) {
				for _, v := range pools {
					s.Require().Equal(uint64(143), v.GetId())
				}
			},
		},
		{
			name: "Exact match search filter: Denom",
			options: []domain.PoolsOption{
				domain.WithSearch("jitoSOL.pica"),
			},
			expectedLen: 1,
			expectError: false,
			validateFunc: func(s *PoolsUsecaseTestSuite, pools []ingesttypes.PoolI) {
				for _, v := range pools {
					s.Require().Equal(
						// GetPoolDenoms return non-human denom
						"ibc/9A83BDF4C8C5FFDDE735533BC8CD4363714A6474AED1C2C492FB003BB77C7982",
						v.GetPoolDenoms()[0],
					)
				}
			},
		},
		{
			name: "Partial match search filter: Denom",
			options: []domain.PoolsOption{
				domain.WithSearch("has"),
			},
			expectedLen: 4,
			expectError: false,
			validateFunc: func(s *PoolsUsecaseTestSuite, pools []ingesttypes.PoolI) {
				for _, v := range pools {
					s.Require().Contains(
						v.GetPoolDenoms(),
						"ibc/CE5BFF1D9BADA03BB5CCA5F56939392A761B53A10FBD03B37506669C3218D3B2", // HASH
					)
				}
			},
		},
		{
			name: "Sort by pool ID descending",
			options: []domain.PoolsOption{
				domain.WithSort(
					&v1beta1.SortRequest{
						Fields: []*v1beta1.SortField{
							{Field: "id", Direction: v1beta1.SortDirection_DESCENDING},
						},
					},
				),
			},
			expectedLen: 1957,
			expectError: false,
			validateFunc: func(s *PoolsUsecaseTestSuite, pools []ingesttypes.PoolI) {
				for i := 1; i < len(pools); i++ {
					s.Require().True(pools[i-1].GetId() > pools[i].GetId())
				}
			},
		},
	}

	// Run each test case
	for _, tt := range tests {
		s.Run(tt.name, func() {
			pools, _, err := usecase.Pools.GetPools(tt.options...)

			// Check for expected errors
			if tt.expectError {
				s.Require().Error(err)
			} else {
				s.Require().NoError(err)
			}

			// Check pool lengths
			if tt.expectedLen > 0 {
				s.Require().Len(pools, tt.expectedLen)
			} else if tt.minExpected > 0 {
				s.Require().GreaterOrEqual(len(pools), tt.minExpected)
			}

			// Run custom validations if provided
			if tt.validateFunc != nil {
				tt.validateFunc(s, pools)
			}
		})
	}
}

// TestGetPools_PoolIDNotInAndTypeFilters verifies the set-based pool ID exclusion and pool type
// filters of GetPools: matching pools are kept, the rest dropped, duplicate filter entries change
// nothing, and the surviving pools come back in the requested order.
// TestGetPools_EmptyPoolIDFilterSelectsNoPool checks that a pool ID filter without IDs selects no
// pool, whether the IDs are an empty or a nil slice. The IDs collected from an empty set are nil,
// and a nil filter read as "no filter" returned every pool.
func (s *PoolsUsecaseTestSuite) TestGetPools_EmptyPoolIDFilterSelectsNoPool() {
	usecase := s.SetupRouterAndPoolsUsecase(s.SetupMainnetState())

	all, total, err := usecase.Pools.GetPools()
	s.Require().NoError(err)
	s.Require().NotEmpty(all)
	s.Require().Equal(uint64(len(all)), total)

	for name, poolIDs := range map[string][]uint64{"nil": nil, "empty": {}} {
		s.Run(name, func() {
			pools, total, err := usecase.Pools.GetPools(domain.WithPoolIDFilter(poolIDs))
			s.Require().NoError(err)
			s.Require().Empty(pools)
			s.Require().Zero(total)
		})
	}
}

func (s *PoolsUsecaseTestSuite) TestGetPools_PoolIDNotInAndTypeFilters() {
	var (
		balancer     = poolmanagertypes.Balancer
		stableswap   = poolmanagertypes.Stableswap
		concentrated = poolmanagertypes.Concentrated
	)

	// Pool i+1 has type poolTypes[i].
	poolTypes := []poolmanagertypes.PoolType{balancer, stableswap, concentrated, balancer, stableswap, concentrated}
	storedPools := make([]ingesttypes.PoolI, 0, len(poolTypes))
	for i, poolType := range poolTypes {
		id := uint64(i + 1)
		storedPools = append(storedPools, &mocks.MockRoutablePool{
			ChainPoolModel: &mocks.ChainPoolMock{ID: id, Type: poolType},
			ID:             id,
			PoolType:       poolType,
		})
	}

	poolsUsecase := s.newDefaultPoolsUseCase()
	s.Require().NoError(poolsUsecase.StorePools(storedPools))

	// Pools are read from a map, so only a requested sort gives the result a fixed order.
	byIDDescending := domain.WithSort(&v1beta1.SortRequest{
		Fields: []*v1beta1.SortField{{Field: "id", Direction: v1beta1.SortDirection_DESCENDING}},
	})

	tests := []struct {
		name   string
		filter api.GetPoolsRequestFilter
		expIDs []uint64
	}{
		{
			name:   "not_in excludes the listed pools",
			filter: api.GetPoolsRequestFilter{PoolIdNotIn: []uint64{2, 5}},
			expIDs: []uint64{6, 4, 3, 1},
		},
		{
			name:   "not_in with duplicates excludes each listed pool once",
			filter: api.GetPoolsRequestFilter{PoolIdNotIn: []uint64{2, 5, 2, 5, 2}},
			expIDs: []uint64{6, 4, 3, 1},
		},
		{
			name:   "not_in with unknown IDs excludes nothing",
			filter: api.GetPoolsRequestFilter{PoolIdNotIn: []uint64{99, 100}},
			expIDs: []uint64{6, 5, 4, 3, 2, 1},
		},
		{
			name:   "type keeps only pools of that type",
			filter: api.GetPoolsRequestFilter{Type: []uint64{uint64(stableswap)}},
			expIDs: []uint64{5, 2},
		},
		{
			name:   "type with several types and duplicates keeps pools of any listed type",
			filter: api.GetPoolsRequestFilter{Type: []uint64{uint64(balancer), uint64(concentrated), uint64(balancer)}},
			expIDs: []uint64{6, 4, 3, 1},
		},
		{
			name:   "type matching no pool returns none",
			filter: api.GetPoolsRequestFilter{Type: []uint64{uint64(poolmanagertypes.CosmWasm)}},
			expIDs: []uint64{},
		},
		{
			name: "type and not_in combine",
			filter: api.GetPoolsRequestFilter{
				Type:        []uint64{uint64(balancer), uint64(concentrated)},
				PoolIdNotIn: []uint64{3, 4},
			},
			expIDs: []uint64{6, 1},
		},
	}

	for _, tt := range tests {
		s.Run(tt.name, func() {
			pools, total, err := poolsUsecase.GetPools(domain.WithFilter(&tt.filter), byIDDescending)
			s.Require().NoError(err)

			ids := make([]uint64, 0, len(pools))
			for _, pool := range pools {
				ids = append(ids, pool.GetId())
			}
			s.Require().Equal(tt.expIDs, ids)
			s.Require().Equal(uint64(len(tt.expIDs)), total)
		})
	}
}

// TestGetPoolsSortByFeesData verifies that pools whose fee or APR data failed to load sort last
// in either direction, and that ties fall back to liquidity cap, so the order stays meaningful
// when the passthrough source is down for every pool.
func (s *PoolsUsecaseTestSuite) TestGetPoolsSortByFeesData() {
	newPool := func(id uint64, volume24h float64, isError bool, liquidityCap int64) ingesttypes.PoolI {
		return &mocks.MockRoutablePool{
			ID:               id,
			FeesData:         sqspassthroughdomain.PoolFeesDataStatusWrap{PoolFee: sqspassthroughdomain.PoolFee{Volume24h: volume24h}, IsError: isError},
			PoolLiquidityCap: osmomath.NewInt(liquidityCap),
		}
	}

	sortIDs := func(pools []ingesttypes.PoolI, desc bool) []uint64 {
		cmpFn, ok := usecase.BuildPoolSortComparator("market.volume24hUsd", desc)
		s.Require().True(ok)
		slices.SortFunc(pools, cmpFn)

		ids := make([]uint64, 0, len(pools))
		for _, pool := range pools {
			ids = append(ids, pool.GetId())
		}
		return ids
	}

	tests := []struct {
		name   string
		pools  []ingesttypes.PoolI
		desc   bool
		expIDs []uint64
	}{
		{
			name:   "descending: unknown volume sorts last",
			pools:  []ingesttypes.PoolI{newPool(1, 0, true, 900), newPool(2, 10, false, 1), newPool(3, 20, false, 1)},
			desc:   true,
			expIDs: []uint64{3, 2, 1},
		},
		{
			name:   "ascending: unknown volume sorts last",
			pools:  []ingesttypes.PoolI{newPool(1, 0, true, 900), newPool(2, 10, false, 1), newPool(3, 20, false, 1)},
			desc:   false,
			expIDs: []uint64{2, 3, 1},
		},
		{
			name:   "no pool has fee data: sorted by liquidity cap",
			pools:  []ingesttypes.PoolI{newPool(1, 0, true, 100), newPool(2, 0, true, 300), newPool(3, 0, true, 200)},
			desc:   true,
			expIDs: []uint64{2, 3, 1},
		},
		{
			name: "nil liquidity cap tiebreak sorts after non-nil cap",
			pools: []ingesttypes.PoolI{
				&mocks.MockRoutablePool{ID: 1, FeesData: sqspassthroughdomain.PoolFeesDataStatusWrap{IsError: true}},
				newPool(2, 0, true, 50),
			},
			desc:   true,
			expIDs: []uint64{2, 1},
		},
	}

	for _, tt := range tests {
		s.Run(tt.name, func() {
			s.Require().Equal(tt.expIDs, sortIDs(tt.pools, tt.desc))
		})
	}

	s.Run("APR: unknown APR sorts last", func() {
		newAPRPool := func(id uint64, totalAPR float64, isError bool, liquidityCap int64) ingesttypes.PoolI {
			return &mocks.MockRoutablePool{
				ID:               id,
				APRData:          sqspassthroughdomain.PoolAPRDataStatusWrap{PoolAPR: sqspassthroughdomain.PoolAPR{TotalAPR: sqspassthroughdomain.PoolDataRange{Upper: totalAPR}}, IsError: isError},
				PoolLiquidityCap: osmomath.NewInt(liquidityCap),
			}
		}
		pools := []ingesttypes.PoolI{newAPRPool(1, 0, true, 900), newAPRPool(2, 5, false, 1), newAPRPool(3, 0, true, 950)}

		cmpFn, ok := usecase.BuildPoolSortComparator("incentives.aprBreakdown.total.upper", true)
		s.Require().True(ok)
		slices.SortFunc(pools, cmpFn)

		s.Require().Equal([]uint64{2, 3, 1}, []uint64{pools[0].GetId(), pools[1].GetId(), pools[2].GetId()})
	})
}

func (s *PoolsUsecaseTestSuite) TestIncentivesSnapshotAndGetPoolsWithoutMarketIncentivesFlag() {
	var (
		withIsAPRStale = func(aprData sqspassthroughdomain.PoolAPRDataStatusWrap) sqspassthroughdomain.PoolAPRDataStatusWrap {
			aprData.IsStale = true
			return aprData
		}
		withIsAPRError = func(aprData sqspassthroughdomain.PoolAPRDataStatusWrap) sqspassthroughdomain.PoolAPRDataStatusWrap {
			aprData.IsError = true
			return aprData
		}
		withIsFeeStale = func(feeData sqspassthroughdomain.PoolFeesDataStatusWrap) sqspassthroughdomain.PoolFeesDataStatusWrap {
			feeData.IsStale = true
			return feeData
		}
		withIsFeeError = func(feeData sqspassthroughdomain.PoolFeesDataStatusWrap) sqspassthroughdomain.PoolFeesDataStatusWrap {
			feeData.IsError = true
			return feeData
		}

		emptyAPRData = sqspassthroughdomain.PoolAPRDataStatusWrap{}
		emptyFeeData = sqspassthroughdomain.PoolFeesDataStatusWrap{}
	)

	testCases := []struct {
		name string

		pool    ingesttypes.PoolI
		needAPR bool
		needFee bool

		shouldForceAPRFetcherError  bool
		shouldForceFeesFetcherError bool

		isAPRDataStale bool
		isFeeDataStale bool

		expectedAPRData  sqspassthroughdomain.PoolAPRDataStatusWrap
		expectedFeesData sqspassthroughdomain.PoolFeesDataStatusWrap
	}{
		{
			name:             "no APR or fees requested",
			pool:             &mocks.MockRoutablePool{ID: defaultPoolID},
			expectedAPRData:  emptyAPRData,
			expectedFeesData: emptyFeeData,
		},
		{
			name:             "APR and fees data configured",
			pool:             &mocks.MockRoutablePool{ID: defaultPoolID},
			needAPR:          true,
			needFee:          true,
			expectedAPRData:  defaultAPRData,
			expectedFeesData: defaultFeeData,
		},
		{
			name:             "pool missing from the fetched data is not an error",
			pool:             &mocks.MockRoutablePool{ID: defaultPoolID + 1},
			needAPR:          true,
			needFee:          true,
			expectedAPRData:  emptyAPRData,
			expectedFeesData: emptyFeeData,
		},
		{
			name:                        "with apr and fee data both stale and error",
			pool:                        &mocks.MockRoutablePool{ID: defaultPoolID},
			needAPR:                     true,
			needFee:                     true,
			shouldForceAPRFetcherError:  true,
			shouldForceFeesFetcherError: true,
			isAPRDataStale:              true,
			isFeeDataStale:              true,
			expectedAPRData:             withIsAPRError(withIsAPRStale(defaultAPRData)),
			expectedFeesData:            withIsFeeError(withIsFeeStale(defaultFeeData)),
		},
	}

	for _, tc := range testCases {
		s.Run(tc.name, func() {
			poolsUseCase := s.newDefaultPoolsUseCase()
			poolsUseCase.RegisterAPRFetcher(getMockAPRFetcher(tc.shouldForceAPRFetcherError, tc.isAPRDataStale))
			poolsUseCase.RegisterPoolFeesFetcher(getMockFeesFetcher(tc.shouldForceFeesFetcherError, tc.isFeeDataStale))

			snap := poolsUseCase.NewIncentivesSnapshot(tc.needAPR, tc.needFee)
			s.Require().Equal(tc.expectedAPRData, snap.GetAPR(tc.pool))
			s.Require().Equal(tc.expectedFeesData, snap.GetFees(tc.pool))
			// Shared pool must not be mutated.
			s.Require().Equal(emptyAPRData, tc.pool.GetAPRData())
			s.Require().Equal(emptyFeeData, tc.pool.GetFeesData())
		})
	}

	s.Run("filter[incentive] and market/APR sorts work without with_market_incentives", func() {
		poolsUseCase := s.newDefaultPoolsUseCase()
		p1 := ingesttypes.NewPool(&mocks.ChainPoolMock{ID: 1, Type: poolmanagertypes.Balancer}, ingesttypes.SQSPool{PoolLiquidityCap: osmomath.NewInt(500)})
		p2 := ingesttypes.NewPool(&mocks.ChainPoolMock{ID: 2, Type: poolmanagertypes.Balancer}, ingesttypes.SQSPool{PoolLiquidityCap: osmomath.NewInt(100)})
		p3 := ingesttypes.NewPool(&mocks.ChainPoolMock{ID: 3, Type: poolmanagertypes.Balancer}, ingesttypes.SQSPool{PoolLiquidityCap: osmomath.NewInt(900)})
		s.Require().NoError(poolsUseCase.StorePools([]ingesttypes.PoolI{p1, p2, p3}))

		aprFetcher := datafetchers.NewMapFetcher(func() (map[uint64]sqspassthroughdomain.PoolAPR, error) {
			return map[uint64]sqspassthroughdomain.PoolAPR{
				1: {PoolID: 1, OsmosisAPR: sqspassthroughdomain.PoolDataRange{Lower: 1, Upper: 5}, TotalAPR: sqspassthroughdomain.PoolDataRange{Upper: 5}},
				2: {PoolID: 2, SuperfluidAPR: sqspassthroughdomain.PoolDataRange{Lower: 2, Upper: 15}, TotalAPR: sqspassthroughdomain.PoolDataRange{Upper: 15}},
			}, nil
		}, time.Hour, &log.NoOpLogger{})
		defer aprFetcher.Close()

		feeFetcher := datafetchers.NewMapFetcher(func() (map[uint64]sqspassthroughdomain.PoolFee, error) {
			return map[uint64]sqspassthroughdomain.PoolFee{
				1: {PoolID: "1", Volume24h: 100},
				2: {PoolID: "2", Volume24h: 500},
				3: {PoolID: "3", Volume24h: 250},
			}, nil
		}, time.Hour, &log.NoOpLogger{})
		defer feeFetcher.Close()

		for range 100 {
			if _, _, e1 := aprFetcher.Get(); e1 == nil {
				if _, _, e2 := feeFetcher.Get(); e2 == nil {
					break
				}
			}
			time.Sleep(5 * time.Millisecond)
		}

		poolsUseCase.RegisterAPRFetcher(aprFetcher)
		poolsUseCase.RegisterPoolFeesFetcher(feeFetcher)

		// Filter by SUPERFLUID incentive without setting WithMarketIncentives.
		filtered, total, err := poolsUseCase.GetPools(domain.WithFilter(&api.GetPoolsRequestFilter{
			Incentive: []api.IncentiveType{api.IncentiveType_SUPERFLUID},
		}))
		s.Require().NoError(err)
		s.Require().Equal(uint64(1), total)
		s.Require().Len(filtered, 1)
		s.Require().Equal(uint64(2), filtered[0].GetId())
		// Without WithMarketIncentives, response does not attach APR/fees onto returned pool.
		s.Require().Equal(emptyAPRData, filtered[0].GetAPRData())

		// Sort by market.volume24hUsd descending without setting WithMarketIncentives.
		byVol, _, err := poolsUseCase.GetPools(domain.WithSort(&v1beta1.SortRequest{
			Fields: []*v1beta1.SortField{{Field: "market.volume24hUsd", Direction: v1beta1.SortDirection_DESCENDING}},
		}))
		s.Require().NoError(err)
		s.Require().Len(byVol, 3)
		s.Require().Equal([]uint64{2, 3, 1}, []uint64{byVol[0].GetId(), byVol[1].GetId(), byVol[2].GetId()})

		// Sort by incentives.aprBreakdown.total.upper descending without setting WithMarketIncentives.
		byAPR, _, err := poolsUseCase.GetPools(domain.WithSort(&v1beta1.SortRequest{
			Fields: []*v1beta1.SortField{{Field: "incentives.aprBreakdown.total.upper", Direction: v1beta1.SortDirection_DESCENDING}},
		}))
		s.Require().NoError(err)
		s.Require().Len(byAPR, 3)
		s.Require().Equal([]uint64{2, 1, 3}, []uint64{byAPR[0].GetId(), byAPR[1].GetId(), byAPR[2].GetId()})
	})
}

func (s *PoolsUsecaseTestSuite) newRoutablePool(pool ingesttypes.PoolI, tokenInDenom string, tokenOutDenom string, takerFee osmomath.Dec) domain.RoutablePool {
	cosmWasmPoolsParams := cosmwasmdomain.CosmWasmPoolsParams{
		ScalingFactorGetterCb: domain.UnsetScalingFactorGetterCb,
	}
	routablePool, err := pools.NewRoutablePool(pool, tokenInDenom, tokenOutDenom, takerFee, cosmWasmPoolsParams)
	s.Require().NoError(err)
	return routablePool
}

func (s *PoolsUsecaseTestSuite) newDefaultPoolsUseCase() *usecase.PoolsUsecase {
	routerRepo := routerrepo.New(&log.NoOpLogger{})
	poolsUsecase, err := usecase.NewPoolsUsecase(&domain.PoolsConfig{}, "node-uri-placeholder", routerRepo, domain.UnsetScalingFactorGetterCb, nil, &log.NoOpLogger{})
	s.Require().NoError(err)
	return poolsUsecase
}

// Returns a mock APR fetcher that can be used to test the APR data fetching logic.
func getMockAPRFetcher(shouldForceAPRFetcherError, isAPRDataStale bool) *mocks.MapFetcherMock[uint64, sqspassthroughdomain.PoolAPR] {
	return &mocks.MapFetcherMock[uint64, sqspassthroughdomain.PoolAPR]{
		// Mock GetByKey
		GetByKeyFn: func(key uint64) (sqspassthroughdomain.PoolAPR, time.Time, bool, error) {
			var err error
			if shouldForceAPRFetcherError {
				err = defaultError
			}

			if key != defaultPoolID {
				if err == nil {
					err = fmt.Errorf("%w: %v", datafetchers.ErrKeyNotFound, key)
				}
				return sqspassthroughdomain.PoolAPR{}, defaultTime, isAPRDataStale, err
			}

			return defaultAPRData.PoolAPR, defaultTime, isAPRDataStale, err
		},
	}
}

// Returns a mock fees fetcher that can be used to test the fees data fetching logic.
func getMockFeesFetcher(shouldForceFeesFetcherError, isFeeDataStale bool) *mocks.MapFetcherMock[uint64, sqspassthroughdomain.PoolFee] {
	return &mocks.MapFetcherMock[uint64, sqspassthroughdomain.PoolFee]{
		// Mock GetByKey
		GetByKeyFn: func(key uint64) (sqspassthroughdomain.PoolFee, time.Time, bool, error) {
			var err error
			if shouldForceFeesFetcherError {
				err = defaultError
			}

			if key != defaultPoolID {
				if err == nil {
					err = fmt.Errorf("%w: %v", datafetchers.ErrKeyNotFound, key)
				}
				return sqspassthroughdomain.PoolFee{}, defaultTime, isFeeDataStale, err
			}

			return defaultFeeData.PoolFee, defaultTime, isFeeDataStale, err
		},
	}
}
