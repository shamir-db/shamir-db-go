// Package value has the values of a database that Go has no type for.
//
//	RecordID    the id of a record; ParseRecordID reads its text again
//	Decimal     a decimal with all of its digits; ParseDecimal makes one of a text
//	Object      an object whose members have an order, where a map[string]any has none
//	List        a list; query.List makes one of a slice of any type
package value

import (
	"errors"
	"time"

	"github.com/shamir-db/shamir-db-go/internal/ids"
)

// Decimal is a decimal with all of its digits, "19.90". ParseDecimal checks a text that comes
// from outside. The server has no decimals: it stores the text, and compares it as a text. A
// field of this type in a struct reads it again.
type Decimal string

// List is a list whose items may have different types.
type List []any

// Object is an object whose members have an order: the form of a request, and of its
// parts. A record that is given to package query may be one: then it is a map of field
// names like map[string]any, and always data, whatever its names are.
type Object []Member

// Member is one member of an Object.
type Member struct {
	Name  string
	Value any
}

// RecordID is the id of a record, which the server gives when the record is inserted. It can be
// compared with == and be the key of a map; the zero value is none. String gives the text that
// the server and the other clients write.
type RecordID [16]byte

// What ParseDecimal and ParseRecordID refuse.
var (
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
