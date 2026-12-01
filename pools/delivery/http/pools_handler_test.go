package http

import (
	"compress/gzip"
	jsonv1 "encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/require"

	"github.com/osmosis-labs/osmosis/osmomath"
	"github.com/osmosis-labs/osmosis/v31/ingest/types/passthroughdomain"

	deliveryhttp "github.com/osmosis-labs/sqs/delivery/http"
	"github.com/osmosis-labs/sqs/domain"
	"github.com/osmosis-labs/sqs/domain/mocks"
	ingesttypes "github.com/osmosis-labs/sqs/ingest/types"
	"github.com/osmosis-labs/sqs/log"
	poolsusecase "github.com/osmosis-labs/sqs/pools/usecase"
	routerrepo "github.com/osmosis-labs/sqs/router/repository"
	"github.com/osmosis-labs/sqs/router/usecase/routertesting/parsing"
	"github.com/osmosis-labs/sqs/sqsutil/datafetchers"
	tokensusecase "github.com/osmosis-labs/sqs/tokens/usecase"
)

const (
	poolsFixture  = "../../../router/usecase/routertesting/parsing/pools.json"
	tokensFixture = "../../../router/usecase/routertesting/parsing/tokens.json"
)

// fixturePools returns every pool type in the mainnet fixture, a third of them carrying APR and
// fees data with zero and non-zero fields and status flags in both states.
func fixturePools(t *testing.T) []ingesttypes.PoolI {
	t.Helper()
	pools, _, err := parsing.ReadPools(poolsFixture)
	require.NoError(t, err)
	require.NotEmpty(t, pools)

	for i, pool := range pools {
		if i%3 != 0 {
			continue
		}
		pool.SetAPRData(passthroughdomain.PoolAPRDataStatusWrap{
			PoolAPR: passthroughdomain.PoolAPR{
				PoolID:   pool.GetId(),
				SwapFees: passthroughdomain.PoolDataRange{Lower: 0.25},
				TotalAPR: passthroughdomain.PoolDataRange{Lower: 1.5, Upper: 12},
			},
			IsStale: i%2 == 0,
		})
		pool.SetFeesData(passthroughdomain.PoolFeesDataStatusWrap{
			PoolFee: passthroughdomain.PoolFee{
				PoolID:         "ignored",
				Volume24h:      1234.5,
				FeesSpent7d:    7,
				FeesPercentage: "0.2%",
			},
			IsError: i%2 == 1,
		})
	}
	return pools
}

func servePools(t *testing.T, pools []ingesttypes.PoolI, target string) *httptest.ResponseRecorder {
	t.Helper()
	e := deliveryhttp.NewEcho()
	NewPoolsHandler(e, &mocks.PoolsUsecaseMock{
		GetPoolsFunc: func(...domain.PoolsOption) ([]ingesttypes.PoolI, uint64, error) {
			return pools, uint64(len(pools)), nil
		},
	})
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, target, nil))
	return rec
}

// v1PoolsJSON is the body encoding/json v1 produced for the pools before the v2 migration.
func v1PoolsJSON(t *testing.T, pools []ingesttypes.PoolI) []byte {
	t.Helper()
	responses := make([]PoolResponse, 0, len(pools))
	for _, pool := range pools {
		responses = append(responses, convertPoolToResponse(pool))
	}
	want, err := jsonv1.Marshal(responses)
	require.NoError(t, err)
	return want
}

