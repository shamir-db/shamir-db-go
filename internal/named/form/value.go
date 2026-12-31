package form

import (
	"encoding/json"
	"fmt"
	"math"
	"math/big"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"github.com/shamir-db/shamir-db-go/internal/named/tree"
	"github.com/shamir-db/shamir-db-go/value"
)

// Kind says what stands behind an Expression.
type Kind uint8

// The kinds of an expression. The zero value is none: a variable that nobody has set.
const (
	// Computed is worked out by the server.
	Computed Kind = iota + 1
	// Constant is a value of the caller.
	Constant
	// Field is a field of the record around.
	Field
)

// Expression is a Go value of a public package that stands for an expression. Nothing
// else is one, whatever a map of the caller looks like.
type Expression interface {
	Expression() (Part, Kind)
}

// Place says what may stand where a value is given.
type Place uint8

// The places of a value.
const (
	// Operand is compared, given to a function or bound: there are no maps.
	Operand Place = iota
	// Stored is written into a record, where expressions may stand among the data.
	Stored
	// Data is data only.
	Data
)

// maxDepth ends the walk into a value that contains itself. What the server takes is
// less and is checked later.
const maxDepth = 256

// Value copies a Go value into a tree, as the package comment of query lists them.
func Value(given any, place Place) Part {
	node, err := (&Walk{place: place}).Value(given, 0)
	if err != nil {
		return Part{Err: err}
	}
	return Part{Tree: node}
}

// Others writes a value of a type that Value has no case for. isKnown is false when it has none
// either.
type Others func(w *Walk, given any, depth int) (node any, isKnown bool, err error)

// Walk copies Go values into trees and counts what it has made: a few pointers to the same value
// may stand for more values, and more bytes, than any request has.
type Walk struct {
	place       Place
	others      Others
	made, bytes int
}

// WalkRecords begins a walk through the values of records that are written.
func WalkRecords(others Others) *Walk { return &Walk{place: Stored, others: others} }

// Enter refuses a value that is nested too deep.
func (w *Walk) Enter(depth int) error {
	if depth > maxDepth {
		return errTooDeep
	}
	return nil
}

// Count counts the items of a list, or the values of an object.
func (w *Walk) Count(items int) error {
	if w.made += items; w.made > tree.MaxValues {
		return errTooMany
	}
	return nil
}

// Weigh adds up the bytes that are about to be copied.
func (w *Walk) Weigh(bytes int) error {
	if w.bytes += bytes; w.bytes > tree.MaxBytes {
		return errTooLarge
	}
	return nil
}

// countMade counts what stands in a tree already. Nobody looks deeper than maxDepth.
func (w *Walk) countMade(node any, depth int) error {
	if depth > maxDepth {
		return nil
	}
	switch node := node.(type) {
	case []any:
		if err := w.Count(len(node)); err != nil {
			return err
		}
		for _, item := range node {
			if err := w.countMade(item, depth+1); err != nil {
				return err
			}
		}
	case value.Object:
		if err := w.Count(len(node)); err != nil {
			return err
		}
		for _, member := range node {
			if err := w.countMade(member.Value, depth+1); err != nil {
				return err
			}
		}
	}
	return nil
}

// Bounded refuses a part with more values than a request has. One that has the same part inside
// twice, and so on, takes little memory, and whoever walks through it would not come to an end.
func Bounded(part Part) Part {
	if part.Err == nil {
		if err := new(Walk).countMade(part.Tree, 0); err != nil {
			return Part{Err: err}
		}
	}
	return part
}

// IdentityName is the name under which replies carry the record id.
const IdentityName = "_id"

// serverWords begin the expressions of the server. It refuses a new record that has a field
// of such a name, however deep, and its error does not say why.
var serverWords = []string{"$ref", "$query", "$fn", "$expr", "$cond", "$param", "$event"}

