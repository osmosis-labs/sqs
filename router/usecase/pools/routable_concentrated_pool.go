package pools

import (
	"context"
	"fmt"

	"cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"
	ingesttypes "github.com/osmosis-labs/sqs/ingest/types"

	"github.com/osmosis-labs/sqs/domain"

	"github.com/osmosis-labs/osmosis/osmomath"
	concentratedmodel "github.com/osmosis-labs/osmosis/v33/x/concentrated-liquidity/model"
	"github.com/osmosis-labs/osmosis/v33/x/poolmanager"
	poolmanagertypes "github.com/osmosis-labs/osmosis/v33/x/poolmanager/types"
)

var _ domain.RoutablePool = &routableConcentratedPoolImpl{}

type routableConcentratedPoolImpl struct {
	wrapper       *ingesttypes.PoolWrapper
	ChainPool     *concentratedmodel.Pool `json:"cl_pool"`
	TickModel     *ingesttypes.TickModel  `json:"tick_model"`
	TokenInDenom  string                  `json:"token_in_denom,omitempty"`
	TokenOutDenom string                  `json:"token_out_denom,omitempty"`
	TakerFee      osmomath.Dec            `json:"taker_fee"`
	LiquidityCap  osmomath.Int            `json:"liquidity_cap"`
}

// GetPoolDenoms implements domain.RoutablePool.
func (r *routableConcentratedPoolImpl) GetPoolDenoms() []string {
	return r.ChainPool.GetPoolDenoms(sdk.Context{})
}

// GetType implements domain.RoutablePool.
func (r *routableConcentratedPoolImpl) GetType() poolmanagertypes.PoolType {
	return poolmanagertypes.Concentrated
}

// GetId implements domain.RoutablePool.
func (r *routableConcentratedPoolImpl) GetId() uint64 {
	return r.ChainPool.Id
}

// GetSpreadFactor implements domain.RoutablePool.
func (r *routableConcentratedPoolImpl) GetSpreadFactor() math.LegacyDec {
	return r.ChainPool.SpreadFactor
}

// GetTakerFee implements domain.RoutablePool.
func (r *routableConcentratedPoolImpl) GetTakerFee() math.LegacyDec {
	return r.TakerFee
}

// GetLiquidityCap implements domain.RoutablePool.
func (r *routableConcentratedPoolImpl) GetLiquidityCap() osmomath.Int {
	return r.LiquidityCap
}

func (r *routableConcentratedPoolImpl) CalculateTokenOutByTokenIn(_ context.Context, tokenIn sdk.Coin) (sdk.Coin, error) {
	return r.swap(tokenIn, false)
}

func (r *routableConcentratedPoolImpl) CalculateTokenInByTokenOut(_ context.Context, tokenOut sdk.Coin) (sdk.Coin, error) {
	return r.swap(tokenOut, true)
}

func (r *routableConcentratedPoolImpl) swap(token sdk.Coin, exactOut bool) (sdk.Coin, error) {
	concentratedPool := r.ChainPool
	tickModel := r.TickModel

	if tickModel == nil {
		return sdk.Coin{}, domain.ConcentratedPoolNoTickModelError{
			PoolId: r.ChainPool.Id,
		}
	}

	// Ensure pool has liquidity.
	if tickModel.HasNoLiquidity {
		return sdk.Coin{}, domain.ConcentratedNoLiquidityError{
			PoolId: concentratedPool.Id,
		}
	}

	// Ensure that the current bucket is within the available bucket range.
	currentBucketIndex := tickModel.CurrentTickIndex

	if currentBucketIndex < 0 || currentBucketIndex >= int64(len(tickModel.Ticks)) {
		return sdk.Coin{}, domain.ConcentratedCurrentTickNotWithinBucketError{
			PoolId:             concentratedPool.Id,
			CurrentBucketIndex: currentBucketIndex,
			TotalBuckets:       int64(len(tickModel.Ticks)),
		}
	}

	currentBucket := tickModel.Ticks[currentBucketIndex]

	isCurrentTickWithinBucket := concentratedPool.IsCurrentTickInRange(currentBucket.LowerTick, currentBucket.UpperTick)
	if !isCurrentTickWithinBucket {
		return sdk.Coin{}, domain.ConcentratedCurrentTickAndBucketMismatchError{
			PoolID:      concentratedPool.Id,
			CurrentTick: concentratedPool.CurrentTick,
			LowerTick:   currentBucket.LowerTick,
			UpperTick:   currentBucket.UpperTick,
		}
	}

	if concentratedPool.CurrentSqrtPrice.IsZero() {
		return sdk.Coin{}, domain.ConcentratedZeroCurrentSqrtPriceError{PoolId: concentratedPool.Id}
	}

	zeroForOne := token.Denom == concentratedPool.Token0
	if exactOut {
		zeroForOne = token.Denom == concentratedPool.Token1
	}
	denom := concentratedPool.Token0
	if zeroForOne != exactOut {
		denom = concentratedPool.Token1
	}
	if !token.Amount.IsPositive() {
		return sdk.Coin{Denom: denom, Amount: osmomath.ZeroInt()}, nil
	}

	amount, err := r.swapCache().quote(token, zeroForOne, exactOut)
	if err != nil {
		return sdk.Coin{}, err
	}
	if exactOut {
		amount = amount.Ceil()
	}
	return sdk.Coin{Denom: denom, Amount: amount.TruncateInt()}, nil
}

