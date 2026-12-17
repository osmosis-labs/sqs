package worker_test

import (
	"context"
	"errors"
	"testing"
	"time"

	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/osmosis-labs/osmosis/osmomath"
	"github.com/osmosis-labs/sqs/domain"
	"github.com/osmosis-labs/sqs/domain/mocks"
	ingesttypes "github.com/osmosis-labs/sqs/ingest/types"
	"github.com/osmosis-labs/sqs/log"
	"github.com/osmosis-labs/sqs/router/usecase/routertesting"
	"github.com/osmosis-labs/sqs/tokens/usecase/pricing/worker"
	"github.com/stretchr/testify/suite"
)

type PoolLiquidityComputeWorkerSuite struct {
	routertesting.RouterTestHelper
}

type liquidityResult struct {
	LiquidityCap      osmomath.Int
	LiquidityCapError string
}

const (
	pricingCacheExpiry = 2000

	defaultUpdateHeight uint64 = 2

	defaultPoolID uint64 = 1
)

var (
	defaultPricingRouterConfig = domain.RouterConfig{
		PreferredPoolIDs:    []uint64{},
		MaxRoutes:           5,
		MaxPoolsPerRoute:    3,
		MaxSplitRoutes:      3,
		MinPoolLiquidityCap: 50,
		RouteCacheEnabled:   true,
	}

	defaultScalingFactor = osmomath.NewDec(1_000_000)

	zeroCapitalization = osmomath.ZeroInt()

	zeroPrice = osmomath.ZeroBigDec()

	defaultPrice     = osmomath.NewBigDec(2)
	defaultLiquidity = osmomath.NewInt(1_000_000)

	defaultLiquidityCap = defaultLiquidity.ToLegacyDec().Quo(defaultScalingFactor).MulMut(defaultPrice.Dec()).TruncateInt()

	// Note: we are not testing the error handling of underlying methods.
	// Those are unit-tested in their respective tests.
	// As a result, we only set up the valid cases here.
	defaultScalingFactorMap = map[string]osmomath.Dec{
		UOSMO: defaultScalingFactor,
		USDC:  defaultScalingFactor,
		ATOM:  defaultScalingFactor,
	}

	defaultBlockPriceUpdates = domain.NewPricesResult(
		domain.NewPriceResultEntry(UOSMO, USDC, defaultPrice),
		domain.NewPriceResultEntry(ATOM, USDC, defaultPrice),
	)

	defaultBlockLiquidityUpdates = domain.DenomPoolLiquidityMap{
		UOSMO: {
			TotalLiquidity: defaultLiquidity,
		},
	}

	defaultBlockPoolMetaData = domain.BlockPoolMetadata{
		UpdatedDenoms: map[string]struct{}{
			UOSMO: {},
		},
		DenomPoolLiquidityMap: defaultBlockLiquidityUpdates,

		PoolIDs: map[uint64]struct{}{
			defaultPoolID: {},
		},
	}

	defaultUOSMOBalance = sdk.NewCoin(UOSMO, defaultLiquidity)

	defaultATOMBalance = sdk.NewCoin(ATOM, defaultLiquidity)
)

var stableCoinDenoms = []string{"usdc", "usdt", "dai", "ist"}

func TestPoolLiquidityComputeWorkerSuite(t *testing.T) {
	suite.Run(t, new(PoolLiquidityComputeWorkerSuite))
}

// This is a test validating that given valid price updates
// and block liquidity data, the worker compuetes the pool liqudity capitalization
// overwriting the data in the poolLiquidityHandlerMock.
//
// This is a functional test that tests given correct updates,
// they are propagated in the pool liquidity handler as intended.
// The edge cases of each underlying component are tested by their corresponding unit tests.
func (s *PoolLiquidityComputeWorkerSuite) TestOnPricingUpdate() {
	// Create liquidity pricer
	liquidityPricer := worker.NewLiquidityPricer(USDC, mocks.SetupMockScalingFactorCbFromMap(defaultScalingFactorMap))

	// Set up the tokens pool liquidity mock handler
	poolLiquidityHandlerMock := mocks.TokensPoolLiquidityHandlerMock{
		DenomScalingFactorMap: defaultScalingFactorMap,

		// Note we pre-set zero liquidity cap with zero price
		// to ensure that these are overwritten.
		PoolDenomMetadataMap: domain.PoolDenomMetaDataMap{
			UOSMO: domain.PoolDenomMetaData{
				Price:             zeroPrice,
				TotalLiquidity:    defaultLiquidity,
				TotalLiquidityCap: zeroCapitalization,
			},
		},
	}

	poolHandlerMock := mocks.PoolHandlerMock{
		Pools: []ingesttypes.PoolI{&mocks.MockRoutablePool{ID: defaultPoolID, Balances: sdk.NewCoins(defaultUOSMOBalance)}},
	}

	// Create the worker
	poolLiquidityPricerWorker := worker.NewPoolLiquidityWorker(nil, &poolLiquidityHandlerMock, &poolHandlerMock, liquidityPricer, &log.NoOpLogger{})

	// Create & register mock listener
	mockListener := &mocks.PoolLiquidityPricingMock{}
	poolLiquidityPricerWorker.RegisterListener(mockListener)

	// System under test
	err := poolLiquidityPricerWorker.OnPricingUpdate(context.TODO(), defaultHeight, domain.BlockPoolMetadata{
		UpdatedDenoms: map[string]struct{}{
			UOSMO: {},
		},
		DenomPoolLiquidityMap: defaultBlockLiquidityUpdates,
		PoolIDs: map[uint64]struct{}{
			defaultPoolID: {},
		},
	}, defaultBlockPriceUpdates, USDC)

	s.Require().NoError(err)

	// Validate one pool denom metadata entry is present for UOSMO.
	s.Require().Len(poolLiquidityHandlerMock.PoolDenomMetadataMap, 1)
	result, ok := poolLiquidityHandlerMock.PoolDenomMetadataMap[UOSMO]
	s.Require().True(ok)

	// Assert on specific values.
	s.Require().Equal(result.Price, defaultPrice)
	s.Require().Equal(result.TotalLiquidity, defaultLiquidity)
	s.Require().Equal(result.TotalLiquidityCap.String(), defaultLiquidityCap.String())

	// Validate that the listener mock was called with the relevant height.
	lastHeightCalled := mockListener.GetLastHeightCalled()
	s.Require().Equal(defaultHeight, lastHeightCalled)

	// Validate that the pool liquidity handler mock was called with the relevant pool IDs.
	s.validateLiquidityCapPools(map[uint64]liquidityResult{
		defaultPoolID: {
			LiquidityCap: defaultLiquidityCap,
		},
	}, poolHandlerMock.Pools)
}