// CheckWords looks for such a field in the data of a new record, not in its expressions.
func CheckWords(node any) error {
	switch node := node.(type) {
	case []any:
		for i, item := range node {
			if err := CheckWords(item); err != nil {
				return In(err, Item("item", i))
			}
		}
	case value.Object:
		data, isMarked := Single(node, "$map")
		if isMarked {
			node, _ = data.(value.Object)
		}
		if !isMarked && len(node) > 0 && isExpression(node) {
			return nil
		}
		at := slices.IndexFunc(node, func(field value.Member) bool { return slices.Contains(serverWords, field.Name) })
		if at >= 0 {
			return In(Refuse("the server takes no new record with a field of this name, which is a word of its expressions"), tree.Quote(node[at].Name))
		}
		for _, field := range node {
			if err := CheckWords(field.Value); err != nil {
				return In(err, tree.Quote(field.Name))
			}
		}
	}
	return nil
}

// Values does the same for the arguments of a call; what names one of them in a mistake.
func Values(given []any, what string) ([]any, error) {
	nodes := make([]any, len(given))
	w := &Walk{place: Operand}
	for i, item := range given {
		node, err := w.Value(item, 0)
		if err != nil {
			return nil, In(err, Item(what, i))
		}
		nodes[i] = node
	}
	return nodes, nil
}

// Item names one of several in a step of a mistake: `argument 0`.
func Item(what string, index int) string { return what + " " + strconv.Itoa(index) }

// Value copies a value that stands at this depth.
func (w *Walk) Value(given any, depth int) (any, error) {
	if err := w.Enter(depth); err != nil {
		return nil, err
	}
	switch given := given.(type) {
	case nil:
		return nil, nil
	case bool:
		return given, nil
	case int:
		return int64(given), nil
	case int8:
		return int64(given), nil
	case int16:
		return int64(given), nil
	case int32:
		return int64(given), nil
	case int64:
		return given, nil
	case uint:
		return uint64(given), nil
	case uint8:
		return uint64(given), nil
	case uint16:
		return uint64(given), nil
	case uint32:
		return uint64(given), nil
	case uint64:
		return given, nil
	case float32:
		return finite(float64(given))
	case float64:
		return finite(given)
	case json.Number:
		return parsed(given)
	case string:
		return given, Text(given)
	case []byte:
		if err := w.Weigh(len(given)); err != nil {
			return nil, err
		}
		return append([]byte{}, given...), nil
	case big.Int:
		return integer(&given), nil
	case *big.Int:
		if given == nil {
			return nil, Refuse("a nil *big.Int is no number")
		}
		return integer(given), nil
	case value.Decimal:
		return decimal(given)
	case value.RecordID:
		return given, nil
	case []any:
		return listOf(w, given, depth)
	case value.List:
		return listOf(w, given, depth)
	case []string:
		return listOf(w, given, depth)
	case []int:
		return listOf(w, given, depth)
	case []int64:
		return listOf(w, given, depth)
	case []float32:
		return listOf(w, given, depth)
	case []float64:
		return listOf(w, given, depth)
	case []bool:
		return listOf(w, given, depth)
	case []map[string]any:
		return listOf(w, given, depth)
	case tree.SetValue:
		return nil, ErrNoSet
	case map[string]any:
		if w.place == Operand {
			return nil, errNoMap
		}
		return w.members(SortedMembers(given), depth)
	case value.Object:
		if w.place == Operand {
			return nil, errNoMap
		}
		return w.members(slices.Clone(given), depth)
	}
	if w.others != nil {
		// Before the expressions: a struct may have the method of one that is embedded.
		if node, isKnown, err := w.others(w, given, depth); isKnown {
			return node, err
		}
	}
	if expression, isExpression := given.(Expression); isExpression {
		return w.expression(expression)
	}
	return nil, unknown(given)
}

// ErrNoSet refuses the internal explicit-set marker from request JSON.
var ErrNoSet = Refuse("a request carries no sets: give a list")

var (
	errNoMap   = Refuse("a map is no value here: only a record that is written holds maps")
	errTooMany = Refuse("a request holds at most %d values", tree.MaxValues)
	// The text of the request, or its frame, takes more than the bytes themselves.
	errTooLarge = Refuse("a request takes at most %d bytes", tree.MaxBytes)
	errTooDeep  = &Mistake{Reason: fmt.Sprintf("values are nested deeper than %d levels", maxDepth), isEndless: true}
)

