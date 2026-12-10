package usecase

import (
	"github.com/osmosis-labs/osmosis/osmomath"
	sqspassthroughdomain "github.com/osmosis-labs/osmosis/v32/ingest/types/passthroughdomain"
	ingesttypes "github.com/osmosis-labs/sqs/ingest/types"

	"github.com/osmosis-labs/osmosis/v32/x/gamm/types"

	sdk "github.com/cosmos/cosmos-sdk/types"
)

type PoolsUsecase = poolsUseCase

type IncentivesSnapshot = incentivesSnapshot

const (
	OriginalOrderbookAddress = "original-address"
)

func BuildPoolSortComparator(field string, desc bool) (func(a, b ingesttypes.PoolI) int, bool) {
	return buildPoolSortComparator(field, desc, &incentivesSnapshot{})
}

func (p *poolsUseCase) NewIncentivesSnapshot(needAPR, needFees bool) *IncentivesSnapshot {
	snap := p.newIncentivesSnapshot(needAPR, needFees)
	return &snap
}

func (s *IncentivesSnapshot) GetAPR(pool ingesttypes.PoolI) sqspassthroughdomain.PoolAPRDataStatusWrap {
	return s.getAPR(pool)
}

func (s *IncentivesSnapshot) GetFees(pool ingesttypes.PoolI) sqspassthroughdomain.PoolFeesDataStatusWrap {
	return s.getFees(pool)
}

func (p *poolsUseCase) ProcessOrderbookPoolIDForBaseQuote(baseDenom, quoteDenom string, poolID uint64, poolLiquidityCapitalization osmomath.Int, contractAddress string) (updatedBool bool, err error) {
	return p.processOrderbookPoolIDForBaseQuote(baseDenom, quoteDenom, poolID, poolLiquidityCapitalization, contractAddress)
}

// WARNING: this method is only meant for setting up tests. Do not move out of export_test.go
func (p *poolsUseCase) StoreValidOrdeBookEntry(baseDenom, quoteDenom string, poolID uint64, poolLiquidityCapitalization osmomath.Int) {
	p.canonicalOrderBookForBaseQuoteDenom.Store(formatBaseQuoteDenom(baseDenom, quoteDenom), orderBookEntry{
		PoolID:          poolID,
		LiquidityCap:    poolLiquidityCapitalization,
		ContractAddress: OriginalOrderbookAddress,
	})
	p.canonicalOrderbookPoolIDs.Store(poolID, struct{}{})
}

// WARNING: this method is only meant for setting up tests. Do not move out of export_test.go
func (p *poolsUseCase) StoreInvalidOrderBookEntry(baseDenom, quoteDenom string) {
	const invalidEntryType = 1
	p.canonicalOrderBookForBaseQuoteDenom.Store(formatBaseQuoteDenom(baseDenom, quoteDenom), invalidEntryType)
}

func (p *poolsUseCase) CalcExitPool(ctx sdk.Context, pool types.CFMMPoolI, exitingSharesIn osmomath.Int, exitFee osmomath.Dec) (sdk.Coins, error) {
	return calcExitPool(ctx, pool, exitingSharesIn, exitFee)
}
