// Package tree reads the input of a named request: strict JSON text, or a tree of Go
// values that was never text.
//
// Both give the same tree, so one walk serves them: nil, bool, int64, float64, string,
// []any and value.Object. The text writes a value that JSON cannot hold as a tag,
// {"$u64": "18446744073709551615"}, a Go tree holds the value itself: uint64, big.Int,
// value.Decimal, []byte, value.Set, map[string]any. Look makes one View of both.
package tree

import (
	"strconv"
	"unicode/utf8"
)

// Kind is the class of a refusal.
type Kind uint8

// The classes of a refusal.
const (
	// KindJSON: the text is not JSON.
	KindJSON Kind = iota + 1
	// KindLimit: the request is larger, deeper or fuller than it may be.
	KindLimit
	// KindShape: a member, a type or a reference is not what stands in this place.
	KindShape
	// KindName: a field name or a repository has no id.
	KindName
	// KindInternal: the tables of this module contradict themselves.
	KindInternal
)

// Error says why a named request is refused, and where.
type Error struct {
	Kind Kind
	// Path is the place: `$.batch.queries.a.where.field[0]`.
	Path string
	// Message shows names of the caller, at most 64 characters of each, and never a value.
	Message string
}

func (e *Error) Error() string { return "named: " + e.Path + ": " + e.Message }

// maxShown is the longest part of a name or a text that a refusal shows.
const maxShown = 64

// Clip cuts a name to what a refusal shows of it.
func Clip(text string) string {
	end := 0
	for range maxShown {
		_, size := utf8.DecodeRuneInString(text[end:])
		end += size
	}
	if end == len(text) {
		return text
	}
	return text[:end] + "..."
}

// Quote gives a name of the caller for a refusal. A value is not shown: it may be a secret.
func Quote(text string) string { return strconv.Quote(Clip(text)) }
