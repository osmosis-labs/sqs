package mocks

import (
	"cosmossdk.io/math"
	"github.com/cosmos/cosmos-sdk/types"
	"github.com/osmosis-labs/sqs/domain"
	"github.com/osmosis-labs/sqs/domain/mvc"
	ingesttypes "github.com/osmosis-labs/sqs/ingest/types"
)

type PoolHandlerMock struct {
	Pools []ingesttypes.PoolI
	// CanonicalOrderbookUpdates records, per UpdateCanonicalOrderbooks call, the pools that were
	// elected, which are the given pools that are still the stored object for their ID.
	CanonicalOrderbookUpdates [][]ingesttypes.PoolI
	ForceGetPoolsError        error
	ForceStorePoolsError      error
}

var _ mvc.PoolHandler = &PoolHandlerMock{}

// GetPools implements mvc.PoolHandler.
func (p *PoolHandlerMock) GetPools(opts ...domain.PoolsOption) ([]ingesttypes.PoolI, uint64, error) {
	if p.ForceGetPoolsError != nil {
		return nil, 0, p.ForceGetPoolsError
	}

	var options domain.PoolsOptions
	for _, opt := range opts {
		opt(&options)
	}

	result := make([]ingesttypes.PoolI, 0)

	// As in the pools use case: an empty, non-nil pool ID filter selects no pool,
	// and a nil one is no filter.
	if f := options.Filter; f != nil && f.PoolId != nil && len(f.PoolId) == 0 {
		return result, 0, nil
	}

	if f := options.Filter; f != nil && len(f.PoolId) > 0 {
		for _, id := range f.PoolId {
			for _, pool := range p.Pools {
				if pool.GetId() == id {
					result = append(result, pool)
				}
			}
		}
	} else {
		for _, pool := range p.Pools {
			if f := options.Filter; f != nil {
				if pool.GetLiquidityCap().Uint64() > f.MinLiquidityCap {
					result = append(result, pool)
				}
			}
		}
	}

	return result, uint64(len(result)), nil
}

// UpdateCanonicalOrderbooks implements mvc.PoolHandler. It never writes Pools.
func (p *PoolHandlerMock) UpdateCanonicalOrderbooks(pools []ingesttypes.PoolI) {
	current := make([]ingesttypes.PoolI, 0, len(pools))
	for _, pool := range pools {
		for _, stored := range p.Pools {
			if stored.GetId() == pool.GetId() && stored == pool {
				current = append(current, pool)
				break
			}
		}
	}
	p.CanonicalOrderbookUpdates = append(p.CanonicalOrderbookUpdates, current)
}

// StorePools implements mvc.PoolHandler.
func (p *PoolHandlerMock) StorePools(pools []ingesttypes.PoolI) error {
	if p.ForceStorePoolsError != nil {
		return p.ForceStorePoolsError
	}

	for _, updatedPool := range pools {
		// By default, if the updated pool did not exist already in the mock
		// we append it.
		shouldAppend := true

		for i, existingPool := range p.Pools {
			// If pool already existed, update it.
			if existingPool.GetId() == updatedPool.GetId() {
				p.Pools[i] = updatedPool

				shouldAppend = false

				break
			}
		}

		if shouldAppend {
			p.Pools = append(p.Pools, updatedPool)
		}
	}
	return nil
}

// CalcExitCFMMPool implements mvc.PoolHandler.
func (p *PoolHandlerMock) CalcExitCFMMPool(poolID uint64, exitingShares math.Int) (types.Coins, error) {
	panic("unimplemented")
}
