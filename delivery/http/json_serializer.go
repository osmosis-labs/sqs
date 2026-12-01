package http

import (
	"bufio"
	"bytes"
	"compress/gzip"
	jsonv1 "encoding/json"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"strconv"
	"strings"
	"sync"

	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/labstack/echo/v4"

	"github.com/osmosis-labs/osmosis/osmomath"
	"github.com/osmosis-labs/osmosis/v31/ingest/types/passthroughdomain"
	"github.com/osmosis-labs/osmosis/v31/x/gamm/pool-models/balancer"
	poolmanagertypes "github.com/osmosis-labs/osmosis/v31/x/poolmanager/types"
	sqsosmomath "github.com/osmosis-labs/sqs/domain/osmomath"
)

// MaxJSONRequestBodyBytes bounds a JSON request body decoded through the Echo serializer.
// No SQS endpoint accepts a JSON body today; the bound keeps a future binding from reading
// an arbitrarily large body into memory.
const MaxJSONRequestBodyBytes = 1 << 20

// maxPooledResponseBufferBytes keeps the occasional very large buffered response from pinning
// its buffer in the pool; such buffers are left to the garbage collector.
const maxPooledResponseBufferBytes = 1 << 20

// streamWriterBufferBytes is the fixed-size bufio.Writer buffer used when streaming large JSON
// responses directly to the HTTP connection without buffering the entire payload in memory.
const streamWriterBufferBytes = 32 << 10

var (
	responseBufferPool = sync.Pool{New: func() any { return new(bytes.Buffer) }}
	streamWriterPool   = sync.Pool{New: func() any { return bufio.NewWriterSize(io.Discard, streamWriterBufferBytes) }}
	gzipWriterPool     = sync.Pool{New: func() any {
		w, _ := gzip.NewWriterLevel(io.Discard, gzip.BestSpeed)
		return w
	}}
)

// responseOptions encode every Echo response and server-sent event. Built once so json can cache
// its per-type function lookups on the marshalers.
var responseOptions = json.JoinOptions(
	json.WithMarshalers(json.JoinMarshalers(sqsosmomath.JSONMarshalers, dependencyMarshalers)),
	// Handlers echo user input (query parameters, denoms) in error messages. v1 replaced invalid
	// UTF-8 with U+FFFD; rejecting it would turn those 400s into 500s.
	jsontext.AllowInvalidUTF8(true),
)

// v1LeafOptions provide encoding/json v1 semantics plus fast numeric and sdk.Coins marshalers,
// used inside balancerPoolMarshaler to avoid an initialization cycle with v1DependencyOptions.
var v1LeafOptions = json.JoinOptions(
	jsonv1.DefaultOptionsV1(),
	json.WithMarshalers(json.JoinMarshalers(
		sqsosmomath.JSONMarshalers,
		sdkCoinsMarshaler,
		intAsLegacyDecMarshaler,
	)),
)

// v1DependencyOptions stream Osmosis-owned pool models directly into the outer jsontext.Encoder
// with encoding/json v1 semantics (omitting zero numbers on generated omitempty tags, encoding
// time.Duration as nanoseconds, HTML escaping) while still accelerating Osmosis numeric types,
// sdk.Coins, and balancer.Pool without nested json.Marshal buffers or re-parsing.
var v1DependencyOptions = json.JoinOptions(
	jsonv1.DefaultOptionsV1(),
	json.WithMarshalers(json.JoinMarshalers(
		sqsosmomath.JSONMarshalers,
		sdkCoinsMarshaler,
		intAsLegacyDecMarshaler,
		balancerPoolMarshaler,
	)),
)

// dependencyMarshalers keep exact v1 wire bytes for Osmosis-owned response types while streaming
// directly into the outer encoder instead of allocating intermediate []byte slices per value.
var dependencyMarshalers = json.JoinMarshalers(
	sdkCoinsMarshaler,
	poolIMarshaler,
	aprStatusWrapMarshaler,
	feesStatusWrapMarshaler,
)

