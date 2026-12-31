// Package value has the values of a database that Go has no type for.
//
//	RecordID    the id of a record; ParseRecordID reads its text again
//	Decimal     a decimal with all of its digits; ParseDecimal makes one of a text
//	Object      an object whose members have an order, where a map[string]any has none
//	List        a list; query.List makes one of a slice of any type
//
// A program needs no more than these. The other types, and the functions with Wire in their
// names, are the way of values to the bytes of the protocol and back. They are here for the
// packages of this module, and may change with the protocol.
package value

import (
	"errors"
	"fmt"
	"time"

	"github.com/shamir-db/shamir-db-go/internal/ids"
)

// Decimal is a decimal with all of its digits, "19.90". ParseDecimal checks a text that comes
// from outside. The server has no decimals: it stores the text, and compares it as a text. A
// field of this type in a struct reads it again.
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

// List is a list whose items may have different types.
type List []any

// Set is an unordered database set. It is encoded as an array; use the schema
// returned by SchemaOf with FromWireWithSchema to retain its type on decode.
type Set []any

// Object is an object whose members have an order: the form of a request, and of its
// parts. A record that is given to package query may be one: then it is a map of field
// names like map[string]any, and always data, whatever its names are.
type Object []Member

// Member is one member of an Object.
type Member struct {
	Name  string
	Value any
}

// Reflected is a field name that a document of a reply holds as a value, because a
// function has read the names of a record. Scope is the place of the repository in the
// scope table of the request, Field the id of the name there.
type Reflected struct {
	Scope uint64
	Field FieldID
}

// Computed is a value that the server computes for each record that it writes, as its
// encoded expression.
type Computed []byte

// FieldID is a repository field identifier. Zero is not a valid field id.
type FieldID uint64

// FieldMap is a map keyed by numeric repository field identifiers.
type FieldMap map[FieldID]any

// RecordID is the id of a record, which the server gives when the record is inserted. It can be
// compared with == and be the key of a map; the zero value is none. String gives the text that
// the server and the other clients write.
type RecordID [16]byte

// What the functions of this package refuse.
var (
	// ErrUnsupportedValue: the protocol has no form for a value of this type, or none that is
	// exact.
	ErrUnsupportedValue = errors.New("value: unsupported or inexact value")
	// ErrInvalidDecimal: the text is no decimal, see ParseDecimal.
	ErrInvalidDecimal = errors.New("value: invalid exact decimal")
	// ErrInvalidRecordID: the text is not one that RecordID.String writes.
	ErrInvalidRecordID = errors.New("value: invalid canonical record id")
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

// NewRecordID makes an id that nobody else has, for what a program names itself: the
// RequestID of an operation on an index. A record gets its id from the server.
func NewRecordID() RecordID { return ids.NewRecord(time.Now()) }

// ParseRecordID strictly parses canonical base58btc text for a 16-byte ID.
func ParseRecordID(text string) (RecordID, error) {
	id, ok := ids.ParseRecord(text)
	if !ok {
		return RecordID{}, ErrInvalidRecordID
	}
	return id, nil
}

// String returns the canonical base58btc representation of the record id.
func (id RecordID) String() string { return ids.FormatRecord(id) }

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