// TestRepriceDenomsMetadata tests the StoreHeightForDenom method by following the spec.
func (s *PoolLiquidityComputeWorkerSuite) TestRepriceDenomsMetadata() {
	var (
		defaultUOSMOHeightResult = map[string]uint64{
			UOSMO: defaultUpdateHeight,
		}

		zeroUOSMOHeightResult = map[string]uint64{
			UOSMO: 0,
		}

		laterUOSMOHeightResult = map[string]uint64{
			UOSMO: defaultUpdateHeight + 1,
		}

		// When we fail to retrieve price and, as a result, compute the liquidity capitalization,
		// this is what is returned instead of failing.
		defaultZeroPricePoolDenomMetaDataMapResult = domain.PoolDenomMetaDataMap{
			UOSMO: {
				// Note: set to zero
				Price:          zeroPrice,
				TotalLiquidity: defaultLiquidity,
				// Note: set to zero
				TotalLiquidityCap: zeroCapitalization,
			},
		}
	)

	tests := []struct {
		name string

		preSetUpdateHeightForDenom map[string]uint64

		updateHeight      uint64
		blockPriceUpdates domain.PricesResult
		quoteDenom        string
		blockPoolMetaData domain.BlockPoolMetadata

		expectedUpdatedDenomMetadata domain.PoolDenomMetaDataMap

		expectedDenomHeights map[string]uint64
	}{
		{
			name: "one denom success case",

			updateHeight:      defaultUpdateHeight,
			blockPriceUpdates: defaultBlockPriceUpdates,
			quoteDenom:        USDC,

			blockPoolMetaData: defaultBlockPoolMetaData,

			expectedUpdatedDenomMetadata: domain.PoolDenomMetaDataMap{
				UOSMO: {
					Price:                      defaultPrice,
					TotalLiquidity:             defaultLiquidity,
					TotalLiquidityCap:          defaultLiquidityCap,
					TotalEffectiveLiquidityCap: osmomath.ZeroInt(),
				},
			},

			expectedDenomHeights: defaultUOSMOHeightResult,
		},
		{
			name: "zero denoms -> empty result",

			updateHeight:      defaultUpdateHeight,
			blockPriceUpdates: defaultBlockPriceUpdates,
			quoteDenom:        USDC,

			blockPoolMetaData: domain.BlockPoolMetadata{
				UpdatedDenoms:         map[string]struct{}{},
				DenomPoolLiquidityMap: domain.DenomPoolLiquidityMap{},
			},
			expectedUpdatedDenomMetadata: domain.PoolDenomMetaDataMap{},

			expectedDenomHeights: zeroUOSMOHeightResult,
		},

		{
			name: "one denom - later update exists the height and metadata are not updated",

			updateHeight:      defaultUpdateHeight,
			blockPriceUpdates: defaultBlockPriceUpdates,
			quoteDenom:        USDC,

			// Note: pre-set to this.
			preSetUpdateHeightForDenom: laterUOSMOHeightResult,

			blockPoolMetaData: defaultBlockPoolMetaData,

			// Updates are not applied.
			expectedUpdatedDenomMetadata: domain.PoolDenomMetaDataMap{},

			// Height is not updated.
			expectedDenomHeights: laterUOSMOHeightResult,
		},

		{
			name: "one token, the price is not present, setting the pool liquidity capitalization to zero.",

			updateHeight: defaultUpdateHeight,
			// Note: no price for UOSMO
			blockPriceUpdates: domain.PricesResult{},
			quoteDenom:        USDC,

			blockPoolMetaData: defaultBlockPoolMetaData,

			// Note: zero price result.
			expectedUpdatedDenomMetadata: defaultZeroPricePoolDenomMetaDataMapResult,

			expectedDenomHeights: defaultUOSMOHeightResult,
		},

		{
			name: "one denom, the quote denom is for a different price, setting the pool liquidity capitalization to zero",

			updateHeight:      defaultUpdateHeight,
			blockPriceUpdates: defaultBlockPriceUpdates,
			// Note: different quote denom
			quoteDenom: ATOM,

			// Note: zero price result.
			blockPoolMetaData: defaultBlockPoolMetaData,

			expectedUpdatedDenomMetadata: defaultZeroPricePoolDenomMetaDataMapResult,

			expectedDenomHeights: defaultUOSMOHeightResult,
		},

		{
			name: "two denoms correctly updated",

			updateHeight: defaultUpdateHeight,
			blockPriceUpdates: domain.NewPricesResult(
				domain.NewPriceResultEntry(UOSMO, USDC, defaultPrice),
				domain.NewPriceResultEntry(ATOM, USDC, defaultPrice.QuoRaw(2)), // Note 0.5 default price
			),
			quoteDenom: USDC,

			blockPoolMetaData: domain.BlockPoolMetadata{
				UpdatedDenoms: map[string]struct{}{
					UOSMO: {},
					ATOM:  {},
				},
				DenomPoolLiquidityMap: domain.DenomPoolLiquidityMap{
					UOSMO: {
						TotalLiquidity: defaultLiquidity,
					},
					ATOM: {
						// 2x the liquidity
						TotalLiquidity: defaultLiquidity.Add(defaultLiquidity),
					},
				},
			},

			expectedUpdatedDenomMetadata: domain.PoolDenomMetaDataMap{
				UOSMO: {
					Price:                      defaultPrice,
					TotalLiquidity:             defaultLiquidity,
					TotalLiquidityCap:          defaultLiquidityCap,
					TotalEffectiveLiquidityCap: zeroCapitalization,
				},
				ATOM: {
					Price:          defaultPrice.QuoRaw(2),
					TotalLiquidity: defaultLiquidity.Add(defaultLiquidity),
					// 0.5 price * 2 default liquidity yields the same capitalization
					// result as UOSMO.
					TotalLiquidityCap:          defaultLiquidityCap,
					TotalEffectiveLiquidityCap: zeroCapitalization,
				},
			},

			expectedDenomHeights: map[string]uint64{
				UOSMO: defaultUpdateHeight,
				ATOM:  defaultUpdateHeight,
			},
		},
		{
			name: "one token, denom liquidity map is no present -> liquidity cap is zero",

			updateHeight:      defaultUpdateHeight,
			blockPriceUpdates: defaultBlockPriceUpdates,
			quoteDenom:        USDC,

			blockPoolMetaData: domain.BlockPoolMetadata{
				UpdatedDenoms: map[string]struct{}{
					UOSMO: {},
				},
				// Note: no denom liquidity map set
			},

			// Note: empty result
			expectedUpdatedDenomMetadata: domain.PoolDenomMetaDataMap{
				UOSMO: {
					Price:             defaultPrice,
					TotalLiquidity:    osmomath.ZeroInt(),
					TotalLiquidityCap: zeroCapitalization,
				},
			},

			expectedDenomHeights: defaultUOSMOHeightResult,
		},
		{
			name: "one token, updated denom is not set -> skipped",

			updateHeight:      defaultUpdateHeight,
			blockPriceUpdates: defaultBlockPriceUpdates,
			quoteDenom:        USDC,

			blockPoolMetaData: domain.BlockPoolMetadata{
				// Note: no updated denoms set
				DenomPoolLiquidityMap: defaultBlockLiquidityUpdates,
			},

			// Note: empty result
			expectedUpdatedDenomMetadata: domain.PoolDenomMetaDataMap{},

			expectedDenomHeights: zeroUOSMOHeightResult,
		},
	}

	for _, tt := range tests {
		s.T().Run(tt.name, func(t *testing.T) {
			// Create liquidity pricer
			liquidityPricer := worker.NewLiquidityPricer(USDC, mocks.SetupMockScalingFactorCbFromMap(defaultScalingFactorMap))

			// Set up the tokens pool liquidity mock handler
			poolLiquidityHandlerMock := mocks.TokensPoolLiquidityHandlerMock{
				DenomScalingFactorMap: defaultScalingFactorMap,
			}

			// Create the worker
			poolLiquidityPricerWorker := worker.NewPoolLiquidityWorker(nil, &poolLiquidityHandlerMock, nil, liquidityPricer, &log.NoOpLogger{})

			// Pre-set the height for each denom.
			for denom, height := range tt.preSetUpdateHeightForDenom {
				poolLiquidityPricerWorker.StoreHeightForDenom(denom, height)
			}

			// System under test
			poolDenomMetadata := poolLiquidityPricerWorker.RepriceDenomsMetadata(tt.updateHeight, tt.blockPriceUpdates, tt.quoteDenom, tt.blockPoolMetaData)

			// Check the result
			s.validatePoolDenomMetadata(tt.expectedUpdatedDenomMetadata, poolDenomMetadata)

			// Check the height is stored correctly
			for denom, expectedHeight := range tt.expectedDenomHeights {
				actualHeight := poolLiquidityPricerWorker.GetHeightForDenom(denom)

				s.Require().Equal(expectedHeight, actualHeight)
			}
		})
	}
}