// sdkCoinsMarshaler writes sdk.Coins directly as a JSON array of coins, bypassing
// sdk.Coins.MarshalJSON (which calls nested encoding/json.Marshal and drops osmomath marshalers).
// Nil slices encode as [], matching sdk.Coins.MarshalJSON. String tokens inherit the enclosing
// encoder's escaping rules (v2 defaults at top level, v1 HTML escaping inside chain_model).
var sdkCoinsMarshaler = json.MarshalToFunc(func(enc *jsontext.Encoder, coins sdk.Coins) error {
	if err := enc.WriteToken(jsontext.BeginArray); err != nil {
		return err
	}
	var numBuf [128]byte
	for i := range coins {
		c := &coins[i]
		if err := enc.WriteToken(jsontext.BeginObject); err != nil {
			return err
		}
		if err := enc.WriteToken(jsontext.String("denom")); err != nil {
			return err
		}
		if err := enc.WriteToken(jsontext.String(c.Denom)); err != nil {
			return err
		}
		if err := enc.WriteToken(jsontext.String("amount")); err != nil {
			return err
		}
		if bi := c.Amount.BigIntMut(); bi != nil {
			if err := enc.WriteValue(sqsosmomath.AppendQuotedInt(numBuf[:0], bi)); err != nil {
				return err
			}
		} else {
			if err := enc.WriteToken(jsontext.String("0")); err != nil {
				return err
			}
		}
		if err := enc.WriteToken(jsontext.EndObject); err != nil {
			return err
		}
	}
	return enc.WriteToken(jsontext.EndArray)
})

type intAsLegacyDec osmomath.Int

var intAsLegacyDecMarshaler = json.MarshalToFunc(func(enc *jsontext.Encoder, v intAsLegacyDec) error {
	bi := osmomath.Int(v).BigIntMut()
	if bi == nil {
		return enc.WriteToken(jsontext.String("0.000000000000000000"))
	}
	var buf [160]byte
	return enc.WriteValue(sqsosmomath.AppendQuotedIntAsLegacyDec(buf[:0], bi))
})

// balancerPoolWire matches balancer.Pool.MarshalJSON's wire layout (balancerPoolPretty).
// Unlike upstream MarshalJSON, p.Address is emitted verbatim without Bech32 decode/re-encode
// validation (ingested chain pools already carry canonical Bech32 addresses), and TotalWeight is
// formatted directly as an 18-decimal string without allocating a scaled big.Int.
type balancerPoolWire struct {
	Address            string               `json:"address"`
	Id                 uint64               `json:"id"`
	PoolParams         balancer.PoolParams  `json:"pool_params"`
	FuturePoolGovernor string               `json:"future_pool_governor"`
	TotalWeight        intAsLegacyDec       `json:"total_weight"`
	TotalShares        sdk.Coin             `json:"total_shares"`
	PoolAssets         []balancer.PoolAsset `json:"pool_assets"`
}

var balancerPoolMarshaler = json.MarshalToFunc(func(enc *jsontext.Encoder, p balancer.Pool) error {
	return json.MarshalEncode(enc, balancerPoolWire{
		Address:            p.Address,
		Id:                 p.Id,
		PoolParams:         p.PoolParams,
		FuturePoolGovernor: p.FuturePoolGovernor,
		TotalWeight:        intAsLegacyDec(p.TotalWeight),
		TotalShares:        p.TotalShares,
		PoolAssets:         p.PoolAssets,
	}, v1LeafOptions)
})

var poolIMarshaler = json.MarshalToFunc(func(enc *jsontext.Encoder, v poolmanagertypes.PoolI) error {
	if v == nil {
		return enc.WriteToken(jsontext.Null)
	}
	return json.MarshalEncode(enc, v, v1DependencyOptions)
})

type poolDataRangeWire struct {
	Lower float64 `json:"lower,omitzero"`
	Upper float64 `json:"upper,omitzero"`
}

type poolAPRStatusWire struct {
	SwapFees      poolDataRangeWire `json:"swap_fees"`
	SuperfluidAPR poolDataRangeWire `json:"superfluid"`
	OsmosisAPR    poolDataRangeWire `json:"osmosis"`
	BoostAPR      poolDataRangeWire `json:"boost"`
	TotalAPR      poolDataRangeWire `json:"total_apr"`
	IsStale       bool              `json:"is_stale,omitzero"`
	IsError       bool              `json:"is_error,omitzero"`
}

var aprStatusWrapMarshaler = json.MarshalToFunc(func(enc *jsontext.Encoder, v passthroughdomain.PoolAPRDataStatusWrap) error {
	return json.MarshalEncode(enc, poolAPRStatusWire{
		SwapFees:      poolDataRangeWire{Lower: v.SwapFees.Lower, Upper: v.SwapFees.Upper},
		SuperfluidAPR: poolDataRangeWire{Lower: v.SuperfluidAPR.Lower, Upper: v.SuperfluidAPR.Upper},
		OsmosisAPR:    poolDataRangeWire{Lower: v.OsmosisAPR.Lower, Upper: v.OsmosisAPR.Upper},
		BoostAPR:      poolDataRangeWire{Lower: v.BoostAPR.Lower, Upper: v.BoostAPR.Upper},
		TotalAPR:      poolDataRangeWire{Lower: v.TotalAPR.Lower, Upper: v.TotalAPR.Upper},
		IsStale:       v.IsStale,
		IsError:       v.IsError,
	}, v1LeafOptions)
})

