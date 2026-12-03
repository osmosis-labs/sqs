package usecase_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/osmosis-labs/osmosis/v31/app"
	osmoingesttypes "github.com/osmosis-labs/osmosis/v31/ingest/types"
	prototypes "github.com/osmosis-labs/osmosis/v31/ingest/types/proto/types"

	"github.com/osmosis-labs/sqs/domain"
	"github.com/osmosis-labs/sqs/domain/mocks"
	"github.com/osmosis-labs/sqs/domain/mvc"
	ingesttypes "github.com/osmosis-labs/sqs/ingest/types"
	"github.com/osmosis-labs/sqs/ingest/usecase"
	"github.com/osmosis-labs/sqs/log"
)

// Validates that a first block that fails before its completion is signalled does not leave
// every later block waiting for it: the next block carrying all pools is processed as the
// first block, and regular blocks follow.
func TestProcessBlockData_FirstBlockFailureDoesNotBlockLaterBlocks(t *testing.T) {
	const (
		// Above the pool count that marks a block as the first one after start-up.
		firstBlockPoolCount = 500

		processTimeout = 30 * time.Second
	)

	var (
		errStorePools = errors.New("store pools failed")
		failStore     = true
	)

	poolsUsecase := &mocks.PoolsUsecaseMock{
		StorePoolsFunc: func([]ingesttypes.PoolI) error {
			if failStore {
				return errStorePools
			}
			return nil
		},
		GetAllOrderbookPoolIDsFunc: func() ([]domain.CanonicalOrderBooksResult, error) {
			return nil, nil
		},
	}

	ingester, err := usecase.NewIngestUsecase(
		poolsUsecase,
		&mocks.RouterUsecaseMock{},
		&mocks.RouterUsecaseMock{},
		&mocks.TokensUsecaseMock{},
		&mocks.ChainInfoUsecaseMock{},
		app.MakeEncodingConfig().Marshaler,
		&mocks.PricingWorkerMock{},
		&mocks.CandidateRouteSearchDataWorkerMock{},
		nil,
		nil, // transmuter status tracker
		&log.NoOpLogger{},
	)
	require.NoError(t, err)

	// Pool data that fails to parse is skipped, so empty entries make a block of the first
	// block's size without any real pool.
	firstBlockPools := make([]*prototypes.PoolData, firstBlockPoolCount)
	for i := range firstBlockPools {
		firstBlockPools[i] = &prototypes.PoolData{}
	}

	process := func(height uint64, pools []*prototypes.PoolData) error {
		result := make(chan error, 1)
		go func() {
			result <- ingester.ProcessBlockData(context.Background(), height, osmoingesttypes.TakerFeeMap{}, pools)
		}()

		select {
		case err := <-result:
			return err
		case <-time.After(processTimeout):
			t.Fatalf("block %d did not finish processing: it is waiting for a first block that never completed", height)
			return nil
		}
	}

	// The first block fails before reaching the point where its completion is signalled.
	require.ErrorIs(t, process(10, firstBlockPools), errStorePools)

	// The node re-sends all pools on the next block, which must be processed.
	failStore = false
	require.NoError(t, process(11, firstBlockPools))

	// A regular block after it must not wait either.
	require.NoError(t, process(12, []*prototypes.PoolData{{}}))
}