// Validates that pools emptied of all balances are skipped by the effective liquidity cap
// computation instead of panicking on an empty balance set.
func (s *PoolLiquidityComputeWorkerSuite) TestCreatePoolDenomMetaData_EmptiedPools() {
	const (
		drainedPoolID = defaultPoolID + 1
		stalePoolID   = defaultPoolID + 2
	)

	liquidityPricer := worker.NewLiquidityPricer(USDC, mocks.SetupMockScalingFactorCbFromMap(defaultScalingFactorMap))
	poolLiquidityHandlerMock := mocks.TokensPoolLiquidityHandlerMock{
		DenomScalingFactorMap: defaultScalingFactorMap,
	}
	poolHandlerMock := mocks.PoolHandlerMock{
		Pools: []ingesttypes.PoolI{
			&mocks.MockRoutablePool{ID: defaultPoolID, Balances: sdk.NewCoins(defaultUOSMOBalance)},
			// Both emptied: every order cancelled, no balances left.
			&mocks.MockRoutablePool{ID: drainedPoolID},
			&mocks.MockRoutablePool{ID: stalePoolID},
		},
	}

	tokens := &mocks.TokensUsecaseMock{GetChainScalingFactorByDenomMutFunc: poolLiquidityHandlerMock.GetChainScalingFactorByDenomMut}
	poolLiquidityPricerWorker := worker.NewPoolLiquidityWorker(tokens, &poolLiquidityHandlerMock, &poolHandlerMock, liquidityPricer, &log.NoOpLogger{})

	blockPoolMetadata := domain.BlockPoolMetadata{
		DenomPoolLiquidityMap: domain.DenomPoolLiquidityMap{
			UOSMO: {
				TotalLiquidity: defaultLiquidity,
				Pools: map[uint64]osmomath.Int{
					defaultPoolID: defaultLiquidity,
					// Drained in the liquidity map.
					drainedPoolID: osmomath.ZeroInt(),
					// Liquidity map entry not yet drained while the pool is already empty.
					stalePoolID: defaultLiquidity,
				},
			},
		},
	}

	// System under test
	poolDenomMetadata, err := poolLiquidityPricerWorker.CreatePoolDenomMetaData(UOSMO, defaultHeight, defaultBlockPriceUpdates, USDC, blockPoolMetadata)
	s.Require().NoError(err)

	// Only the pool that still holds balances counts towards the effective liquidity cap.
	s.Require().Equal(defaultLiquidityCap, poolDenomMetadata.TotalLiquidityCap)
	s.Require().Equal(defaultLiquidityCap, poolDenomMetadata.TotalEffectiveLiquidityCap)
}

