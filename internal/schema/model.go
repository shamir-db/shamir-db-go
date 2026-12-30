// Package schema holds the tables of the numeric wire: every type, the number of
// each member and variant, and how it is written. The numeric codec and the named
// requests read the same tables.
//
// data/tables.txt is generated (see gen) from the wire dictionary of the server
// and from data/corrections.txt, which says with a reason where the codec does
// something else. One line is one type or one variant:
//
//	struct NAME [FLAGS] | NUMBER NAME TYPE [FACTS] | ...
//	newtype NAME [FLAGS] | 0 NAME TYPE
//	enum NAME [FORM] [FLAGS]
//	- NUMBER NAME unit|newtype|struct [FLAGS] | NUMBER NAME TYPE [FACTS] | ...
//	envelope NAME ROLE | TYPE | ...
//	rule NAME
//
// Forms: `tag=`, `content=` and `untagged` say how a named request tells the
// variants apart. On the wire a variant is its number, or a map of the number and
// the payload; `pair` is the map {0: number, 1: payload}, `inline` the map
// {0: number, members...}.
//
// Flags: `bare`, a variant without members is never a map with nil. `strict`, an
// unknown member is refused in a reply too. `lenient`, it is tolerated wherever the
// type stands. `check`, code compares the members after the table has read them.
// `rule`, code reads the type; a table beside it only gives the numbers.
//
// Facts, joined by `;`: `default`, `default=NAME`, `value=JSON`, what a left-out
// member stands for: the zero of its type, what a function of the server gives, or this
// value of the wire, with the numbers of members as keys; `skip=NAME`, the value that is
// never written; `optional`, the member may be missing on the wire; `required`, it may
// not, although it has a default; `nonnil`, it is left out and never nil. The type
// `tombstone` is a retired member.
package schema

//go:generate go run ./gen

import "github.com/shamir-db/shamir-db-go/internal/msgpack"

// Kind says what a type is.
type Kind uint8

// The kinds of a type.
const (
	// KindRule is a type that code describes, not a table.
	KindRule Kind = iota
	KindStruct
	// KindNewtype is written as its one member.
	KindNewtype
	KindEnum
	// KindEnvelope is an array that begins with its role.
	KindEnvelope
)

// Type is one type of the wire.
type Type struct {
	Name string
	// Index is the position of the type in the tables.
	Index int
	Kind  Kind
	Flags Flags
	// Members are those of a struct; a newtype has one.
	Members Members
	// Form and variants belong to an enum.
	Form     Form
	variants []*Variant
	byNumber []*Variant
	byName   map[string]*Variant
	// Role and Items belong to an envelope.
	Role  uint64
	Items []*Ref
}

// Flags are the flags of a type or a variant, see the package comment.
type Flags struct {
	Bare, Strict, Lenient, Check, Rule bool
}

// Form says how the variants of an enum are told apart.
type Form struct {
	// Tag is the member that names the variant in a named request, Content the
	// member that holds its payload.
	Tag, Content string
	// Untagged: the members tell the variant.
	Untagged bool
	// Pair and Inline are forms of the wire.
	Pair, Inline bool
}

// Shape says what a variant carries.
type Shape uint8

// The shapes of a variant.
const (
	ShapeUnit Shape = iota
	ShapeNewtype
	ShapeStruct
)

// Variant is one variant of an enum.
type Variant struct {
	Number  uint64
	Name    string
	Shape   Shape
	Flags   Flags
	Members Members
}

// Member is one member of a struct or of a variant.
type Member struct {
	Number uint64
	Name   string
	Type   *Ref
	// Default is what a left-out member stands for, as a value of the wire; nil: a named
	// request has to give it, unless its type is an option.
	Default *Default
	// Optional: the wire may lack the member.
	Optional bool
	// NonNil: the member is left out and never nil.
	NonNil bool
	// Retired: the number was used once and is refused.
	Retired bool
	skip    skip
}

// Default is the value of a left-out member. Nobody may change it.
type Default struct {
	Value any
}

type skip uint8

const (
	skipNothing skip = iota
	skipNil
	skipFalse
	skipEmptyList
	skipEmptyMap
	// skipDefault is the predicate of an enum: `Pagination::is_none`.
	skipDefault
)

// Skipped reports whether the codec leaves the member out when it has this value.
func (member *Member) Skipped(value any) bool {
	switch member.skip {
	case skipNil:
		return value == nil
	case skipFalse:
		flag, ok := value.(bool)
		return ok && !flag
	case skipEmptyList:
		items, ok := value.([]any)
		return ok && len(items) == 0
	case skipEmptyMap:
		entries, ok := value.(msgpack.Map)
		return ok && len(entries) == 0
	case skipDefault:
		number, ok := value.(uint64)
		return ok && number == member.Default.Value
	default:
		return false
	}
}

// AlwaysWritten reports whether the codec writes the member whatever its value is.
func (member *Member) AlwaysWritten() bool { return member.skip == skipNothing }

// Members are the members of a struct or of a variant.
type Members struct {
	list     []*Member
	byNumber []*Member
}

// All are the members that are in use, by their numbers.
func (members Members) All() []*Member { return members.list }

// At finds a member by its number, a retired one too.
func (members Members) At(number uint64) *Member {
	if number < uint64(len(members.byNumber)) {
		return members.byNumber[number]
	}
	return nil
}

// Named finds a member that is in use.
func (members Members) Named(name string) *Member {
	for _, member := range members.list {
		if member.Name == name {
			return member
		}
	}
	return nil
}

// Variants are the variants of an enum, by their numbers.
func (typ *Type) Variants() []*Variant { return typ.variants }

// VariantAt finds a variant by its number.
func (typ *Type) VariantAt(number uint64) *Variant {
	if number < uint64(len(typ.byNumber)) {
		return typ.byNumber[number]
	}
	return nil
}

// Variant finds a variant by its name.
func (typ *Type) Variant(name string) *Variant { return typ.byName[name] }