// Pool responses embed Osmosis-owned types (chain models, passthrough APR and fees wraps) whose
// v1 encoding v2 either rejects or changes. The pools must keep their v1 bytes exactly.
func TestGetPools_PoolsKeepV1Encoding(t *testing.T) {
	pools := fixturePools(t)
	want := v1PoolsJSON(t, pools)

	t.Run("legacy array", func(t *testing.T) {
		rec := servePools(t, pools, "/pools?IDs=1")

		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		require.Equal(t, string(want)+"\n", rec.Body.String())
	})

	t.Run("paginated", func(t *testing.T) {
		rec := servePools(t, pools, "/pools?pagination[limit]=10")

		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		var got struct {
			Data jsonv1.RawMessage `json:"data"`
		}
		require.NoError(t, jsonv1.Unmarshal(rec.Body.Bytes(), &got))
		require.Equal(t, string(want), string(got.Data))
	})

	t.Run("gzip matches v1 bytes", func(t *testing.T) {
		e := deliveryhttp.NewEcho()
		NewPoolsHandler(e, &mocks.PoolsUsecaseMock{
			GetPoolsFunc: func(...domain.PoolsOption) ([]ingesttypes.PoolI, uint64, error) {
				return pools, uint64(len(pools)), nil
			},
		})
		req := httptest.NewRequest(http.MethodGet, "/pools?IDs=1", nil)
		req.Header.Set(echo.HeaderAcceptEncoding, "gzip")
		rec := httptest.NewRecorder()
		e.ServeHTTP(rec, req)

		require.Equal(t, http.StatusOK, rec.Code)
		require.Equal(t, "gzip", rec.Header().Get(echo.HeaderContentEncoding))
		require.Equal(t, echo.HeaderAcceptEncoding, rec.Header().Get(echo.HeaderVary))

		zr, err := gzip.NewReader(rec.Body)
		require.NoError(t, err)
		body, err := io.ReadAll(zr)
		require.NoError(t, err)
		require.NoError(t, zr.Close())
		require.Equal(t, string(want)+"\n", string(body))
	})

	t.Run("pretty query parameter", func(t *testing.T) {
		rec := servePools(t, pools[:2], "/pools?IDs=1&pretty")
		require.Equal(t, http.StatusOK, rec.Code)
		require.Contains(t, rec.Body.String(), "\n  {")
		require.JSONEq(t, string(v1PoolsJSON(t, pools[:2])), rec.Body.String())
	})

	t.Run("echo Debug mode indents response", func(t *testing.T) {
		e := deliveryhttp.NewEcho()
		e.Debug = true
		NewPoolsHandler(e, &mocks.PoolsUsecaseMock{
			GetPoolsFunc: func(...domain.PoolsOption) ([]ingesttypes.PoolI, uint64, error) {
				return pools[:1], 1, nil
			},
		})
		rec := httptest.NewRecorder()
		e.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/pools?IDs=1", nil))
		require.Equal(t, http.StatusOK, rec.Code)
		require.Contains(t, rec.Body.String(), "\n  {")
	})

	t.Run("non-finite incentive float fails cleanly before committing 200", func(t *testing.T) {
		badPool := pools[0]
		badCopy := ingesttypes.NewPool(badPool.GetUnderlyingPool(), badPool.GetSQSPoolModel())
		badCopy.SetFeesData(passthroughdomain.PoolFeesDataStatusWrap{
			PoolFee: passthroughdomain.PoolFee{Volume24h: math.NaN()},
		})
		rec := servePools(t, []ingesttypes.PoolI{badCopy}, "/pools?IDs=1")
		require.Equal(t, http.StatusInternalServerError, rec.Code)
		require.JSONEq(t, `{"message":"Internal Server Error"}`, rec.Body.String())
	})
}

func TestGetPools_CacheInvalidatedOnMutation(t *testing.T) {
	pools, _, err := parsing.ReadPools(poolsFixture)
	require.NoError(t, err)
	target := pools[0]

	// Warm the per-pool core JSON cache.
	rec1 := servePools(t, []ingesttypes.PoolI{target}, "/pools?IDs=1")
	require.Equal(t, http.StatusOK, rec1.Code)
	require.Equal(t, string(v1PoolsJSON(t, []ingesttypes.PoolI{target}))+"\n", rec1.Body.String())

	// Mutate liquidity cap and error; cached core JSON must be invalidated immediately.
	target.SetLiquidityCap(osmomath.NewInt(987654321))
	target.SetLiquidityCapError("repricing-error")

	rec2 := servePools(t, []ingesttypes.PoolI{target}, "/pools?IDs=1")
	require.Equal(t, http.StatusOK, rec2.Code)
	require.Equal(t, string(v1PoolsJSON(t, []ingesttypes.PoolI{target}))+"\n", rec2.Body.String())
	require.Contains(t, rec2.Body.String(), `"liquidity_cap":"987654321"`)
	require.Contains(t, rec2.Body.String(), `"liquidity_cap_error":"repricing-error"`)
}