// Tests the helper for determining if denom repricing should be skipped.
func (s *PoolLiquidityComputeWorkerSuite) TestShouldSkipDenomRepricing() {
	tests := []struct {
		name string

		updatedBlockDenom  string
		preSetUpdateHeight uint64
		updateHeight       uint64

		expected bool
	}{
		{
			name: "do not skip",

			updatedBlockDenom: UOSMO,
			updateHeight:      defaultHeight,

			expected: false,
		},
		{
			name: "skip: later update height present",

			updatedBlockDenom: UOSMO,
			// pre-set later update height.
			preSetUpdateHeight: defaultHeight + 1,
			updateHeight:       defaultHeight,

			expected: true,
		},
		{
			name: "skip: denom is gamm share",

			updatedBlockDenom: worker.GammSharePrefix,
			// pre-set later update height.
			preSetUpdateHeight: defaultHeight + 1,
			updateHeight:       defaultHeight,

			expected: true,
		},
	}

	for _, tt := range tests {
		s.T().Run(tt.name, func(t *testing.T) {
			// Create the worker
			// Note: all inputs are irrelevant for this test.
			poolLiquidityPricerWorker := worker.NewPoolLiquidityWorker(nil, nil, nil, nil, &log.NoOpLogger{})

			// Pre-set the height for the denom.
			poolLiquidityPricerWorker.StoreHeightForDenom(tt.updatedBlockDenom, tt.preSetUpdateHeight)

			// System under test
			actual := poolLiquidityPricerWorker.ShouldSkipDenomRepricing(tt.updatedBlockDenom, tt.updateHeight)

			s.Require().Equal(tt.expected, actual)
		})

	}
}

