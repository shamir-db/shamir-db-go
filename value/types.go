// Package value defines exact public database values and their wire conversion.
package value

import (
	"errors"
	"fmt"
	"math/big"
)

// Decimal is an exact base-10 value represented by its validated lexical form.
// It crosses the current MessagePack value boundary as a string, like the Rust
// Decimal value serializer. Use WireSchema to retain its type across decoding.
type Decimal string

// WireKind identifies the exact public value shape described by a WireSchema.
type WireKind string

const (
	// WireNull describes a nil QueryValue.
	WireNull WireKind = "null"
	// WireBool describes a bool QueryValue.
	WireBool WireKind = "bool"
	// WireInt64 describes an int64 QueryValue.
	WireInt64 WireKind = "int64"
	// WireUint64 describes a uint64 QueryValue.
	WireUint64 WireKind = "uint64"
	// WireFloat32 describes a float32 QueryValue.
	WireFloat32 WireKind = "float32"
	// WireFloat64 describes a float64 QueryValue.
	WireFloat64 WireKind = "float64"
	// WireString describes a string QueryValue.
	WireString WireKind = "string"
	// WireBytes describes a []byte QueryValue.
	WireBytes WireKind = "bytes"
	// WireDecimal describes a Decimal QueryValue.
	WireDecimal WireKind = "decimal"
	// WireBigInt describes a big.Int value QueryValue.
	WireBigInt WireKind = "big-int"
	// WireBigIntPointer describes a *big.Int QueryValue.
	WireBigIntPointer WireKind = "big-int-pointer"
	// WireRecordID describes a RecordID QueryValue.
	WireRecordID WireKind = "record-id"
	// WireList describes a List QueryValue.
	WireList WireKind = "list"
	// WireSet describes a Set QueryValue.
	WireSet WireKind = "set"
	// WireArray describes a []any QueryValue.
	WireArray WireKind = "array"
	// WireStringMap describes a map[string]any QueryValue.
	WireStringMap WireKind = "string-map"
	// WireFieldMap describes a FieldMap QueryValue.
	WireFieldMap WireKind = "field-map"
	// WireFieldIDMap describes a map[FieldID]any QueryValue.
	WireFieldIDMap WireKind = "field-id-map"
	// WireMessagePackMap describes a msgpack.Map QueryValue.
	WireMessagePackMap WireKind = "messagepack-map"
)

// WireSchema describes the original Go value shape needed to reconstruct a
// QueryValue from its untagged MessagePack representation. Elements are ordered
// child schemas for list, set, and array kinds. Entries are key/value schemas
// for map kinds. Schemas can be obtained with SchemaOf or assembled explicitly.
type WireSchema struct {
	Kind     WireKind
	Elements []WireSchema
	Entries  []WireSchemaEntry
}

// WireSchemaEntry describes one map key and its corresponding value schema.
type WireSchemaEntry struct {
	Key   any
	Value WireSchema
}

// List is an ordered database list.
type List []any

// Set is an unordered database set. It is encoded as an array; use the schema
// returned by SchemaOf with FromWireWithSchema to retain its type on decode.
type Set []any

// FieldID is a repository field identifier. Zero is not a valid field id.
type FieldID uint64

// FieldMap is a map keyed by numeric repository field identifiers.
type FieldMap map[FieldID]any

// RecordID is the fixed 16-byte database record identifier.
type RecordID [16]byte

var (
	ErrUnsupportedValue = errors.New("value: unsupported or inexact value")
	ErrInvalidDecimal   = errors.New("value: invalid exact decimal")
	ErrInvalidRecordID  = errors.New("value: invalid canonical record id")
)

// ParseDecimal validates and retains an exact decimal's spelling. It accepts
// decimal digits, an optional sign, fraction, and base-10 exponent; no binary
// floating point conversion is performed.
func ParseDecimal(text string) (Decimal, error) {
	if !validDecimal(text) {
		return "", ErrInvalidDecimal
	}
	return Decimal(text), nil
}

// ParseRecordID strictly parses canonical base58btc text for a 16-byte ID.
func ParseRecordID(text string) (RecordID, error) {
	var id RecordID
	if len(text) < 16 || len(text) > 22 {
		return id, ErrInvalidRecordID
	}
	leading := 0
	for leading < len(text) && text[leading] == '1' {
		leading++
	}
	value := new(big.Int)
	for i := 0; i < len(text); i++ {
		digit := base58Index(text[i])
		if digit < 0 {
			return id, ErrInvalidRecordID
		}
		value.Mul(value, base58Radix)
		value.Add(value, big.NewInt(int64(digit)))
	}
	decoded := value.Bytes()
	width := leading + len(decoded)
	if width != len(id) {
		return id, ErrInvalidRecordID
	}
	copy(id[leading:], decoded)
	if id.String() != text {
		return RecordID{}, ErrInvalidRecordID
	}
	return id, nil
}

// String returns the canonical base58btc representation of the record id.
func (id RecordID) String() string {
	leading := 0
	for leading < len(id) && id[leading] == 0 {
		leading++
	}
	value := new(big.Int).SetBytes(id[:])
	encoded := make([]byte, 0, 22)
	for value.Sign() > 0 {
		quotient, remainder := new(big.Int), new(big.Int)
		quotient.QuoRem(value, base58Radix, remainder)
		encoded = append(encoded, base58Alphabet[remainder.Int64()])
		value = quotient
	}
	for i := 0; i < leading; i++ {
		encoded = append(encoded, '1')
	}
	for left, right := 0, len(encoded)-1; left < right; left, right = left+1, right-1 {
		encoded[left], encoded[right] = encoded[right], encoded[left]
	}
	return string(encoded)
}

var (
	base58Alphabet = "123456789ABCDEFGHJKLMNPQRSTUVWXYZabcdefghijkmnopqrstuvwxyz"
	base58Radix    = big.NewInt(58)
)

func base58Index(char byte) int {
	for i := 0; i < len(base58Alphabet); i++ {
		if base58Alphabet[i] == char {
			return i
		}
	}
	return -1
}

func validDecimal(text string) bool {
	if text == "" {
		return false
	}
	index := 0
	if text[index] == '+' || text[index] == '-' {
		index++
		if index == len(text) {
			return false
		}
	}
	digits := 0
	for index < len(text) && text[index] >= '0' && text[index] <= '9' {
		index++
		digits++
	}
	if index < len(text) && text[index] == '.' {
		index++
		for index < len(text) && text[index] >= '0' && text[index] <= '9' {
			index++
			digits++
		}
	}
	if digits == 0 {
		return false
	}
	if index < len(text) && (text[index] == 'e' || text[index] == 'E') {
		index++
		if index < len(text) && (text[index] == '+' || text[index] == '-') {
			index++
		}
		exponentStart := index
		for index < len(text) && text[index] >= '0' && text[index] <= '9' {
			index++
		}
		if exponentStart == index {
			return false
		}
	}
	return index == len(text)
}

func unsupported(v any) error {
	return fmt.Errorf("%w: %T", ErrUnsupportedValue, v)
}