func TestGetPools_IncentivesDoNotLeakAcrossRequests(t *testing.T) {
	e, _, _, cleanup := setupRealPoolsHandler(t)
	defer cleanup()

	// Request with market incentives first.
	recWith := httptest.NewRecorder()
	e.ServeHTTP(recWith, httptest.NewRequest(http.MethodGet, "/pools?filter[with_market_incentives]=true&page[number]=0&page[size]=10&sort=id", nil))
	require.Equal(t, http.StatusOK, recWith.Code)
	require.Contains(t, recWith.Body.String(), `"volume_24h":1234.5`)

	// Subsequent request without market incentives must not observe mutated APR/fees from the first request.
	recWithout := httptest.NewRecorder()
	e.ServeHTTP(recWithout, httptest.NewRequest(http.MethodGet, "/pools?page[number]=0&page[size]=10&sort=id", nil))
	require.Equal(t, http.StatusOK, recWithout.Code)
	require.NotContains(t, recWithout.Body.String(), `"volume_24h":1234.5`)
}

func TestGetConcentratedPoolTicks_StreamingAndGzip(t *testing.T) {
	e, largestTickID, tickModel, cleanup := setupRealPoolsHandler(t)
	defer cleanup()

	// Compare byte-for-byte against the Echo JSONSerializer output for TickModel.
	wantRec := httptest.NewRecorder()
	wantCtx := e.NewContext(httptest.NewRequest(http.MethodGet, "/", nil), wantRec)
	require.NoError(t, deliveryhttp.JSONSerializer{}.Serialize(wantCtx, tickModel, ""))

	// Uncompressed streaming response.
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, fmt.Sprintf("/pools/ticks/%d", largestTickID), nil))
	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, wantRec.Body.String(), rec.Body.String())

	// Gzipped streaming response.
	reqGz := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/pools/ticks/%d", largestTickID), nil)
	reqGz.Header.Set(echo.HeaderAcceptEncoding, "gzip")
	recGz := httptest.NewRecorder()
	e.ServeHTTP(recGz, reqGz)
	require.Equal(t, http.StatusOK, recGz.Code)
	require.Equal(t, "gzip", recGz.Header().Get(echo.HeaderContentEncoding))

	zr, err := gzip.NewReader(recGz.Body)
	require.NoError(t, err)
	gotGz, err := io.ReadAll(zr)
	require.NoError(t, err)
	require.NoError(t, zr.Close())
	require.Equal(t, wantRec.Body.String(), string(gotGz))
}

