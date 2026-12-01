package http

import (
	"bytes"
	"fmt"
	"io"
	"math"
	"net/http"
	"strconv"
	"sync"

	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/labstack/echo/v4"

	deliveryhttp "github.com/osmosis-labs/sqs/delivery/http"
	"github.com/osmosis-labs/sqs/domain"
	"github.com/osmosis-labs/sqs/domain/mvc"
	ingesttypes "github.com/osmosis-labs/sqs/ingest/types"
	v1beta1 "github.com/osmosis-labs/sqs/pkg/api/v1beta1"
	api "github.com/osmosis-labs/sqs/pkg/api/v1beta1/pools"

	"github.com/osmosis-labs/osmosis/osmomath"
	sqspassthroughdomain "github.com/osmosis-labs/osmosis/v31/ingest/types/passthroughdomain"
	poolmanagertypes "github.com/osmosis-labs/osmosis/v31/x/poolmanager/types"
)

// ResponseError represent the response error struct
type ResponseError struct {
	Message string `json:"message"`
}

// PoolsHandler  represent the httphandler for pools
type PoolsHandler struct {
	PUsecase mvc.PoolsUsecase
}

// PoolsResponse is a structure for serializing pool result returned to clients.
type PoolResponse struct {
	ChainModel poolmanagertypes.PoolI    `json:"chain_model"`
	Balances   sdk.Coins                 `json:"balances"`
	Type       poolmanagertypes.PoolType `json:"type"`
	// In some cases, spread factor might be duplicated in the chain model.
	// However, we duplicate it here for client convinience to be able to always
	// rely on it being present.
	SpreadFactor      osmomath.Dec `json:"spread_factor"`
	LiquidityCap      osmomath.Int `json:"liquidity_cap"`
	LiquidityCapError string       `json:"liquidity_cap_error"`

	APRData  sqspassthroughdomain.PoolAPRDataStatusWrap  `json:"apr_data"`
	FeesData sqspassthroughdomain.PoolFeesDataStatusWrap `json:"fees_data"`
}

// GetPoolsResponse is a structure for serializing pools result returned to clients.
type GetPoolsResponse struct {
	Data []PoolResponse              `json:"data"`
	Meta *v1beta1.PaginationResponse `json:"meta"`
}

const resourcePrefix = "/pools"

func formatPoolsResource(resource string) string {
	return resourcePrefix + resource
}

// NewPoolsHandler will initialize the pools/ resources endpoint
func NewPoolsHandler(e *echo.Echo, us mvc.PoolsUsecase) {
	handler := &PoolsHandler{
		PUsecase: us,
	}

	e.GET(formatPoolsResource("/ticks/:id"), handler.GetConcentratedPoolTicks)
	e.GET(formatPoolsResource("/canonical-orderbook"), handler.GetCanonicalOrderbook)
	e.GET(formatPoolsResource("/canonical-orderbooks"), handler.GetCanonicalOrderbooks)
	e.GET(formatPoolsResource(""), handler.GetPools)
}

