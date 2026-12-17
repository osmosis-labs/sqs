package types

import (
	"fmt"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/osmosis-labs/osmosis/osmomath"
	api "github.com/osmosis-labs/sqs/pkg/api/v1beta1/pools"

	ingesttypes "github.com/osmosis-labs/osmosis/v33/ingest/types"
	"github.com/osmosis-labs/osmosis/v33/ingest/types/passthroughdomain"
	poolmanagertypes "github.com/osmosis-labs/osmosis/v33/x/poolmanager/types"

	"cosmossdk.io/math"
)

type (
	TakerFeeMap              = ingesttypes.TakerFeeMap
	TickModel                = ingesttypes.TickModel
	SQSPool                  = ingesttypes.SQSPool
	DenomPair                = ingesttypes.DenomPair
	LiquidityDepthsWithRange = ingesttypes.LiquidityDepthsWithRange
)

var DefaultTakerFee = ingesttypes.DefaultTakerFee

type PoolI interface {
	ingesttypes.PoolI

	// GetAPRData gets the APR data for the pool
	GetAPRData() passthroughdomain.PoolAPRDataStatusWrap

	// SetAPRData sets the APR data for the pool
	SetAPRData(aprData passthroughdomain.PoolAPRDataStatusWrap)

	// GetFeesData gets the fees data for the pool
	GetFeesData() passthroughdomain.PoolFeesDataStatusWrap

	// SetFeesData sets the fees data for the pool
	SetFeesData(feesData passthroughdomain.PoolFeesDataStatusWrap)

	// GetLiquidityCap returns the pool liquidity capitalization
	GetLiquidityCap() osmomath.Int

	// SetLiquidityCap sets the liquidity capitalization to the given
	// value.
	SetLiquidityCap(liquidityCap osmomath.Int)

	// GetLiquidityCapError returns the pool liquidity capitalization error.
	GetLiquidityCapError() string

	// SetLiquidityCapError sets the liquidity capitalization error
	SetLiquidityCapError(liquidityCapError string)

	// SetTickModel sets the tick model for the pool
	// If this is not a concentrated pool, errors
	SetTickModel(*TickModel) error

	// Incentive returns the incentive type for the pool
	Incentive() api.IncentiveType

	// Validate validates the pool
	// Returns nil if the pool is valid
	// Returns error if the pool is invalid
	Validate(minUOSMOTVL osmomath.Int) error
}

// CoreJSONProvider is implemented by pools that can cache and serve their pre-serialized
// core response JSON prefix (all PoolResponse fields except apr_data and fees_data).
type CoreJSONProvider interface {
	GetOrBuildCoreJSON(build func(chainModel poolmanagertypes.PoolI, sqsModel SQSPool) ([]byte, error)) ([]byte, error)
}

// IncentiveFromAPR derives the pool's incentive type from its APR data.
func IncentiveFromAPR(apr passthroughdomain.PoolAPRDataStatusWrap) api.IncentiveType {
	if apr.SuperfluidAPR.Lower != 0 && apr.SuperfluidAPR.Upper != 0 {
		return api.IncentiveType_SUPERFLUID
	}
	if apr.OsmosisAPR.Lower != 0 && apr.OsmosisAPR.Upper != 0 {
		return api.IncentiveType_OSMOSIS
	}
	if apr.BoostAPR.Lower != 0 && apr.BoostAPR.Upper != 0 {
		return api.IncentiveType_BOOST
	}
	return api.IncentiveType_NONE
}

var _ PoolI = &PoolWrapper{}
var _ CoreJSONProvider = &PoolWrapper{}

// cachedPoolCoreJSON holds a pre-serialized JSON prefix of a pool's immutable-until-updated
// response fields (chain_model, balances, type, spread_factor, liquidity_cap, liquidity_cap_error),
// tagged with the coreVersion at which those fields were snapshotted.
type cachedPoolCoreJSON struct {
	version uint64
	data    []byte
}

type PoolWrapper struct {
	chainModel atomic.Pointer[poolmanagertypes.PoolI]
	sqsModel   atomic.Pointer[SQSPool]
	// sqsModelMu serialises writers of chainModel, sqsModel, and coreVersion so concurrent
	// updates neither overwrite each other nor leave stale cached JSON bytes behind.
	// Readers do not take it.
	sqsModelMu  sync.Mutex
	coreVersion atomic.Uint64
	coreJSON    atomic.Pointer[cachedPoolCoreJSON]
	aprData     atomic.Pointer[passthroughdomain.PoolAPRDataStatusWrap]
	feesData    atomic.Pointer[passthroughdomain.PoolFeesDataStatusWrap]
	tickModel   atomic.Pointer[TickModel]
	swapCache   atomic.Pointer[poolSwapCache]
}