func (s *PoolLiquidityComputeWorkerSuite) TestRepricePoolLiquidityCap() {
	tests := []struct {
		name string

		existingPools []ingesttypes.PoolI
		poolIDs       map[uint64]struct{}

		// updateHeight      uint64
		blockPriceUpdates domain.PricesResult
		quoteDenom        string

		expectedLiquidityResultByID map[uint64]liquidityResult

		expectError error
	}{
		{
			name: "one pool, one coin in balance",

			poolIDs: map[uint64]struct{}{
				defaultPoolID: {},
			},

			existingPools:     []ingesttypes.PoolI{&mocks.MockRoutablePool{ID: defaultPoolID, Balances: sdk.NewCoins(defaultUOSMOBalance)}},
			blockPriceUpdates: defaultBlockPriceUpdates,
			quoteDenom:        USDC,

			expectedLiquidityResultByID: map[uint64]liquidityResult{
				defaultPoolID: {
					LiquidityCap: defaultLiquidityCap,
				},
			},
		},
		{
			name: "two pools, one with two coins in balance",

			poolIDs: map[uint64]struct{}{
				defaultPoolID:     {},
				defaultPoolID + 1: {},
			},

			existingPools: []ingesttypes.PoolI{
				// UOSMO: 1x default balance, ATOM: 1x default balance
				&mocks.MockRoutablePool{ID: defaultPoolID, Balances: sdk.NewCoins(defaultUOSMOBalance, defaultATOMBalance)},

				// UOSMO: 3x default balance
				&mocks.MockRoutablePool{ID: defaultPoolID + 1, Balances: sdk.NewCoins(defaultUOSMOBalance.Add(defaultUOSMOBalance).Add(defaultUOSMOBalance))},
			},
			blockPriceUpdates: defaultBlockPriceUpdates,
			quoteDenom:        USDC,

			expectedLiquidityResultByID: map[uint64]liquidityResult{
				defaultPoolID: {
					LiquidityCap: defaultLiquidityCap.Add(defaultLiquidityCap),
				},

				defaultPoolID + 1: {
					LiquidityCap: defaultLiquidityCap.Add(defaultLiquidityCap).Add(defaultLiquidityCap),
				},
			},
		},
		{
			name: "two pools in state but only one is refreshed, one with two coins in balance",

			poolIDs: map[uint64]struct{}{
				// Only default + 1 is refreshed
				defaultPoolID + 1: {},
			},

			existingPools: []ingesttypes.PoolI{
				// UOSMO: 1x default balance, ATOM: 1x default balance, zero capitalization set
				&mocks.MockRoutablePool{ID: defaultPoolID, Balances: sdk.NewCoins(defaultUOSMOBalance, defaultATOMBalance), PoolLiquidityCap: zeroCapitalization},

				// UOSMO: 3x default balance
				&mocks.MockRoutablePool{ID: defaultPoolID + 1, Balances: sdk.NewCoins(defaultUOSMOBalance.Add(defaultUOSMOBalance).Add(defaultUOSMOBalance))},
			},
			blockPriceUpdates: defaultBlockPriceUpdates,
			quoteDenom:        USDC,

			expectedLiquidityResultByID: map[uint64]liquidityResult{
				defaultPoolID: {
					LiquidityCap: zeroCapitalization,
				},

				defaultPoolID + 1: {
					LiquidityCap: defaultLiquidityCap.Add(defaultLiquidityCap).Add(defaultLiquidityCap),
				},
			},
		},
		{
			name: "invalid quote denom -> zero capitalization & error set",

			poolIDs: map[uint64]struct{}{
				defaultPoolID: {},
			},

			existingPools:     []ingesttypes.PoolI{&mocks.MockRoutablePool{ID: defaultPoolID, Balances: sdk.NewCoins(defaultUOSMOBalance)}},
			blockPriceUpdates: defaultBlockPriceUpdates,
			quoteDenom:        ATOM,

			expectedLiquidityResultByID: map[uint64]liquidityResult{
				defaultPoolID: {
					LiquidityCap:      zeroCapitalization,
					LiquidityCapError: worker.FormatLiquidityCapErrorStr(UOSMO),
				},
			},
		},
		{
			name: "empty price -> zero capitalization & error set",

			poolIDs: map[uint64]struct{}{
				defaultPoolID: {},
			},

			existingPools:     []ingesttypes.PoolI{&mocks.MockRoutablePool{ID: defaultPoolID, Balances: sdk.NewCoins(defaultUOSMOBalance)}},
			blockPriceUpdates: domain.PricesResult{},
			quoteDenom:        USDC,

			expectedLiquidityResultByID: map[uint64]liquidityResult{
				defaultPoolID: {
					LiquidityCap:      zeroCapitalization,
					LiquidityCapError: worker.FormatLiquidityCapErrorStr(UOSMO),
				},
			},
		},
		{
			// A block that changed no pool prices no denom. The pool must keep its cap.
			name: "empty pool IDs -> no pool is repriced",

			poolIDs: map[uint64]struct{}{},

			existingPools:     []ingesttypes.PoolI{&mocks.MockRoutablePool{ID: defaultPoolID, Balances: sdk.NewCoins(defaultUOSMOBalance), PoolLiquidityCap: defaultLiquidityCap}},
			blockPriceUpdates: domain.PricesResult{},
			quoteDenom:        USDC,

			expectedLiquidityResultByID: map[uint64]liquidityResult{
				defaultPoolID: {
					LiquidityCap: defaultLiquidityCap,
				},
			},
		},
		{
			name: "nil pool IDs -> no pool is repriced",

			poolIDs: nil,

			existingPools:     []ingesttypes.PoolI{&mocks.MockRoutablePool{ID: defaultPoolID, Balances: sdk.NewCoins(defaultUOSMOBalance), PoolLiquidityCap: defaultLiquidityCap}},
			blockPriceUpdates: domain.PricesResult{},
			quoteDenom:        USDC,

			expectedLiquidityResultByID: map[uint64]liquidityResult{
				defaultPoolID: {
					LiquidityCap: defaultLiquidityCap,
				},
			},
		},
	}

	for _, tt := range tests {
		s.T().Run(tt.name, func(t *testing.T) {
			// Create liquidity pricer
			liquidityPricer := worker.NewLiquidityPricer(tt.quoteDenom, mocks.SetupMockScalingFactorCbFromMap(defaultScalingFactorMap))

			// Create pool handler mock
			poolHandlerMock := &mocks.PoolHandlerMock{
				Pools: tt.existingPools,
			}

			// Create the worker
			poolLiquidityPricerWorker := worker.NewPoolLiquidityWorker(nil, nil, poolHandlerMock, liquidityPricer, &log.NoOpLogger{})

			// System under test
			err := poolLiquidityPricerWorker.RepricePoolLiquidityCap(tt.poolIDs, tt.blockPriceUpdates, tt.quoteDenom)

			// Check the result
			if tt.expectError != nil {
				s.Require().Error(err)
				s.Require().ErrorIs(err, tt.expectError)
				return
			}

			// Convert all pools pre-set in state to the pool IDs
			// used for assertions.
			expectedPoolIDs := make([]uint64, 0, len(tt.existingPools))
			for _, pool := range tt.existingPools {
				expectedPoolIDs = append(expectedPoolIDs, pool.GetId())
			}

			// Get pools
			actualPools, _, err := poolHandlerMock.GetPools(domain.WithPoolIDFilter(expectedPoolIDs))
			s.Require().Equal(len(tt.expectedLiquidityResultByID), len(poolHandlerMock.Pools))

			// Validate that liquidity cap is set correctly on each pool
			s.validateLiquidityCapPools(tt.expectedLiquidityResultByID, actualPools)
		})
	}
}