// @Summary Get pool(s) information
// @Description Returns a list of pools if the IDs parameter is not given. Otherwise,
// @Description it batch fetches specific pools by the given pool IDs parameter.
// @ID get-pools
// @Produce  json
// @Param  IDs  query  string  false  "Comma-separated list of pool IDs to fetch, e.g., '1,2,3'"
// @Param  min_liquidity_cap  query  int  false  "Minimum pool liquidity cap"
// @Param  with_market_incentives  query  bool  false  "Include market incentives data in the pool response"
// @Success 200  {array}  ingesttypes.PoolI  "List of pool(s) details"
// @Router /pools [get]
func (a *PoolsHandler) GetPools(c echo.Context) error {
	var req api.GetPoolsRequest
	if err := deliveryhttp.ParseRequest(c, &req); err != nil {
		return c.JSON(http.StatusBadRequest, domain.ResponseError{Message: err.Error()})
	}

	filters := []domain.PoolsOption{
		domain.WithFilter(req.Filter),
		domain.WithPagination(req.Pagination),
		domain.WithSort(req.Sort),
	}

	pools, total, err := a.PUsecase.GetPools(
		filters...,
	)
	if err != nil {
		return c.JSON(domain.GetStatusCode(err), ResponseError{Message: err.Error()})
	}

	// Indented debug responses go through Echo's standard serializer.
	if shouldPrettyPrint(c) {
		resultPools := convertPoolsToResponse(c, &req, pools, total)
		return c.JSON(http.StatusOK, resultPools)
	}

	// Pre-resolve cached core JSON prefixes and validate incentive floats before committing
	// HTTP headers so any encoding error leaves the response uncommitted for Echo's error handler.
	corePrefixesPtr := getCorePrefixSlice(len(pools))
	defer putCorePrefixSlice(corePrefixesPtr)
	corePrefixes := *corePrefixesPtr
	for i, pool := range pools {
		if provider, ok := pool.(ingesttypes.CoreJSONProvider); ok {
			prefix, err := provider.GetOrBuildCoreJSON(buildPoolCoreJSONPrefix)
			if err != nil {
				return err
			}
			corePrefixes[i] = prefix
		} else {
			prefix, err := buildPoolCoreJSONPrefixWithType(pool.GetUnderlyingPool(), pool.GetSQSPoolModel(), pool.GetType())
			if err != nil {
				return err
			}
			corePrefixes[i] = prefix
		}
		if err := validateIncentivesFinite(pool.GetAPRData(), pool.GetFeesData()); err != nil {
			return err
		}
	}

	isLegacy := req.IsLegacy(c)
	var meta *v1beta1.PaginationResponse
	if !isLegacy {
		meta = v1beta1.NewPaginationResponse(req.Pagination, total)
	}

	compress := len(pools) >= minPoolsForGzip
	return deliveryhttp.StreamJSON(c, http.StatusOK, compress, func(w io.Writer) error {
		if isLegacy {
			if _, err := w.Write(openBracketByte); err != nil {
				return err
			}
		} else {
			if _, err := w.Write(dataEnvelopeOpen); err != nil {
				return err
			}
		}

		for i, pool := range pools {
			if i > 0 {
				if _, err := w.Write(commaByte); err != nil {
					return err
				}
			}

			if _, err := w.Write(corePrefixes[i]); err != nil {
				return err
			}
			aprData := pool.GetAPRData()
			feesData := pool.GetFeesData()
			if aprData == zeroAPRData && feesData == zeroFeesData {
				if _, err := w.Write(emptyIncentivesJSONSuffix); err != nil {
					return err
				}
			} else {
				if _, err := w.Write(aprFieldPrefix); err != nil {
					return err
				}
				if err := deliveryhttp.MarshalResponseWrite(w, aprData); err != nil {
					return err
				}
				if _, err := w.Write(feesFieldPrefix); err != nil {
					return err
				}
				if err := deliveryhttp.MarshalResponseWrite(w, feesData); err != nil {
					return err
				}
				if _, err := w.Write(closeBraceByte); err != nil {
					return err
				}
			}
		}

		if isLegacy {
			_, err := w.Write(arrayCloseNewline)
			return err
		}

		if _, err := w.Write(metaFieldPrefix); err != nil {
			return err
		}
		if err := deliveryhttp.MarshalResponseWrite(w, meta); err != nil {
			return err
		}
		_, err := w.Write(objectCloseNewline)
		return err
	})
}

func (a *PoolsHandler) GetConcentratedPoolTicks(c echo.Context) error {
	idStr := c.Param("id")
	poolID, err := strconv.ParseUint(idStr, 10, 64)
	if err != nil {
		return c.JSON(http.StatusBadRequest, ResponseError{Message: err.Error()})
	}

	pools, err := a.PUsecase.GetTickModelMap([]uint64{poolID})
	if err != nil {
		return c.JSON(domain.GetStatusCode(err), ResponseError{Message: err.Error()})
	}

	tickModel, ok := pools[poolID]
	if !ok {
		return c.JSON(http.StatusNotFound, ResponseError{Message: "tick model not found for given pool"})
	}

	if shouldPrettyPrint(c) {
		return c.JSON(http.StatusOK, tickModel)
	}

	compress := tickModel != nil && len(tickModel.Ticks) >= minTicksForGzip
	return deliveryhttp.StreamJSON(c, http.StatusOK, compress, func(w io.Writer) error {
		if err := deliveryhttp.MarshalResponseWrite(w, tickModel); err != nil {
			return err
		}
		_, err := w.Write(newlineByte)
		return err
	})
}