// Validates the order of the first block's steps: the synchronous pricing run, then the search
// data recomputed from the caps it set, then the background run. Candidate route search reads
// the pool liquidity caps from the search data, so a background run queued before the
// recomputation would see the caps of before the first run, all zero.
func TestProcessBlockData_FirstBlockRecomputesSearchDataBeforeBackgroundPricing(t *testing.T) {
	// Above the pool count that marks a block as the first one after start-up.
	const firstBlockPoolCount = 500

	var steps []string
	pricingWorker := &mocks.PricingWorkerMock{
		UpdatePricesSyncFunc: func(context.Context, uint64, domain.BlockPoolMetadata) {
			steps = append(steps, "price sync")
		},
		UpdatePricesAsyncFunc: func(context.Context, uint64, domain.BlockPoolMetadata) {
			steps = append(steps, "price async")
		},
	}
	searchDataWorker := &mocks.CandidateRouteSearchDataWorkerMock{
		ComputeSearchDataSyncFunc: func(context.Context, uint64, domain.BlockPoolMetadata) error {
			steps = append(steps, "search data")
			return nil
		},
	}

	ingester, err := usecase.NewIngestUsecase(
		&mocks.PoolsUsecaseMock{
			StorePoolsFunc: func([]ingesttypes.PoolI) error { return nil },
			GetAllOrderbookPoolIDsFunc: func() ([]domain.CanonicalOrderBooksResult, error) {
				return nil, nil
			},
		},
		&mocks.RouterUsecaseMock{},
		&mocks.RouterUsecaseMock{},
		&mocks.TokensUsecaseMock{},
		&mocks.ChainInfoUsecaseMock{},
		app.MakeEncodingConfig().Marshaler,
		pricingWorker,
		searchDataWorker,
		nil,
		nil, // transmuter status tracker
		&log.NoOpLogger{},
	)
	require.NoError(t, err)

	// Pool data that fails to parse is skipped, so empty entries make a block of the first
	// block's size without any real pool.
	firstBlockPools := make([]*prototypes.PoolData, firstBlockPoolCount)
	for i := range firstBlockPools {
		firstBlockPools[i] = &prototypes.PoolData{}
	}

	require.NoError(t, ingester.ProcessBlockData(context.Background(), 10, osmoingesttypes.TakerFeeMap{}, firstBlockPools))
	require.Equal(t, []string{"search data", "price sync", "search data", "price async"}, steps)
}

// Validates that a first block after start-up that does not carry all pools is refused once, so
// that the node, which sends all pools only after a failed block, sends them with the next one.
// A block carrying all pools is then the first block. It is refused only once, so a chain with
// fewer pools than the first block threshold still starts.
func TestProcessBlockData_RefusesPartialFirstBlockOnce(t *testing.T) {
	// Above the pool count that marks a block as the first one after start-up.
	const firstBlockPoolCount = 500

	newIngester := func(syncRuns *int) mvc.IngestUsecase {
		ingester, err := usecase.NewIngestUsecase(
			&mocks.PoolsUsecaseMock{
				StorePoolsFunc: func([]ingesttypes.PoolI) error { return nil },
				GetAllOrderbookPoolIDsFunc: func() ([]domain.CanonicalOrderBooksResult, error) {
					return nil, nil
				},
			},
			&mocks.RouterUsecaseMock{},
			&mocks.RouterUsecaseMock{},
			&mocks.TokensUsecaseMock{},
			&mocks.ChainInfoUsecaseMock{},
			app.MakeEncodingConfig().Marshaler,
			&mocks.PricingWorkerMock{
				UpdatePricesSyncFunc: func(context.Context, uint64, domain.BlockPoolMetadata) { *syncRuns++ },
			},
			&mocks.CandidateRouteSearchDataWorkerMock{},
			nil,
			nil, // transmuter status tracker
			&log.NoOpLogger{},
		)
		require.NoError(t, err)
		return ingester
	}

	// Pool data that fails to parse is skipped, so empty entries make blocks of any size without real pools.
	allPools := make([]*prototypes.PoolData, firstBlockPoolCount)
	for i := range allPools {
		allPools[i] = &prototypes.PoolData{}
	}
	changedPools := []*prototypes.PoolData{{}}

	t.Run("partial block refused, then all pools", func(t *testing.T) {
		syncRuns := 0
		ingester := newIngester(&syncRuns)

		require.Error(t, ingester.ProcessBlockData(context.Background(), 10, osmoingesttypes.TakerFeeMap{}, changedPools))
		require.NoError(t, ingester.ProcessBlockData(context.Background(), 11, osmoingesttypes.TakerFeeMap{}, allPools))
		require.NoError(t, ingester.ProcessBlockData(context.Background(), 12, osmoingesttypes.TakerFeeMap{}, changedPools))
		require.Equal(t, 1, syncRuns)
	})

	t.Run("small chain starts after one refusal", func(t *testing.T) {
		syncRuns := 0
		ingester := newIngester(&syncRuns)

		require.Error(t, ingester.ProcessBlockData(context.Background(), 10, osmoingesttypes.TakerFeeMap{}, changedPools))
		require.NoError(t, ingester.ProcessBlockData(context.Background(), 11, osmoingesttypes.TakerFeeMap{}, changedPools))
		require.NoError(t, ingester.ProcessBlockData(context.Background(), 12, osmoingesttypes.TakerFeeMap{}, changedPools))
	})
}