func setupRealPoolsHandler(tb testing.TB) (*echo.Echo, uint64, *ingesttypes.TickModel, func()) {
	tb.Helper()
	pools, tickMap, err := parsing.ReadPools(poolsFixture)
	require.NoError(tb, err)
	tokens, err := parsing.ReadTokensMetadata(tokensFixture)
	require.NoError(tb, err)

	logger := &log.NoOpLogger{}
	repo := routerrepo.New(logger)
	tokUC := tokensusecase.NewTokensUsecase(tokens, 100, logger)
	puc, err := poolsusecase.NewPoolsUsecase(
		&domain.PoolsConfig{OrderbookCodeIDs: []uint64{885, 814}},
		"localhost:9090",
		repo,
		tokUC.GetChainScalingFactorByDenomMut,
		tokUC,
		logger,
	)
	require.NoError(tb, err)

	aprData := make(map[uint64]passthroughdomain.PoolAPR, len(pools)/3)
	feeData := make(map[uint64]passthroughdomain.PoolFee, len(pools)/3)
	var largestTickID uint64
	var largestTickModel *ingesttypes.TickModel
	for i, pool := range pools {
		if tm, ok := tickMap[pool.GetId()]; ok && tm != nil {
			_ = pool.SetTickModel(tm)
			if largestTickModel == nil || len(tm.Ticks) > len(largestTickModel.Ticks) {
				largestTickModel = tm
				largestTickID = pool.GetId()
			}
		}
		if i%3 == 0 {
			aprData[pool.GetId()] = passthroughdomain.PoolAPR{
				PoolID:   pool.GetId(),
				SwapFees: passthroughdomain.PoolDataRange{Lower: 0.25, Upper: 1.5},
				TotalAPR: passthroughdomain.PoolDataRange{Lower: 1.5, Upper: 12.0},
			}
			feeData[pool.GetId()] = passthroughdomain.PoolFee{
				PoolID:         fmt.Sprintf("%d", pool.GetId()),
				Volume24h:      1234.5,
				Volume7d:       9876.5,
				FeesSpent24h:   12.3,
				FeesSpent7d:    87.6,
				FeesPercentage: "0.2%",
			}
		}
	}

	require.NoError(tb, puc.StorePools(pools))

	aprFetcher := datafetchers.NewMapFetcher(func() (map[uint64]passthroughdomain.PoolAPR, error) {
		return aprData, nil
	}, time.Hour, logger)
	feeFetcher := datafetchers.NewMapFetcher(func() (map[uint64]passthroughdomain.PoolFee, error) {
		return feeData, nil
	}, time.Hour, logger)

	for range 100 {
		if _, _, err1 := aprFetcher.Get(); err1 == nil {
			if _, _, err2 := feeFetcher.Get(); err2 == nil {
				break
			}
		}
		time.Sleep(5 * time.Millisecond)
	}
	puc.RegisterAPRFetcher(aprFetcher)
	puc.RegisterPoolFeesFetcher(feeFetcher)

	e := deliveryhttp.NewEcho()
	NewPoolsHandler(e, puc)

	return e, largestTickID, largestTickModel, func() {
		aprFetcher.Close()
		feeFetcher.Close()
	}
}

type benchCountingResponseWriter struct {
	hdr http.Header
	n   int64
}

func newBenchCountingResponseWriter() *benchCountingResponseWriter {
	return &benchCountingResponseWriter{hdr: make(http.Header, 8)}
}

func (w *benchCountingResponseWriter) reset() {
	clear(w.hdr)
	w.n = 0
}

func (w *benchCountingResponseWriter) Header() http.Header { return w.hdr }
func (w *benchCountingResponseWriter) Write(p []byte) (int, error) {
	w.n += int64(len(p))
	return len(p), nil
}
func (w *benchCountingResponseWriter) WriteHeader(int) {}

func BenchmarkGetPools(b *testing.B) {
	e, largestTickID, _, cleanup := setupRealPoolsHandler(b)
	defer cleanup()

	cases := []struct {
		name           string
		target         string
		acceptEncoding string
	}{
		{name: "All", target: "/pools"},
		{name: "All_Gzip", target: "/pools", acceptEncoding: "gzip"},
		{name: "All_WithIncentives", target: "/pools?filter[with_market_incentives]=true"},
		{name: "Paginated50_Sorted_WithIncentives", target: "/pools?page[number]=0&page[size]=50&sort=-totalFiatValueLocked&filter[with_market_incentives]=true"},
		{name: "SingleID_Legacy", target: "/pools?IDs=1"},
		{name: "Search_Partial", target: "/pools?filter[search]=osmo"},
		{name: "FilterDenom", target: "/pools?filter[denom]=osmo"},
		{name: "Ticks_LargestPool", target: fmt.Sprintf("/pools/ticks/%d", largestTickID)},
		{name: "Ticks_LargestPool_Gzip", target: fmt.Sprintf("/pools/ticks/%d", largestTickID), acceptEncoding: "gzip"},
		{name: "CanonicalOrderbooks", target: "/pools/canonical-orderbooks"},
	}

	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			req := httptest.NewRequest(http.MethodGet, tc.target, nil)
			if tc.acceptEncoding != "" {
				req.Header.Set(echo.HeaderAcceptEncoding, tc.acceptEncoding)
			}
			rw := newBenchCountingResponseWriter()
			// Warm cache once before measuring steady-state serving.
			e.ServeHTTP(rw, req)
			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				rw.reset()
				e.ServeHTTP(rw, req)
				b.SetBytes(rw.n)
			}
		})
	}
}
