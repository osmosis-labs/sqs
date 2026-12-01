package types_test

import (
	"fmt"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/osmosis-labs/osmosis/osmomath"
	poolmanagertypes "github.com/osmosis-labs/osmosis/v31/x/poolmanager/types"

	"github.com/osmosis-labs/sqs/domain/mocks"
	"github.com/osmosis-labs/sqs/ingest/types"
)

// Validates that concurrent updates of the liquidity cap and of its error are both kept.
// Each setter reads the model, changes one field and stores it back, so without
// serialisation one update overwrites the other's field with the value it read earlier.
func TestPoolWrapper_ConcurrentLiquidityCapUpdates(t *testing.T) {
	const iterations = 2000

	for i := range iterations {
		pool := types.NewPool(&mocks.ChainPoolMock{ID: 1}, types.SQSPool{})

		var wg sync.WaitGroup
		wg.Go(func() { pool.SetLiquidityCap(osmomath.NewInt(int64(i + 1))) })
		wg.Go(func() { pool.SetLiquidityCapError("error") })
		wg.Wait()

		require.Equal(t, osmomath.NewInt(int64(i+1)).String(), pool.GetLiquidityCap().String())
		require.Equal(t, "error", pool.GetLiquidityCapError())
	}
}

// Validates that GetOrBuildCoreJSON never races with concurrent setters and never serves stale
// cached bytes after writers complete.
func TestPoolWrapper_CoreJSONCacheInvalidationAndRace(t *testing.T) {
	pool := types.NewPool(&mocks.ChainPoolMock{ID: 1}, types.SQSPool{
		PoolLiquidityCap: osmomath.NewInt(1),
	})

	build := func(chainModel poolmanagertypes.PoolI, sqsModel types.SQSPool) ([]byte, error) {
		return []byte(fmt.Sprintf(`{"id":%d,"cap":"%s","err":%q}`, chainModel.GetId(), sqsModel.PoolLiquidityCap.String(), sqsModel.PoolLiquidityCapError)), nil
	}

	const iterations = 500
	var wg sync.WaitGroup
	// Concurrent readers continuously calling GetOrBuildCoreJSON.
	for range 4 {
		wg.Go(func() {
			for range iterations {
				bz, err := pool.GetOrBuildCoreJSON(build)
				require.NoError(t, err)
				require.NotEmpty(t, bz)
			}
		})
	}
	// Concurrent writers mutating liquidity cap and error.
	wg.Go(func() {
		for i := 1; i <= iterations; i++ {
			pool.SetLiquidityCap(osmomath.NewInt(int64(i)))
			if i%2 == 0 {
				pool.SetLiquidityCapError(fmt.Sprintf("err-%d", i))
			} else {
				pool.SetLiquidityCapError("")
			}
		}
	})
	wg.Wait()

	// After all writers finish, the next read must reflect the final state and never a stale cache entry.
	got, err := pool.GetOrBuildCoreJSON(build)
	require.NoError(t, err)
	require.Equal(t, fmt.Sprintf(`{"id":1,"cap":"%d","err":"err-%d"}`, iterations, iterations), string(got))

	// A subsequent read with the same state hits the cache without calling build again.
	called := false
	cached, err := pool.GetOrBuildCoreJSON(func(poolmanagertypes.PoolI, types.SQSPool) ([]byte, error) {
		called = true
		return nil, nil
	})
	require.NoError(t, err)
	require.False(t, called)
	require.Equal(t, got, cached)
}