type poolFeesStatusWire struct {
	Volume24h      float64 `json:"volume_24h"`
	Volume7d       float64 `json:"volume_7d"`
	FeesSpent24h   float64 `json:"fees_spent_24h"`
	FeesSpent7d    float64 `json:"fees_spent_7d"`
	FeesPercentage string  `json:"fees_percentage"`
	IsStale        bool    `json:"is_stale,omitzero"`
	IsError        bool    `json:"is_error,omitzero"`
}

var feesStatusWrapMarshaler = json.MarshalToFunc(func(enc *jsontext.Encoder, v passthroughdomain.PoolFeesDataStatusWrap) error {
	return json.MarshalEncode(enc, poolFeesStatusWire{
		Volume24h:      v.Volume24h,
		Volume7d:       v.Volume7d,
		FeesSpent24h:   v.FeesSpent24h,
		FeesSpent7d:    v.FeesSpent7d,
		FeesPercentage: v.FeesPercentage,
		IsStale:        v.IsStale,
		IsError:        v.IsError,
	}, v1LeafOptions)
})

// MarshalResponseWrite encodes v into w using the production Echo response options.
func MarshalResponseWrite(w io.Writer, v any) error {
	return json.MarshalWrite(w, v, responseOptions)
}

// StreamJSON writes an HTTP JSON response directly through a pooled 32 KiB writer (or a pooled
// best-speed gzip writer when compress is true and the client advertises gzip in Accept-Encoding),
// avoiding multi-megabyte per-request response buffers and slow-client heap retention.
//
// Callers must validate inputs and fallible encodings before calling StreamJSON because headers
// and status are committed before write runs. If write fails mid-stream, StreamJSON skips closing
// the gzip trailer / flushing the stream and panics with http.ErrAbortHandler so net/http resets
// the connection rather than delivering a truncated 200 OK body with a valid end-of-stream marker.
func StreamJSON(c echo.Context, status int, compress bool, write func(io.Writer) error) error {
	res := c.Response()
	hdr := res.Header()
	hdr.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)

	if compress {
		hdr.Add(echo.HeaderVary, echo.HeaderAcceptEncoding)
		if acceptsGzip(c.Request()) {
			hdr.Set(echo.HeaderContentEncoding, "gzip")
			res.WriteHeader(status)

			gz := gzipWriterPool.Get().(*gzip.Writer)
			gz.Reset(res)
			writeErr := write(gz)
			if writeErr != nil {
				// Do not emit a valid gzip EOF trailer on a truncated body.
				gz.Reset(io.Discard)
				gzipWriterPool.Put(gz)
				panic(http.ErrAbortHandler)
			}
			closeErr := gz.Close()
			gz.Reset(io.Discard)
			gzipWriterPool.Put(gz)
			if closeErr != nil {
				panic(http.ErrAbortHandler)
			}
			return nil
		}
	}

	res.WriteHeader(status)
	bw := streamWriterPool.Get().(*bufio.Writer)
	bw.Reset(res)
	writeErr := write(bw)
	if writeErr != nil {
		bw.Reset(io.Discard)
		streamWriterPool.Put(bw)
		panic(http.ErrAbortHandler)
	}
	flushErr := bw.Flush()
	bw.Reset(io.Discard)
	streamWriterPool.Put(bw)
	if flushErr != nil {
		panic(http.ErrAbortHandler)
	}
	return nil
}

// acceptsGzip reports whether req's Accept-Encoding header permits gzip encoding (RFC 9110).
// Explicit gzip entries take precedence over wildcard (*); any explicit gzip;q=0 rejects gzip.
func acceptsGzip(req *http.Request) bool {
	if req == nil {
		return false
	}
	hasExplicitGzip := false
	explicitGzipAllowed := false
	wildcardAllowed := false

	for _, header := range req.Header.Values(echo.HeaderAcceptEncoding) {
		for part := range strings.SplitSeq(header, ",") {
			coding, params, hasParams := strings.Cut(part, ";")
			coding = strings.TrimSpace(coding)
			isGzip := strings.EqualFold(coding, "gzip")
			isWildcard := coding == "*"
			if !isGzip && !isWildcard {
				continue
			}

			q := 1.0
			if hasParams {
				parsed, ok := parseQValue(params)
				if !ok {
					continue
				}
				q = parsed
			}

			if isGzip {
				hasExplicitGzip = true
				if q == 0 {
					return false
				}
				explicitGzipAllowed = true
			} else if q > 0 {
				wildcardAllowed = true
			}
		}
	}

	if hasExplicitGzip {
		return explicitGzipAllowed
	}
	return wildcardAllowed
}