func NewPool(chainModel poolmanagertypes.PoolI, sqsModel SQSPool) *PoolWrapper {
	pool := &PoolWrapper{}

	pool.SetUnderlyingPool(chainModel)
	pool.SetSQSPoolModel(sqsModel)

	return pool
}

// GetId implements PoolI.
func (p *PoolWrapper) GetId() uint64 {
	return p.GetUnderlyingPool().GetId()
}

// GetType implements PoolI.
func (p *PoolWrapper) GetType() poolmanagertypes.PoolType {
	return p.GetUnderlyingPool().GetType()
}

// GetPoolLiquidityCap implements PoolI.
func (p *PoolWrapper) GetPoolLiquidityCap() osmomath.Int {
	if model := p.sqsModel.Load(); model != nil {
		return model.PoolLiquidityCap
	}
	return osmomath.Int{}
}

// GetPoolDenoms implements PoolI.
func (p *PoolWrapper) GetPoolDenoms() []string {
	model := p.sqsModel.Load()
	if model == nil || len(model.PoolDenoms) == 0 {
		return []string{}
	}
	denoms := make([]string, len(model.PoolDenoms))
	copy(denoms, model.PoolDenoms)

	sort.Strings(denoms)
	return denoms
}

// SetUnderlyingPool implements PoolI.
func (p *PoolWrapper) SetUnderlyingPool(model poolmanagertypes.PoolI) {
	p.sqsModelMu.Lock()
	p.coreVersion.Add(1)
	p.chainModel.Store(&model)
	p.swapCache.Store(nil)
	p.coreJSON.Store(nil)
	p.coreVersion.Add(1)
	p.sqsModelMu.Unlock()
}

// GetUnderlyingPool implements PoolI.
func (p *PoolWrapper) GetUnderlyingPool() poolmanagertypes.PoolI {
	if model := p.chainModel.Load(); model != nil {
		return *model
	}
	return nil
}

// SetSQSPoolModel implements PoolI.
func (p *PoolWrapper) SetSQSPoolModel(model SQSPool) {
	p.sqsModelMu.Lock()
	p.coreVersion.Add(1)
	p.sqsModel.Store(&model)
	p.coreJSON.Store(nil)
	p.coreVersion.Add(1)
	p.sqsModelMu.Unlock()
}

// GetSQSPoolModel implements PoolI.
func (p *PoolWrapper) GetSQSPoolModel() SQSPool {
	if model := p.sqsModel.Load(); model != nil {
		return *model
	}
	return SQSPool{}
}

// GetOrBuildCoreJSON returns cached pre-serialized core JSON bytes for this pool, building and
// caching them via build if absent or invalidated by a subsequent mutation.
//
// The seqlock-style even/odd coreVersion ensures cached bytes are always built from a consistent
// (chainModel, sqsModel) snapshot and never served stale after any setter completes. Under extreme
// write contention (more than maxSnapshotAttempts concurrent updates), it falls back to building
// without caching.
func (p *PoolWrapper) GetOrBuildCoreJSON(build func(chainModel poolmanagertypes.PoolI, sqsModel SQSPool) ([]byte, error)) ([]byte, error) {
	if v := p.coreVersion.Load(); v&1 == 0 {
		if cached := p.coreJSON.Load(); cached != nil && cached.version == v {
			return cached.data, nil
		}
	}

	const maxSnapshotAttempts = 4
	for range maxSnapshotAttempts {
		v1 := p.coreVersion.Load()
		if v1&1 != 0 {
			runtime.Gosched()
			continue
		}
		chainModel := p.GetUnderlyingPool()
		sqsModel := p.GetSQSPoolModel()
		if p.coreVersion.Load() != v1 {
			continue
		}

		bz, err := build(chainModel, sqsModel)
		if err != nil {
			return nil, err
		}
		if p.coreVersion.Load() == v1 {
			p.coreJSON.Store(&cachedPoolCoreJSON{version: v1, data: bz})
		}
		return bz, nil
	}

	return build(p.GetUnderlyingPool(), p.GetSQSPoolModel())
}

// The router owns the cache contents. Key them by both immutable inputs so
// an in-flight quote cannot reuse a cache belonging to a newer block.
type poolSwapCache struct {
	chain poolmanagertypes.PoolI
	ticks *TickModel
	value any
}

// GetOrBuildSwapCache shares the router's concentrated swap data across
// routable pools. A stale reader can build locally but cannot replace a newer cache.
func (p *PoolWrapper) GetOrBuildSwapCache(chain poolmanagertypes.PoolI, ticks *TickModel, build func() any) any {
	cached := p.swapCache.Load()
	if cached != nil && cached.chain == chain && cached.ticks == ticks {
		return cached.value
	}
	value := build()
	if p.GetUnderlyingPool() == chain && p.tickModel.Load() == ticks {
		entry := &poolSwapCache{chain: chain, ticks: ticks, value: value}
		if !p.swapCache.CompareAndSwap(cached, entry) {
			if other := p.swapCache.Load(); other != nil && other.chain == chain && other.ticks == ticks {
				return other.value
			}
		}
	}
	return value
}

