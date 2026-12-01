package osmomath

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"math/big"
	"strconv"

	sdkmath "cosmossdk.io/math"
	cosmosmath "github.com/osmosis-labs/osmosis/osmomath"
)

// JSONUnmarshalOptions decodes the exact Osmosis numeric types (cosmossdk.io/math.LegacyDec and Int,
// alias osmomath.Dec and osmomath.Int, plus osmomath.BigDec) straight from the token stream. Pass
// it to json.Unmarshal where large Osmosis models are decoded: the ingested SQS and tick models and
// the pool state files. Request decoding keeps the plain v2 defaults.
//
// Each type's UnmarshalJSON receives the already-scanned value and runs a nested json.Unmarshal
// only to extract the string, so every number is scanned twice and pays for a second decoder. Tick
// and orderbook models carry thousands of numbers, which made encoding/json/v2 slower than the
// previous jsoniter wrapper. Reading the string token once and parsing it with the owner's exported
// constructor removes that overhead. Accepted forms, precision and range remain those of
// sdkmath.LegacyNewDecFromStr, sdkmath.NewIntFromString and osmomath.NewBigDecFromStr, matching
// the dependencies' methods. Int keeps its base-0 grammar, but receives a fresh value
// instead of overwriting a big.Int that copies of the target may share.
//
// The option reaches only values decoded by the decoder it is passed to. Types whose own
// UnmarshalJSON calls json.Unmarshal internally (for example ingesttypes.TakerFeeMap) still decode
// their contents through the dependencies' methods: correct, just not accelerated.
var JSONUnmarshalOptions = json.WithUnmarshalers(json.JoinUnmarshalers(
	stringNumber(sdkmath.LegacyNewDecFromStr),
	stringNumber(parseInt),
	stringNumber(cosmosmath.NewBigDecFromStr),
))

// JSONMarshalOptions encodes sdkmath.LegacyDec, sdkmath.Int (alias osmomath.Dec and osmomath.Int),
// and cosmosmath.BigDec straight into the encoder without intermediate string allocations. Pass it
// to json.Marshal where responses carry many such numbers; the Echo response serializer uses it.
//
// Each type's MarshalJSON formats the value into heap-allocated buffers/strings, then runs a nested
// json.Marshal to quote it, and the outer encoder scans and copies those bytes again. Formatting
// the underlying big.Int directly into a stack scratch buffer and writing the quoted JSON value
// skips both the nested encoder and the per-number string/slice allocations. These formatters
// produce identical numeric text, so the JSON bytes are unchanged.
//
// Reuse this value rather than rebuilding it per call: json caches its per-type function lookups on it.
var JSONMarshalOptions = json.WithMarshalers(JSONMarshalers)

// JSONMarshalers are the marshalers behind JSONMarshalOptions. Callers that register marshalers
// of their own must join these into the same json.WithMarshalers option: a later WithMarshalers
// replaces an earlier one instead of adding to it.
var JSONMarshalers = json.JoinMarshalers(
	marshalIntTo(),
	marshalScaledDecTo(sdkmath.LegacyPrecision, func(v sdkmath.LegacyDec) *big.Int { return v.BigIntMut() }),
	marshalScaledDecTo(cosmosmath.BigDecPrecision, func(v cosmosmath.BigDec) *big.Int { return v.BigIntMut() }),
)

// AppendQuotedInt appends v formatted as a quoted base-10 JSON string to dst without mutating bi.
func AppendQuotedInt(dst []byte, bi *big.Int) []byte {
	dst = append(dst, '"')
	if bi.IsInt64() {
		dst = strconv.AppendInt(dst, bi.Int64(), 10)
	} else {
		dst = bi.Append(dst, 10)
	}
	return append(dst, '"')
}