// @Summary Get canonical orderbook pool ID for the given base and quote.
// @Description Returns the canonical orderbook pool ID for the given base and quote.
// @Description if the pool ID is not found for the given pair, it returns an error.
// @Description if the base or quote denom are not provided, it returns an error.
// @Produce  json
// @Param  base  query  string  true  "Base denom"
// @Param  quote  query  string  true  "Quote denom"
// @Success 200  {object} domain.CanonicalOrderBooksResult  "Canonical Orderbook Pool ID for the given base and quote"
// @Router /pools/canonical-orderbook [get]
func (a *PoolsHandler) GetCanonicalOrderbook(c echo.Context) error {
	base := c.QueryParam("base")
	if base == "" {
		return c.JSON(http.StatusBadRequest, ResponseError{Message: "base must be provided"})
	}

	quote := c.QueryParam("quote")
	if quote == "" {
		return c.JSON(http.StatusBadRequest, ResponseError{Message: "quote must be provided"})
	}

	poolID, contractAddres, err := a.PUsecase.GetCanonicalOrderbookPool(base, quote)
	if err != nil {
		return c.JSON(domain.GetStatusCode(err), ResponseError{Message: err.Error()})
	}

	return c.JSON(http.StatusOK, domain.CanonicalOrderBooksResult{
		Base:            base,
		Quote:           quote,
		PoolID:          poolID,
		ContractAddress: contractAddres,
	})
}

// @Summary Get entries for all supported orderbook base and quote denoms.
// @Description Returns the list of canonical orderbook pool ID entries for all possible base and quote combinations.
// @Produce  json
// @Success 200  {array}  domain.CanonicalOrderBooksResult  "List of canonical orderbook ool ID entries for all base and quotes"
// @Router /pools/canonical-orderbooks [get]
func (a *PoolsHandler) GetCanonicalOrderbooks(c echo.Context) error {
	orderbookData, err := a.PUsecase.GetAllCanonicalOrderbookPoolIDs()
	if err != nil {
		return c.JSON(domain.GetStatusCode(err), ResponseError{Message: err.Error()})
	}

	return c.JSON(http.StatusOK, orderbookData)
}

// convertPoolToResponse converts a given pool to the appropriate response type.
func convertPoolToResponse(pool ingesttypes.PoolI) PoolResponse {
	chainModel := pool.GetUnderlyingPool()
	sqsModel := pool.GetSQSPoolModel()
	var poolType poolmanagertypes.PoolType
	if chainModel != nil {
		poolType = chainModel.GetType()
	} else {
		poolType = pool.GetType()
	}
	return PoolResponse{
		ChainModel:        chainModel,
		Balances:          sqsModel.Balances,
		Type:              poolType,
		SpreadFactor:      sqsModel.SpreadFactor,
		LiquidityCap:      sqsModel.PoolLiquidityCap,
		LiquidityCapError: sqsModel.PoolLiquidityCapError,
		APRData:           pool.GetAPRData(),
		FeesData:          pool.GetFeesData(),
	}
}

// convertPoolsToResponse converts the given pools to the appropriate response type.
func convertPoolsToResponse(c echo.Context, req *api.GetPoolsRequest, p []ingesttypes.PoolI, total uint64) any {
	pools := make([]PoolResponse, 0, len(p))
	for _, pool := range p {
		pools = append(pools, convertPoolToResponse(pool))
	}

	if req.IsLegacy(c) {
		return pools // backward compatibility
	}

	return &GetPoolsResponse{
		Data: pools,
		Meta: v1beta1.NewPaginationResponse(req.Pagination, total),
	}
}

const (
	// Minimum item counts before enabling gzip compression, avoiding gzip framing overhead on tiny responses.
	minPoolsForGzip = 4
	minTicksForGzip = 16

	maxPooledCorePrefixSliceCap = 8192
)

// poolCoreResponse mirrors the non-incentive prefix fields of PoolResponse in exact wire order
// so each PoolWrapper can cache its pre-serialized JSON prefix independently of APR/fees data.
type poolCoreResponse struct {
	ChainModel        poolmanagertypes.PoolI    `json:"chain_model"`
	Balances          sdk.Coins                 `json:"balances"`
	Type              poolmanagertypes.PoolType `json:"type"`
	SpreadFactor      osmomath.Dec              `json:"spread_factor"`
	LiquidityCap      osmomath.Int              `json:"liquidity_cap"`
	LiquidityCapError string                    `json:"liquidity_cap_error"`
}