// replacingPoolHandler stores newer, the next block's version of a pool, right after the
// pricer first reads the pools, as ingest can while pricing runs.
type replacingPoolHandler struct {
	*mocks.PoolHandlerMock
	newer    ingesttypes.PoolI
	replaced bool
}

func (h *replacingPoolHandler) GetPools(opts ...domain.PoolsOption) ([]ingesttypes.PoolI, uint64, error) {
	pools, n, err := h.PoolHandlerMock.GetPools(opts...)
	if !h.replaced {
		h.replaced = true
		h.Pools = []ingesttypes.PoolI{h.newer}
	}
	return pools, n, err
}

// TestRepricePoolLiquidityCap_KeepsNewerPool checks that repricing doesn't put an older
// version of a pool back over one a later block stored while it was being priced, and that
// it prices the newer version, which ingest stored with the older version's cap.
func (s *PoolLiquidityComputeWorkerSuite) TestRepricePoolLiquidityCap_KeepsNewerPool() {
	older := &mocks.MockRoutablePool{ID: defaultPoolID, Balances: sdk.NewCoins(defaultUOSMOBalance)}
	newer := &mocks.MockRoutablePool{ID: defaultPoolID, Balances: sdk.NewCoins(defaultUOSMOBalance.AddAmount(defaultLiquidity))}
	handler := &replacingPoolHandler{PoolHandlerMock: &mocks.PoolHandlerMock{Pools: []ingesttypes.PoolI{older}}, newer: newer}

	liquidityPricer := worker.NewLiquidityPricer(USDC, mocks.SetupMockScalingFactorCbFromMap(defaultScalingFactorMap))
	pricerWorker := worker.NewPoolLiquidityWorker(nil, nil, handler, liquidityPricer, &log.NoOpLogger{})

	err := pricerWorker.RepricePoolLiquidityCap(map[uint64]struct{}{defaultPoolID: {}}, defaultBlockPriceUpdates, USDC)
	s.Require().NoError(err)

	s.Require().Len(handler.Pools, 1)
	s.Require().Same(newer, handler.Pools[0])

	// The newer version is priced from its own balances, with the same prices.
	expectedCap, expectedCapErr := liquidityPricer.PriceBalances(newer.Balances, defaultBlockPriceUpdates)
	s.Require().True(expectedCap.IsPositive())
	s.Require().True(expectedCap.GT(older.GetLiquidityCap()))
	s.Require().Equal(expectedCap.String(), newer.GetLiquidityCap().String())
	s.Require().Equal(expectedCapErr, newer.GetLiquidityCapError())

	// The election runs on the stored, newer version only.
	s.Require().Equal([][]ingesttypes.PoolI{{newer}}, handler.CanonicalOrderbookUpdates)
}

// TestRepricePoolLiquidityCap_UpdatesCanonicalOrderbooksWithoutStoring checks that repricing sets the
// liquidity cap on the stored pool, hands it to the canonical orderbook election, and does not write
// the pool map.
func (s *PoolLiquidityComputeWorkerSuite) TestRepricePoolLiquidityCap_UpdatesCanonicalOrderbooksWithoutStoring() {
	pool := &mocks.MockRoutablePool{ID: defaultPoolID, Balances: sdk.NewCoins(defaultUOSMOBalance)}
	handler := &mocks.PoolHandlerMock{
		Pools: []ingesttypes.PoolI{pool},
		// A failing store must not matter: the pricer does not store.
		ForceStorePoolsError: errors.New("store must not be called"),
	}

	liquidityPricer := worker.NewLiquidityPricer(USDC, mocks.SetupMockScalingFactorCbFromMap(defaultScalingFactorMap))
	pricerWorker := worker.NewPoolLiquidityWorker(nil, nil, handler, liquidityPricer, &log.NoOpLogger{})

	s.Require().NoError(pricerWorker.RepricePoolLiquidityCap(map[uint64]struct{}{defaultPoolID: {}}, defaultBlockPriceUpdates, USDC))

	s.Require().Len(handler.Pools, 1)
	s.Require().Same(pool, handler.Pools[0])
	s.Require().True(pool.GetLiquidityCap().IsPositive())

	s.Require().Len(handler.CanonicalOrderbookUpdates, 1)
	s.Require().Len(handler.CanonicalOrderbookUpdates[0], 1)
	s.Require().Same(pool, handler.CanonicalOrderbookUpdates[0][0])
}

// validatePoolDenomMetadata validates the pool denom metadata map.
func (s *PoolLiquidityComputeWorkerSuite) validatePoolDenomMetadata(expected domain.PoolDenomMetaDataMap, actual domain.PoolDenomMetaDataMap) {
	s.Require().Equal(len(expected), len(actual))
	for denom, expectedDenomMetadata := range expected {
		actualDenomMetadata, ok := actual[denom]
		s.Require().True(ok)

		s.Require().Equal(expectedDenomMetadata, actualDenomMetadata)
	}
}

// validateLiquidityCapPools validate that liquidity cap is set correctly on each pool.
func (s *PoolLiquidityComputeWorkerSuite) validateLiquidityCapPools(expectedLiquidityResultMap map[uint64]liquidityResult, actualPools []ingesttypes.PoolI) {
	for _, pool := range actualPools {

		expectedLiquidityResult, ok := expectedLiquidityResultMap[pool.GetId()]
		s.Require().True(ok)

		s.Require().Equal(expectedLiquidityResult.LiquidityCap, pool.GetLiquidityCap())
		s.Require().Equal(expectedLiquidityResult.LiquidityCapError, pool.GetLiquidityCapError())
	}
}