// AppendQuotedIntAsLegacyDec appends bi (an unscaled integer) formatted as a quoted 18-decimal-place
// LegacyDec JSON string (e.g. "42.000000000000000000") without allocating a scaled big.Int.
func AppendQuotedIntAsLegacyDec(dst []byte, bi *big.Int) []byte {
	dst = append(dst, '"')
	if bi.IsInt64() {
		dst = strconv.AppendInt(dst, bi.Int64(), 10)
	} else {
		dst = bi.Append(dst, 10)
	}
	dst = append(dst, ".000000000000000000\""...)
	return dst
}

// appendQuotedScaledDec appends the fixed-point representation of bi * 10^-precision as a quoted
// JSON string to dst without mutating bi. Values fitting in int64 format with zero heap
// allocations; larger values write through big.Int.Append into the stack scratch buffer,
// avoiding the extra string and slice allocations of LegacyDec.String / BigDec.String.
func appendQuotedScaledDec(dst []byte, bi *big.Int, precision int) []byte {
	var rawBuf [384]byte
	var raw []byte
	if bi.IsInt64() {
		raw = strconv.AppendInt(rawBuf[:0], bi.Int64(), 10)
	} else {
		raw = bi.Append(rawBuf[:0], 10)
	}

	dst = append(dst, '"')
	if len(raw) > 0 && raw[0] == '-' {
		dst = append(dst, '-')
		raw = raw[1:]
	}

	if len(raw) <= precision {
		dst = append(dst, '0', '.')
		for range precision - len(raw) {
			dst = append(dst, '0')
		}
		dst = append(dst, raw...)
	} else {
		split := len(raw) - precision
		dst = append(dst, raw[:split]...)
		dst = append(dst, '.')
		dst = append(dst, raw[split:]...)
	}

	return append(dst, '"')
}

// marshalIntTo encodes a non-nil sdkmath.Int as a quoted JSON string directly from its big.Int.
// A nil-backed value falls through to the type's own MarshalJSON ("0").
func marshalIntTo() *json.Marshalers {
	return json.MarshalToFunc(func(enc *jsontext.Encoder, v sdkmath.Int) error {
		bi := v.BigIntMut()
		if bi == nil {
			return errors.ErrUnsupported // nothing written, so json falls back to the method
		}
		var buf [128]byte
		return enc.WriteValue(AppendQuotedInt(buf[:0], bi))
	})
}

// marshalScaledDecTo encodes a non-nil fixed-precision decimal type directly from its underlying
// big.Int without allocating intermediate strings or slices. A nil-backed value falls through to
// the type's own MarshalJSON.
func marshalScaledDecTo[T any](precision int, bigInt func(T) *big.Int) *json.Marshalers {
	return json.MarshalToFunc(func(enc *jsontext.Encoder, v T) error {
		bi := bigInt(v)
		if bi == nil {
			return errors.ErrUnsupported // nothing written, so json falls back to the method
		}
		var buf [448]byte
		return enc.WriteValue(appendQuotedScaledDec(buf[:0], bi, precision))
	})
}

// parseInt adapts sdkmath.NewIntFromString, which reports failure as a bool, to an error.
func parseInt(s string) (sdkmath.Int, error) {
	v, ok := sdkmath.NewIntFromString(s)
	if !ok {
		return sdkmath.Int{}, fmt.Errorf("invalid integer or out of %d-bit range: %q", sdkmath.MaxBitLen, s)
	}
	return v, nil
}

// stringNumber decodes a JSON string with the owning package's exported parser. null and every
// other JSON kind fall through to the type's own UnmarshalJSON, so their behavior is not restated
// here. A failed string parse leaves dst unchanged. Fallback methods and the surrounding decode
// may still mutate their targets before an error; callers must discard failed decodes.
func stringNumber[T any](parse func(string) (T, error)) *json.Unmarshalers {
	return json.UnmarshalFromFunc(func(dec *jsontext.Decoder, dst *T) error {
		if dec.PeekKind() != jsontext.KindString {
			return errors.ErrUnsupported // nothing consumed, so json falls back to the method
		}
		tok, err := dec.ReadToken()
		if err != nil {
			return err
		}
		v, err := parse(tok.String())
		if err != nil {
			return err
		}
		*dst = v
		return nil
	})
}