// emptyIncentivesJSONSuffix is the exact v1 JSON encoding of zero-valued apr_data and fees_data
// followed by the closing brace of PoolResponse.
var (
	emptyIncentivesJSONSuffix = []byte(`,"apr_data":{"swap_fees":{},"superfluid":{},"osmosis":{},"boost":{},"total_apr":{}},"fees_data":{"volume_24h":0,"volume_7d":0,"fees_spent_24h":0,"fees_spent_7d":0,"fees_percentage":""}}`)
	aprFieldPrefix            = []byte(`,"apr_data":`)
	feesFieldPrefix           = []byte(`,"fees_data":`)
	dataEnvelopeOpen          = []byte(`{"data":[`)
	metaFieldPrefix           = []byte(`],"meta":`)
	objectCloseNewline        = []byte("}\n")
	arrayCloseNewline         = []byte("]\n")
	commaByte                 = []byte{','}
	openBracketByte           = []byte{'['}
	closeBraceByte            = []byte{'}'}
	newlineByte               = []byte{'\n'}

	zeroAPRData  sqspassthroughdomain.PoolAPRDataStatusWrap
	zeroFeesData sqspassthroughdomain.PoolFeesDataStatusWrap
)

var corePrefixSlicePool = sync.Pool{
	New: func() any {
		s := make([][]byte, 0, 256)
		return &s
	},
}

func getCorePrefixSlice(n int) *[][]byte {
	sp := corePrefixSlicePool.Get().(*[][]byte)
	s := *sp
	if cap(s) < n {
		s = make([][]byte, n)
	} else {
		s = s[:n]
	}
	*sp = s
	return sp
}

func putCorePrefixSlice(sp *[][]byte) {
	s := *sp
	if cap(s) > maxPooledCorePrefixSliceCap {
		return
	}
	clear(s)
	*sp = s[:0]
	corePrefixSlicePool.Put(sp)
}

func shouldPrettyPrint(c echo.Context) bool {
	if c.QueryParams().Has("pretty") {
		return true
	}
	return c.Echo() != nil && c.Echo().Debug
}

func buildPoolCoreJSONPrefix(chainModel poolmanagertypes.PoolI, sqsModel ingesttypes.SQSPool) ([]byte, error) {
	var poolType poolmanagertypes.PoolType
	if chainModel != nil {
		poolType = chainModel.GetType()
	}
	return buildPoolCoreJSONPrefixWithType(chainModel, sqsModel, poolType)
}

func buildPoolCoreJSONPrefixWithType(chainModel poolmanagertypes.PoolI, sqsModel ingesttypes.SQSPool, poolType poolmanagertypes.PoolType) ([]byte, error) {
	var buf bytes.Buffer
	buf.Grow(1024)
	err := deliveryhttp.MarshalResponseWrite(&buf, poolCoreResponse{
		ChainModel:        chainModel,
		Balances:          sqsModel.Balances,
		Type:              poolType,
		SpreadFactor:      sqsModel.SpreadFactor,
		LiquidityCap:      sqsModel.PoolLiquidityCap,
		LiquidityCapError: sqsModel.PoolLiquidityCapError,
	})
	if err != nil {
		return nil, err
	}
	b := buf.Bytes()
	if len(b) == 0 || b[len(b)-1] != '}' {
		return nil, io.ErrUnexpectedEOF
	}
	// Strip the closing '}' so apr_data and fees_data can be appended directly, and copy into an
	// exact-sized slice so the cached bytes retain no excess buffer capacity.
	prefix := make([]byte, len(b)-1)
	copy(prefix, b[:len(b)-1])
	return prefix, nil
}

func validateIncentivesFinite(apr sqspassthroughdomain.PoolAPRDataStatusWrap, fees sqspassthroughdomain.PoolFeesDataStatusWrap) error {
	if apr == zeroAPRData && fees == zeroFeesData {
		return nil
	}
	for _, f := range [...]float64{
		apr.SwapFees.Lower, apr.SwapFees.Upper,
		apr.SuperfluidAPR.Lower, apr.SuperfluidAPR.Upper,
		apr.OsmosisAPR.Lower, apr.OsmosisAPR.Upper,
		apr.BoostAPR.Lower, apr.BoostAPR.Upper,
		apr.TotalAPR.Lower, apr.TotalAPR.Upper,
		fees.Volume24h, fees.Volume7d,
		fees.FeesSpent24h, fees.FeesSpent7d,
	} {
		if math.IsNaN(f) || math.IsInf(f, 0) {
			return fmt.Errorf("non-finite incentive value: %v", f)
		}
	}
	return nil
}