// TestRepricePoolLiquidityCap_UsesLastKnownPrice checks that a denom the block's prices miss is
// priced at its last known price, so a pool's cap does not drop to zero, that the block's prices
// are not changed, and that a last known price older than the max age is not used.
func (s *PoolLiquidityComputeWorkerSuite) TestRepricePoolLiquidityCap_UsesLastKnownPrice() {
	poolIDs := map[uint64]struct{}{defaultPoolID: {}}
	pricesWithoutOSMO := domain.NewPricesResult(domain.NewPriceResultEntry(ATOM, USDC, defaultPrice))

	newPool := func() *mocks.MockRoutablePool {
		return &mocks.MockRoutablePool{ID: defaultPoolID, Balances: sdk.NewCoins(defaultUOSMOBalance, defaultATOMBalance)}
	}

	setup := func(pool *mocks.MockRoutablePool) (*worker.PoolLiquidityPricerWorker, *time.Time) {
		liquidityPricer := worker.NewLiquidityPricer(USDC, mocks.SetupMockScalingFactorCbFromMap(defaultScalingFactorMap))
		pricerWorker := worker.NewPoolLiquidityWorker(nil, nil, &mocks.PoolHandlerMock{Pools: []ingesttypes.PoolI{pool}}, liquidityPricer, &log.NoOpLogger{})
		now := time.Unix(1_000_000, 0)
		pricerWorker.SetNow(func() time.Time { return now })
		return pricerWorker, &now
	}

	s.Run("missing price uses the last known one", func() {
		pool := newPool()
		pricerWorker, _ := setup(pool)

		s.Require().NoError(pricerWorker.RepricePoolLiquidityCap(poolIDs, defaultBlockPriceUpdates, USDC))
		fullCap := pool.GetLiquidityCap()
		s.Require().True(fullCap.IsPositive())

		s.Require().NoError(pricerWorker.RepricePoolLiquidityCap(poolIDs, pricesWithoutOSMO, USDC))
		s.Require().Equal(fullCap.String(), pool.GetLiquidityCap().String())
		s.Require().Empty(pool.GetLiquidityCapError())

		// The block's prices are left as they were.
		s.Require().True(pricesWithoutOSMO.GetPriceForDenom(UOSMO, USDC).IsZero())
	})

	s.Run("no last known price leaves the denom unpriced", func() {
		pool := newPool()
		pricerWorker, _ := setup(pool)

		s.Require().NoError(pricerWorker.RepricePoolLiquidityCap(poolIDs, pricesWithoutOSMO, USDC))
		s.Require().Equal(defaultLiquidityCap.String(), pool.GetLiquidityCap().String())
		s.Require().Equal(worker.FormatLiquidityCapErrorStr(UOSMO), pool.GetLiquidityCapError())
	})

	s.Run("expired last known price is not used", func() {
		pool := newPool()
		pricerWorker, now := setup(pool)

		s.Require().NoError(pricerWorker.RepricePoolLiquidityCap(poolIDs, defaultBlockPriceUpdates, USDC))

		*now = now.Add(worker.LastKnownPriceMaxAge + time.Second)
		s.Require().NoError(pricerWorker.RepricePoolLiquidityCap(poolIDs, pricesWithoutOSMO, USDC))
		s.Require().Equal(defaultLiquidityCap.String(), pool.GetLiquidityCap().String())
		s.Require().Equal(worker.FormatLiquidityCapErrorStr(UOSMO), pool.GetLiquidityCapError())
	})

	s.Run("prices of a run below the floor set the caps of that run only", func() {
		pool := newPool()
		pricerWorker, _ := setup(pool)

		s.Require().NoError(pricerWorker.RepricePoolLiquidityCapUnfloored(poolIDs, defaultBlockPriceUpdates, USDC))
		s.Require().Equal(defaultLiquidityCap.Add(defaultLiquidityCap).String(), pool.GetLiquidityCap().String())
		s.Require().Empty(pool.GetLiquidityCapError())

		// The floored run does not price OSMO. Its unfloored price is not used.
		s.Require().NoError(pricerWorker.RepricePoolLiquidityCap(poolIDs, pricesWithoutOSMO, USDC))
		s.Require().Equal(defaultLiquidityCap.String(), pool.GetLiquidityCap().String())
		s.Require().Equal(worker.FormatLiquidityCapErrorStr(UOSMO), pool.GetLiquidityCapError())
	})

	s.Run("a block without pools keeps its prices and reprices nothing", func() {
		pool := newPool()
		pricerWorker, _ := setup(pool)

		// A pricing run can price denoms for a block that changed no pool, when the work of
		// a failed run is retried with it.
		s.Require().NoError(pricerWorker.RepricePoolLiquidityCap(nil, defaultBlockPriceUpdates, USDC))
		s.Require().True(pool.GetLiquidityCap().IsNil() || pool.GetLiquidityCap().IsZero())

		s.Require().NoError(pricerWorker.RepricePoolLiquidityCap(poolIDs, pricesWithoutOSMO, USDC))
		s.Require().Equal(defaultLiquidityCap.Add(defaultLiquidityCap).String(), pool.GetLiquidityCap().String())
		s.Require().Empty(pool.GetLiquidityCapError())
	})
}