// GetTokenOutDenom implements RoutablePool.
func (r *routableConcentratedPoolImpl) GetTokenOutDenom() string {
	return r.TokenOutDenom
}

// GetTokenInDenom implements RoutablePool.
func (r *routableConcentratedPoolImpl) GetTokenInDenom() string {
	return r.TokenInDenom
}

// String implements domain.RoutablePool.
func (r *routableConcentratedPoolImpl) String() string {
	concentratedPool := r.ChainPool
	return fmt.Sprintf("pool (%d), pool type (%d), pool denoms (%v), token out (%s)", concentratedPool.Id, poolmanagertypes.Concentrated, concentratedPool.GetPoolDenoms(sdk.Context{}), r.TokenOutDenom)
}

// ChargeTakerFeeExactIn implements domain.RoutablePool.
// Charges the taker fee for the given token in and returns the token in after the fee has been charged.
func (r *routableConcentratedPoolImpl) ChargeTakerFeeExactIn(tokenIn sdk.Coin) (tokenInAfterFee sdk.Coin) {
	tokenInAfterTakerFee, _ := poolmanager.CalcTakerFeeExactIn(tokenIn, r.GetTakerFee())
	return tokenInAfterTakerFee
}

// ChargeTakerFeeExactOut implements domain.RoutablePool.
// Charges the taker fee for the given token out and returns the token out after the fee has been charged.
func (r *routableConcentratedPoolImpl) ChargeTakerFeeExactOut(tokenIn sdk.Coin) (tokenOutAfterFee sdk.Coin) {
	tokenInAfterTakerFee, _ := poolmanager.CalcTakerFeeExactOut(tokenIn, r.GetTakerFee())
	return tokenInAfterTakerFee
}

// SetTokenInDenom implements domain.RoutablePool.
func (r *routableConcentratedPoolImpl) SetTokenInDenom(tokenInDenom string) {
	r.TokenInDenom = tokenInDenom
}

// SetTokenOutDenom implements domain.RoutablePool.
func (r *routableConcentratedPoolImpl) SetTokenOutDenom(tokenOutDenom string) {
	r.TokenOutDenom = tokenOutDenom
}

// CalcSpotPrice implements domain.RoutablePool.
func (r *routableConcentratedPoolImpl) CalcSpotPrice(ctx context.Context, baseDenom string, quoteDenom string) (osmomath.BigDec, error) {
	spotPrice, err := r.ChainPool.SpotPrice(sdk.Context{}.WithContext(ctx), quoteDenom, baseDenom)
	if err != nil {
		return osmomath.BigDec{}, err
	}
	return spotPrice, nil
}

// GetSQSType implements domain.RoutablePool.
func (*routableConcentratedPoolImpl) GetSQSType() domain.SQSPoolType {
	return domain.Concentrated
}

// GetCodeID implements domain.RoutablePool.
func (r *routableConcentratedPoolImpl) GetCodeID() uint64 {
	return notCosmWasmPoolCodeID
}