// SortedMembers gives the entries of a map in the order of their names.
func SortedMembers(given map[string]any) value.Object {
	members := make(value.Object, 0, len(given))
	for name, inner := range given {
		members = append(members, value.Member{Name: name, Value: inner})
	}
	slices.SortFunc(members, ByName)
	return members
}

// ByName is the order of the members of a map.
func ByName(a, b value.Member) int { return strings.Compare(a.Name, b.Name) }

// unknown refuses a Go type and says what to do with one that is close.
func unknown(given any) error {
	hint := ""
	switch typ := reflect.TypeOf(given); {
	case typ.ConvertibleTo(reflect.TypeFor[value.Object]()):
		hint = ": convert it to value.Object"
	case typ.Kind() == reflect.Slice || typ.Kind() == reflect.Array:
		hint = ": make a list of it with query.List"
	case typ.Kind() == reflect.Map:
		hint = ": convert it to map[string]any"
	}
	return Refuse("a value of the Go type %T has no form in a request%s", given, hint)
}

func listOf[T any](w *Walk, given []T, depth int) (any, error) {
	if err := w.Count(len(given)); err != nil {
		return nil, err
	}
	items := make([]any, len(given))
	for i, item := range given {
		node, err := w.Value(item, depth+1)
		if err != nil {
			return nil, In(err, Item("item", i))
		}
		items[i] = node
	}
	return items, nil
}

// members converts a map in place; the slice belongs to this package already.
func (w *Walk) members(members value.Object, depth int) (any, error) {
	if err := w.Fill(members, depth); err != nil {
		return nil, err
	}
	return tree.UserMap(members), nil
}

// Fill puts trees in the place of the values of an object at this depth.
func (w *Walk) Fill(members value.Object, depth int) error {
	if err := w.Count(len(members)); err != nil {
		return err
	}
	for i, member := range members {
		node, err := w.Value(member.Value, depth+1)
		if err != nil {
			return In(err, tree.Quote(member.Name))
		}
		members[i].Value = node
	}
	return nil
}

func (w *Walk) expression(given Expression) (any, error) {
	if IsNil(given) {
		return nil, Refuse("a nil %T is no value", given)
	}
	part, kind := given.Expression()
	switch {
	case part.Err != nil:
		return nil, part.Err
	case kind == 0:
		return nil, Refuse("the expression is empty: a variable of the Go type %T was never set", given)
	case kind != Constant && w.place == Data:
		return nil, Refuse("only data may stand here, not an expression")
	}
	if err := w.countMade(part.Tree, 0); err != nil {
		return nil, err
	}
	if kind != Constant && w.place == Stored && copiesField(part.Tree, false, 0) {
		return nil, Refuse("a record that is written cannot copy a field: only the arguments of Fn read fields, and they read the new values, not the stored record. Read that record first and take the old value from its Result")
	}
	return part.Tree, nil
}

// copiesField reports whether an expression reads a field elsewhere than as an argument of
// a function, the only place where the server allows it in a record that is written.
func copiesField(node any, isArgument bool, depth int) bool {
	if depth > maxDepth {
		return false
	}
	if _, isField := Single(node, "$ref"); isField {
		return !isArgument
	}
	call, isCall := Single(node, "$fn")
	if isCall {
		node = call
	}
	inside := func(inner any, isArgument bool) bool { return copiesField(inner, isArgument, depth+1) }
	switch node := node.(type) {
	case []any:
		return slices.ContainsFunc(node, func(item any) bool { return inside(item, false) })
	case value.Object:
		return slices.ContainsFunc(node, func(member value.Member) bool {
			if args, isList := member.Value.([]any); isList && isCall && member.Name == "args" {
				return slices.ContainsFunc(args, func(arg any) bool { return inside(arg, true) })
			}
			return inside(member.Value, false)
		})
	}
	return false
}

// Fields finds the fields of the record around that an operand reads, by itself or in the
// condition of a choice. found gets the address of each, as FieldPath.Target gives it.
func Fields(node any, found func(target any)) { fields(node, found, 0) }