// TestOnPricingUpdate_BlockWithoutPoolsKeepsCaps checks, with the pools use case and not its mock,
// that the pricing update of a block that changed no pool leaves every pool's liquidity cap as it
// was. Such a block prices no denom. The pools use case reads a nil pool ID filter as "no filter",
// so the update once repriced every pool with no prices and set all caps to zero.
func (s *PoolLiquidityComputeWorkerSuite) TestOnPricingUpdate_BlockWithoutPoolsKeepsCaps() {
	mainnetUsecase := s.SetupRouterAndPoolsUsecase(s.SetupMainnetState())

	pools, _, err := mainnetUsecase.Pools.GetPools()
	s.Require().NoError(err)
	s.Require().NotEmpty(pools)

	capsBefore := make(map[uint64]string, len(pools))
	withPositiveCap := 0
	for _, pool := range pools {
		capsBefore[pool.GetId()] = pool.GetLiquidityCap().String()
		if pool.GetLiquidityCap().IsPositive() {
			withPositiveCap++
		}
	}
	s.Require().Positive(withPositiveCap)

	liquidityPricer := worker.NewLiquidityPricer(USDC, mocks.SetupMockScalingFactorCbFromMap(defaultScalingFactorMap))
	pricerWorker := worker.NewPoolLiquidityWorker(mainnetUsecase.Tokens, mainnetUsecase.Tokens, mainnetUsecase.Pools, liquidityPricer, &log.NoOpLogger{})

	for _, poolIDs := range []map[uint64]struct{}{nil, {}} {
		err := pricerWorker.OnPricingUpdate(context.Background(), defaultHeight, domain.BlockPoolMetadata{PoolIDs: poolIDs}, domain.PricesResult{}, USDC)
		s.Require().NoError(err)

		poolsAfter, _, err := mainnetUsecase.Pools.GetPools()
		s.Require().NoError(err)
		s.Require().Len(poolsAfter, len(pools))
		for _, pool := range poolsAfter {
			s.Require().Equal(capsBefore[pool.GetId()], pool.GetLiquidityCap().String(), "pool %d", pool.GetId())
		}
	}
}

type countingPoolHandler struct {
	mocks.PoolHandlerMock
	queries [][]uint64
}

func (h *countingPoolHandler) GetPools(opts ...domain.PoolsOption) ([]ingesttypes.PoolI, uint64, error) {
	var options domain.PoolsOptions
	for _, opt := range opts {
		opt(&options)
	}
	h.queries = append(h.queries, options.Filter.PoolId)
	return h.PoolHandlerMock.GetPools(opts...)
}

func (s *PoolLiquidityComputeWorkerSuite) TestEffectiveLiquidityBatch() {
	handler := &countingPoolHandler{}
	handler.Pools = []ingesttypes.PoolI{
		&mocks.MockRoutablePool{ID: 1, Balances: sdk.NewCoins(defaultUOSMOBalance, defaultATOMBalance)},
		// Exactly 1% of the larger balance is below the strict threshold.
		&mocks.MockRoutablePool{ID: 2, Balances: sdk.NewCoins(defaultUOSMOBalance, sdk.NewCoin(ATOM, defaultLiquidity.QuoRaw(100)))},
	}
	lookups := 0
	scale := mocks.SetupMockScalingFactorCbFromMap(defaultScalingFactorMap)
	tokens := &mocks.TokensUsecaseMock{GetChainScalingFactorByDenomMutFunc: func(denom string) (osmomath.Dec, error) {
		lookups++
		return scale(denom)
	}}
	w := worker.NewPoolLiquidityWorker(tokens, nil, handler, worker.NewLiquidityPricer(USDC, scale), &log.NoOpLogger{})
	block := domain.BlockPoolMetadata{
		UpdatedDenoms:         map[string]struct{}{UOSMO: {}, ATOM: {}},
		PoolIDs:               map[uint64]struct{}{1: {}},
		DenomPoolLiquidityMap: domain.DenomPoolLiquidityMap{},
	}
	for _, denom := range []string{UOSMO, ATOM} {
		block.DenomPoolLiquidityMap[denom] = domain.DenomPoolLiquidityData{TotalLiquidity: defaultLiquidity.MulRaw(2), Pools: map[uint64]osmomath.Int{1: defaultLiquidity, 2: defaultLiquidity, 3: osmomath.ZeroInt()}}
	}
	result := w.RepriceDenomsMetadata(defaultHeight, defaultBlockPriceUpdates, USDC, block)
	s.Require().Len(handler.queries, 1)
	s.Require().ElementsMatch([]uint64{1, 2}, handler.queries[0])
	s.Require().Equal(4, lookups)
	for denom := range block.UpdatedDenoms {
		s.Require().Equal(defaultLiquidityCap, result[denom].TotalEffectiveLiquidityCap)
		standalone, err := w.CreatePoolDenomMetaData(denom, defaultHeight, defaultBlockPriceUpdates, USDC, block)
		s.Require().NoError(err)
		s.Require().Equal(standalone, result[denom])
	}
	// Missing scaling factors must leave the effective cap unset without
	// losing the denom's total or borrowing the previous update's results.
	tokens.GetChainScalingFactorByDenomMutFunc = func(string) (osmomath.Dec, error) { return osmomath.Dec{}, errors.New("missing scale") }
	result = w.RepriceDenomsMetadata(defaultHeight+1, defaultBlockPriceUpdates, USDC, block)
	for denom := range block.UpdatedDenoms {
		s.Require().True(result[denom].TotalEffectiveLiquidityCap.IsNil())
		s.Require().Equal(defaultLiquidityCap.MulRaw(2), result[denom].TotalLiquidityCap)
	}
}