// parseQValue parses an RFC 9110 qvalue parameter (0 <= q <= 1, finite).
// Returns (1, true) when no q parameter is present, or (0, false) if malformed.
func parseQValue(params string) (float64, bool) {
	for param := range strings.SplitSeq(params, ";") {
		k, v, ok := strings.Cut(param, "=")
		if !ok || !strings.EqualFold(strings.TrimSpace(k), "q") {
			continue
		}
		q, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
		if err != nil || math.IsNaN(q) || math.IsInf(q, 0) || q < 0 || q > 1 {
			return 0, false
		}
		return q, true
	}
	return 1, true
}

// JSONSerializer is an echo.JSONSerializer backed by encoding/json/v2.
//
// Responses use v2 defaults: nil slices and maps encode as [] and {}, omitempty omits only
// values that encode as empty JSON (null, "", {}, []), HTML characters are not escaped, and map
// entries are not sorted. Invalid UTF-8 in strings is replaced with U+FFFD, as v1 did. Osmosis
// decimals and integers are written through osmomath.JSONMarshalers, which produce the same bytes
// as their MarshalJSON methods; dependencyMarshalers keep v1 bytes for Osmosis-owned pool types.
//
// Requests are decoded with v2 defaults: field names match case sensitively, duplicate names
// and invalid UTF-8 are rejected, and the body must hold exactly one JSON value. Unknown
// fields are ignored.
type JSONSerializer struct{}

var _ echo.JSONSerializer = JSONSerializer{}

// Serialize encodes i into a buffer before writing it, so an encoding failure leaves the
// response uncommitted and Echo's error handler can still write a complete error response.
// Like Echo's default serializer, the body ends with a newline.
func (JSONSerializer) Serialize(c echo.Context, i any, indent string) error {
	buf, _ := responseBufferPool.Get().(*bytes.Buffer)
	buf.Reset()
	defer func() {
		if buf.Cap() <= maxPooledResponseBufferBytes {
			responseBufferPool.Put(buf)
		}
	}()

	opts := responseOptions
	if indent != "" {
		opts = json.JoinOptions(opts, jsontext.WithIndent(indent))
	}
	if err := json.MarshalWrite(buf, i, opts); err != nil {
		return err
	}
	buf.WriteByte('\n')

	_, err := c.Response().Write(buf.Bytes())
	return err
}

// Deserialize decodes exactly one JSON value from a request body of at most
// MaxJSONRequestBodyBytes. Malformed or semantically invalid JSON is a 400, an oversized
// body a 413; other errors, such as a failed read, are returned unchanged.
func (JSONSerializer) Deserialize(c echo.Context, i any) error {
	body := http.MaxBytesReader(c.Response().Writer, c.Request().Body, MaxJSONRequestBodyBytes)
	return decodeRequestError(json.UnmarshalRead(body, i))
}

func decodeRequestError(err error) error {
	if err == nil {
		return nil
	}

	var maxBytesErr *http.MaxBytesError
	if errors.As(err, &maxBytesErr) {
		msg := fmt.Sprintf("request body exceeds %d bytes", maxBytesErr.Limit)
		return echo.NewHTTPError(http.StatusRequestEntityTooLarge, msg).SetInternal(err)
	}

	var (
		syntacticErr *jsontext.SyntacticError
		semanticErr  *json.SemanticError
	)
	switch {
	case errors.As(err, &syntacticErr):
		return echo.NewHTTPError(http.StatusBadRequest, "malformed JSON: "+syntacticErr.Error()).SetInternal(err)
	case errors.As(err, &semanticErr):
		return echo.NewHTTPError(http.StatusBadRequest, "invalid JSON value: "+semanticErr.Error()).SetInternal(err)
	case errors.Is(err, io.ErrUnexpectedEOF):
		return echo.NewHTTPError(http.StatusBadRequest, "malformed JSON: unexpected end of input").SetInternal(err)
	default:
		return err
	}
}

// NewEcho returns an Echo instance that encodes and decodes JSON with JSONSerializer.
// Production and handler tests both construct Echo through it, so tests observe the
// production wire format.
func NewEcho() *echo.Echo {
	e := echo.New()
	e.JSONSerializer = JSONSerializer{}
	return e
}