// GetTickModel implements PoolI.
func (p *PoolWrapper) GetTickModel() (*TickModel, error) {
	if p.GetType() != poolmanagertypes.Concentrated {
		return nil, fmt.Errorf("pool (%d) is not a concentrated pool, type (%d)", p.GetId(), p.GetType())
	}

	tickModel := p.tickModel.Load()
	if tickModel == nil {
		return nil, ingesttypes.ConcentratedPoolNoTickModelError{PoolId: p.GetId()}
	}

	return tickModel, nil
}

// Incentive implements PoolI.
func (p *PoolWrapper) Incentive() api.IncentiveType {
	return IncentiveFromAPR(p.GetAPRData())
}

// SetTickModel implements PoolI.
func (p *PoolWrapper) SetTickModel(tickModel *TickModel) error {
	p.tickModel.Store(tickModel)
	p.swapCache.Store(nil)

	return nil
}

func (p *PoolWrapper) Validate(minPoolLiquidityCapitalization osmomath.Int) error {
	sqsModel := p.GetSQSPoolModel()
	poolDenoms := p.GetPoolDenoms()

	if len(poolDenoms) < 2 {
		return fmt.Errorf("pool (%d) has fewer than 2 denoms (%d)", p.GetId(), len(poolDenoms))
	}

	// Note that balances are allowed to be zero because zero coins are filtered out.

	// Validate pool liquidity capitalization.
	// If there is no pool liquidity capitalization error set and the pool liquidity capitalization is nil or zero, return an error. This implies
	// That pool has no liquidity.
	poolLiquidityCapError := strings.TrimSpace(p.GetSQSPoolModel().PoolLiquidityCapError)
	if poolLiquidityCapError == "" && (sqsModel.PoolLiquidityCap.IsNil() || sqsModel.PoolLiquidityCap.IsZero()) {
		return fmt.Errorf("pool (%d) has no liquidity, minimum pool liquidity capitalization (%s)", p.GetId(), minPoolLiquidityCapitalization)
	}

	return nil
}

// GetLiquidityCap implements PoolI.
func (p *PoolWrapper) GetLiquidityCap() osmomath.Int {
	if model := p.sqsModel.Load(); model != nil {
		return model.PoolLiquidityCap
	}
	return osmomath.Int{}
}

// SetLiquidityCap implements PoolI.
func (p *PoolWrapper) SetLiquidityCap(liquidityCap math.Int) {
	p.sqsModelMu.Lock()
	p.coreVersion.Add(1)
	sqsModel := p.GetSQSPoolModel()
	sqsModel.PoolLiquidityCap = liquidityCap
	p.sqsModel.Store(&sqsModel)
	p.coreJSON.Store(nil)
	p.coreVersion.Add(1)
	p.sqsModelMu.Unlock()
}

// GetLiquidityCapError implements PoolI.
func (p *PoolWrapper) GetLiquidityCapError() string {
	if model := p.sqsModel.Load(); model != nil {
		return model.PoolLiquidityCapError
	}
	return ""
}

// SetLiquidityCapError implements PoolI.
func (p *PoolWrapper) SetLiquidityCapError(liquidityCapError string) {
	p.sqsModelMu.Lock()
	p.coreVersion.Add(1)
	sqsModel := p.GetSQSPoolModel()
	sqsModel.PoolLiquidityCapError = liquidityCapError
	p.sqsModel.Store(&sqsModel)
	p.coreJSON.Store(nil)
	p.coreVersion.Add(1)
	p.sqsModelMu.Unlock()
}

// SetAPRData implements PoolI.
func (p *PoolWrapper) SetAPRData(aprData passthroughdomain.PoolAPRDataStatusWrap) {
	p.aprData.Store(&aprData)
}

// GetAPRData implements PoolI.
func (p *PoolWrapper) GetAPRData() passthroughdomain.PoolAPRDataStatusWrap {
	if aprData := p.aprData.Load(); aprData != nil {
		return *aprData
	}
	return passthroughdomain.PoolAPRDataStatusWrap{}
}

// SetFeesData implements PoolI.
func (p *PoolWrapper) SetFeesData(feesData passthroughdomain.PoolFeesDataStatusWrap) {
	p.feesData.Store(&feesData)
}

// GetFeesData implements PoolI.
func (p *PoolWrapper) GetFeesData() passthroughdomain.PoolFeesDataStatusWrap {
	if feesData := p.feesData.Load(); feesData != nil {
		return *feesData
	}
	return passthroughdomain.PoolFeesDataStatusWrap{}
}