func fields(node any, found func(target any), depth int) {
	if depth > maxDepth {
		return
	}
	switch node := node.(type) {
	case []any:
		for _, item := range node {
			fields(item, found, depth+1)
		}
	case value.Object:
		for _, member := range node {
			if member.Name == "$ref" || member.Name == "field" {
				found(member.Value)
				continue
			}
			fields(member.Value, found, depth+1)
		}
	}
}

// Comparable refuses what the server compares in another way than anybody would think.
// ordered says that the values are not only equal or not.
func Comparable(node any, ordered bool) error {
	switch node := node.(type) {
	case []any:
		return Refuse("a list is equal to nothing on the server: ask with In, ContainsAny or ContainsAll for its items")
	case value.Decimal:
		if ordered {
			return Refuse(`a decimal has no order here, because it is stored and compared as text, where "9.5" comes after "10": keep such numbers as integers of a smaller unit, or compare with a float64 if the field holds numbers`)
		}
	case uint64, *big.Int:
		if ordered && isWide(node) {
			return Refuse("an integer outside of int64 has no order here, because it is compared as text and finds no smaller number: compare with an int64 or a float64")
		}
	}
	return nil
}

// Numeric refuses what the server cannot calculate with, although it is a number here: it
// would give no result at all.
func Numeric(node any) error {
	switch node := node.(type) {
	case value.Decimal:
		return Refuse("a decimal is a text for the server, which cannot calculate with it: give an integer or a float64")
	case uint64, *big.Int:
		if isWide(node) {
			return Refuse("an integer outside of int64 is a text for the server, which cannot calculate with it: give a float64")
		}
	}
	return nil
}

// isWide reports whether an integer is outside of int64. A filter has no literal for such
// a one, and its text stands for it.
func isWide(number any) bool {
	small, isUnsigned := number.(uint64)
	return !isUnsigned || small > math.MaxInt64
}

// integer gives an integer the type of the smallest size that holds it.
func integer(number *big.Int) any {
	switch {
	case number.IsInt64():
		return number.Int64()
	case number.IsUint64():
		return number.Uint64()
	}
	return new(big.Int).Set(number)
}

func finite(number float64) (any, error) {
	if math.IsNaN(number) || math.IsInf(number, 0) {
		return nil, Refuse("NaN and the infinities have no form in a request")
	}
	return number, nil
}

// parsed takes a number that package json has read: one without a fraction or an exponent
// is an integer, any other a float.
func parsed(given json.Number) (any, error) {
	text := given.String()
	if !json.Valid([]byte(text)) {
		return nil, Refuse("the text of the json.Number is no number of JSON")
	}
	if whole, isInteger := new(big.Int).SetString(text, 10); isInteger {
		return integer(whole), nil
	}
	number, err := strconv.ParseFloat(text, 64)
	if err != nil {
		return nil, Refuse("the json.Number does not fit into 64 bits")
	}
	return number, nil
}

// decimal takes the decimals that a request can carry: no exponent, no `+`.
func decimal(given value.Decimal) (any, error) {
	if _, err := tree.Look(given, nil); err != nil {
		return nil, Refuse("the text of the decimal is no plain number: it has digits and a fraction behind a point, no exponent and no `+`")
	}
	return given, nil
}

// Number is a float in a place whose type is a float: there a whole number is written
// plainly, as the other clients do.
func Number(given float32) (any, error) {
	number := float64(given)
	if _, err := finite(number); err != nil {
		return nil, err
	}
	// The shortest text of the 32 bits, `0.1`, gives the same bits back; the exact value
	// is long.
	short, err := strconv.ParseFloat(strconv.FormatFloat(number, 'g', -1, 32), 64)
	if err == nil && float32(short) == given {
		number = short
	}
	isWhole := number == math.Trunc(number) && math.Abs(number) < 1<<53
	if isMinusZero := number == 0 && math.Signbit(number); isWhole && !isMinusZero {
		return int64(number), nil
	}
	return number, nil
}
