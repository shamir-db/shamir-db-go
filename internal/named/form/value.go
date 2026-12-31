package form

import (
	"encoding"
	"encoding/json"
	"math"
	"math/big"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/shamir-db/shamir-db-go/internal/ids/layout"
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
	node, err := place.value(given, 0)
	if err != nil {
		return Part{Err: err}
	}
	return Part{Tree: node}
}

// IdentityName is the name under which replies carry the record id.
const IdentityName = "_id"

// Use says what becomes of a record.
type Use uint8

// The uses of a record.
const (
	// Inserted: it is a new record.
	Inserted Use = iota
	// Changed: its fields are set in a record, or in the one that an upsert adds.
	Changed
	// Key: its fields find a record.
	Key
)

const ownID = "the record id is given by the server and cannot be written or used as a key"

// Record makes the tree of a whole record, or of an expression that gives one. given may be a
// pointer to it. The record id is no field: the server would store one of this name beside the
// id, and find no record by it. A struct may have a field for the id, as Decode fills it: the
// changes leave it out, and everywhere else it has to be empty.
func Record(given any, use Use) Part {
	node, err := record(reflect.ValueOf(given), use)
	if err != nil {
		return Part{Err: err}
	}
	return Part{Tree: node}
}

func record(v reflect.Value, use Use) (any, error) {
	v = follow(v)
	if !v.IsValid() {
		return nil, Refuse("nil is no record")
	}
	w := wholeOf(v.Type())
	switch {
	case w.err != nil:
		return nil, w.err
	case w.isExpression && use == Inserted:
		return nil, Refuse("an expression is no new record: give a map or a struct, which may have expressions in it")
	case w.id != nil && use != Changed && !v.FieldByIndex(w.id).IsZero():
		return nil, In(Refuse(ownID+": clear the field. Only the changes of an Update and the record of an Upsert may have one that was read, and leave it out"),
			tree.Quote(IdentityName))
	}
	node, err := w.write(v, 0)
	if err != nil {
		return nil, err
	}
	fields, _ := node.(value.Object)
	if data, isMarked := Single(fields, "$map"); isMarked {
		fields, _ = data.(value.Object)
	}
	if slices.ContainsFunc(fields, func(field value.Member) bool { return field.Name == IdentityName }) {
		return nil, In(Refuse(ownID), tree.Quote(IdentityName))
	}
	if use == Inserted {
		err = checkWords(node)
	}
	return node, err
}

// follow goes through pointers and interfaces. Behind nil there is no valid value, and behind a
// pointer to itself neither.
func follow(v reflect.Value) reflect.Value {
	for range maxDepth {
		if v.Kind() != reflect.Pointer && v.Kind() != reflect.Interface {
			return v
		}
		v = v.Elem()
	}
	return reflect.Value{}
}

// NewRecords makes the trees of records that are inserted. given is a slice; each item is a
// record or a slice of records, and a mistake counts the records of all of them.
func NewRecords(given any) ([]any, error) {
	var trees []any
	add := func(v reflect.Value) error {
		node, err := record(v, Inserted)
		if err != nil {
			return In(err, Item("record", len(trees)))
		}
		trees = append(trees, node)
		return nil
	}
	all := reflect.ValueOf(given)
	for i := range all.Len() {
		item := follow(all.Index(i))
		if item.Kind() != reflect.Slice || item.Type() == objectType {
			if err := add(item); err != nil {
				return nil, err
			}
			continue
		}
		for j := range item.Len() {
			if err := add(item.Index(j)); err != nil {
				return nil, err
			}
		}
	}
	return trees, nil
}

// serverWords begin the expressions of the server. It refuses a new record that has a field
// of such a name, however deep, and its error does not say why.
var serverWords = []string{"$ref", "$query", "$fn", "$expr", "$cond", "$param", "$event"}

// checkWords looks for such a field in the data of a record, not in its expressions.
func checkWords(node any) error {
	switch node := node.(type) {
	case []any:
		for i, item := range node {
			if err := checkWords(item); err != nil {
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
			if err := checkWords(field.Value); err != nil {
				return In(err, tree.Quote(field.Name))
			}
		}
	}
	return nil
}

// Values does the same for the arguments of a call; what names one of them in a mistake.
func Values(given []any, what string) ([]any, error) {
	nodes := make([]any, len(given))
	for i, item := range given {
		node, err := Operand.value(item, 0)
		if err != nil {
			return nil, In(err, Item(what, i))
		}
		nodes[i] = node
	}
	return nodes, nil
}

// Item names one of several in a step of a mistake: `argument 0`.
func Item(what string, index int) string { return what + " " + strconv.Itoa(index) }

func (place Place) value(given any, depth int) (any, error) {
	if depth > maxDepth {
		return nil, errTooDeep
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
		return listOf(place, given, depth)
	case value.List:
		return listOf(place, given, depth)
	case []string:
		return listOf(place, given, depth)
	case []int:
		return listOf(place, given, depth)
	case []int64:
		return listOf(place, given, depth)
	case []float32:
		return listOf(place, given, depth)
	case []float64:
		return listOf(place, given, depth)
	case []bool:
		return listOf(place, given, depth)
	case []map[string]any:
		return listOf(place, given, depth)
	case value.Set:
		return nil, errNoSet
	case map[string]any:
		if place == Operand {
			return nil, errNoMap
		}
		return place.members(sortedMembers(given), depth)
	case value.Object:
		if place == Operand {
			return nil, errNoMap
		}
		return place.members(slices.Clone(given), depth)
	case Expression:
		return place.expression(given)
	}
	if place == Stored {
		if p := planOf(reflect.TypeOf(given)); p.isRecord {
			if p.err != nil {
				return nil, p.err
			}
			return p.write(reflect.ValueOf(given), depth)
		}
	}
	return nil, unknown(given)
}

var (
	errNoMap   = Refuse("a map is no value here: only a record that is written holds maps")
	errNoSet   = Refuse("a request carries no sets: give a list")
	errTooDeep = Refuse("values are nested deeper than %d levels", maxDepth)
)

// sortedMembers gives the entries of a map in the order of their names.
func sortedMembers(given map[string]any) value.Object {
	members := make(value.Object, 0, len(given))
	for name, inner := range given {
		members = append(members, value.Member{Name: name, Value: inner})
	}
	slices.SortFunc(members, byName)
	return members
}

func byName(a, b value.Member) int { return strings.Compare(a.Name, b.Name) }

// unknown refuses a Go type and says what to do with one that is close.
func unknown(given any) error {
	hint := ""
	switch reflect.TypeOf(given).Kind() {
	case reflect.Slice, reflect.Array:
		hint = ": make a list of it with query.List"
	case reflect.Map:
		hint = ": convert it to map[string]any"
	}
	return Refuse("a value of the Go type %T has no form in a request%s", given, hint)
}

func listOf[T any](place Place, given []T, depth int) (any, error) {
	items := make([]any, len(given))
	for i, item := range given {
		node, err := place.value(item, depth+1)
		if err != nil {
			return nil, In(err, Item("item", i))
		}
		items[i] = node
	}
	return items, nil
}

// members converts a map in place; the slice belongs to this package already.
func (place Place) members(members value.Object, depth int) (any, error) {
	if err := place.fill(members, depth); err != nil {
		return nil, err
	}
	return tree.UserMap(members), nil
}

func (place Place) fill(members value.Object, depth int) error {
	for i, member := range members {
		node, err := place.value(member.Value, depth+1)
		if err != nil {
			return In(err, tree.Quote(member.Name))
		}
		members[i].Value = node
	}
	return nil
}

func (place Place) expression(given Expression) (any, error) {
	if IsNil(given) {
		return nil, Refuse("a nil %T is no value", given)
	}
	part, kind := given.Expression()
	switch {
	case part.Err != nil:
		return nil, part.Err
	case kind == 0:
		return nil, Refuse("the expression is empty: a variable of the Go type %T was never set", given)
	case kind == Constant:
	case place == Data:
		return nil, Refuse("only data may stand here, not an expression")
	case place == Stored && copiesField(part.Tree, false, 0):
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

// What follows writes the types of a program: structs by their tags, and in their fields every
// type that Decode reads. How a type is written is found out once and kept.

// writer makes the tree of a value of one type.
type writer func(v reflect.Value, depth int) (any, error)

// asInMap writes a value as it would be written in a map[string]any.
func asInMap(v reflect.Value, depth int) (any, error) { return Stored.value(v.Interface(), depth) }

var (
	mapType        = reflect.TypeFor[map[string]any]()
	objectType     = reflect.TypeFor[value.Object]()
	expressionType = reflect.TypeFor[Expression]()
)

// whole is how a type is written as a whole record: a struct always by its tags.
type whole struct {
	write writer
	// id is the place of the field for the record id, nil when there is none.
	id           []int
	isExpression bool
	err          error
}

// wholes has the whole of each type.
var wholes sync.Map

func wholeOf(typ reflect.Type) *whole {
	if known, ok := wholes.Load(typ); ok {
		return known.(*whole)
	}
	w := &whole{write: asInMap}
	switch {
	case typ == mapType, typ == objectType:
	case typ.Implements(expressionType):
		w.isExpression = true
	case typ.Kind() == reflect.Struct:
		var s structure
		s, w.err = planner{}.structure(typ)
		if at := slices.IndexFunc(s.members, func(m member) bool { return m.Name == IdentityName }); at >= 0 {
			w.id = s.members[at].Index
			s.members = slices.Delete(s.members, at, at+1)
		}
		w.write = s.write
	default:
		w.err = Refuse("a %s is no record: give a map[string]any, a value.Object, or a struct whose fields have the tag shamir", typ)
	}
	known, _ := wholes.LoadOrStore(typ, w)
	return known.(*whole)
}

// plan is how the values of a type are written.
type plan struct {
	write writer
	// isRecord: the type is a struct with fields, or pointers, slices and maps lead to one.
	// Such a value may stand in a map of the caller too.
	isRecord bool
	// err says why the type is refused, whatever the value is. Its steps lead into the type.
	err error
}

// plans has the plan of each type.
var plans sync.Map

func planOf(typ reflect.Type) *plan {
	if known, ok := plans.Load(typ); ok {
		return known.(*plan)
	}
	known, _ := plans.LoadOrStore(typ, planner{}.plan(typ))
	return known.(*plan)
}

// planner makes the plan of a type and of all types inside of it. It has the unfinished ones
// too, because a type may contain itself.
type planner map[reflect.Type]*plan

func (made planner) plan(typ reflect.Type) *plan {
	if known, ok := made[typ]; ok {
		return known
	}
	p := &plan{}
	made[typ] = p
	p.write, p.err = made.writer(typ, p)
	return p
}

func (made planner) writer(typ reflect.Type, p *plan) (writer, error) {
	switch typ {
	case reflect.TypeFor[value.RecordID](), reflect.TypeFor[value.Decimal]():
		return asInMap, nil
	case reflect.TypeFor[big.Int]():
		return func(v reflect.Value, _ int) (any, error) {
			return integer(addressable(v).Addr().Interface().(*big.Int)), nil
		}, nil
	case reflect.TypeFor[value.Set]():
		return nil, errNoSet
	case objectType:
		return nil, Refuse("Decode reads no value.Object: give the field a map[string]any or a struct")
	case reflect.TypeFor[json.Number]():
		return nil, Refuse("a json.Number is written as a number, and Decode reads none into it: give the field an integer, a float64 or a value.Decimal")
	}
	switch {
	case typ.Implements(expressionType):
		return nil, Refuse("Decode reads no %s: an expression stands in a field of the type any", typ)
	case layout.ReadsText(typ):
		return textOf(typ)
	}
	switch typ.Kind() {
	case reflect.Bool:
		return func(v reflect.Value, _ int) (any, error) { return v.Bool(), nil }, nil
	case reflect.String:
		return func(v reflect.Value, _ int) (any, error) { return v.String(), Text(v.String()) }, nil
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return func(v reflect.Value, _ int) (any, error) { return v.Int(), nil }, nil
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return func(v reflect.Value, _ int) (any, error) { return v.Uint(), nil }, nil
	case reflect.Float32, reflect.Float64:
		return func(v reflect.Value, _ int) (any, error) { return finite(v.Float()) }, nil
	case reflect.Interface:
		if typ.NumMethod() == 0 {
			return asInMap, nil
		}
	case reflect.Pointer:
		inner := made.plan(typ.Elem())
		p.isRecord = inner.isRecord
		return func(v reflect.Value, depth int) (any, error) {
			switch {
			case v.IsNil():
				return nil, nil
			case depth > maxDepth:
				return nil, errTooDeep
			}
			// A pointer is a level too, because it may lead to itself. The server takes 64.
			return inner.write(v.Elem(), depth+1)
		}, inner.err
	case reflect.Slice, reflect.Array:
		return made.list(typ, p)
	case reflect.Map:
		return made.mapping(typ, p)
	case reflect.Struct:
		p.isRecord = hasFields(typ)
		s, err := made.structure(typ)
		return s.write, err
	}
	return nil, Refuse("Decode reads nothing into a %s, so it is not written", typ)
}

// hasFields tells a struct that may be a record from one that shows nothing of itself.
func hasFields(typ reflect.Type) bool {
	for i := range typ.NumField() {
		if field := typ.Field(i); field.IsExported() || field.Anonymous {
			return true
		}
	}
	return false
}

// addressable gives the value itself, or a copy that has an address.
func addressable(v reflect.Value) reflect.Value {
	if v.CanAddr() {
		return v
	}
	copied := reflect.New(v.Type()).Elem()
	copied.Set(v)
	return copied
}

// textOf writes a type that Decode reads from a text.
func textOf(typ reflect.Type) (writer, error) {
	if !reflect.PointerTo(typ).Implements(reflect.TypeFor[encoding.TextMarshaler]()) {
		return nil, Refuse("a %s is read by its UnmarshalText, and has no MarshalText to be written", typ)
	}
	if typ.Kind() == reflect.Struct {
		switch l := layout.Of(typ); {
		case l.Embedded == nil:
		case l.Embedded.Kind() == reflect.Pointer:
			return nil, Refuse("the struct %s embeds a %s, which may be nil: embed the type itself", typ, l.Embedded)
		case len(l.Fields) > 0:
			return nil, Refuse("the struct %s embeds a %s and is read from a text like that, without its other fields: give it a name in place of embedding it", typ, l.Embedded)
		}
	}
	return func(v reflect.Value, _ int) (any, error) {
		text, err := addressable(v).Addr().Interface().(encoding.TextMarshaler).MarshalText()
		if err != nil {
			// The error may show the value.
			return nil, Refuse("the MarshalText of the %s has failed", typ)
		}
		return string(text), Text(string(text))
	}, nil
}

func (made planner) list(typ reflect.Type, p *plan) (writer, error) {
	isNil := func(v reflect.Value) bool { return v.Kind() == reflect.Slice && v.IsNil() }
	if inner := typ.Elem(); inner.Kind() == reflect.Uint8 && !layout.ReadsText(inner) {
		return func(v reflect.Value, _ int) (any, error) {
			if isNil(v) {
				return nil, nil
			}
			return append([]byte{}, addressable(v).Bytes()...), nil
		}, nil
	}
	inner := made.plan(typ.Elem())
	p.isRecord = inner.isRecord
	return func(v reflect.Value, depth int) (any, error) {
		switch {
		case isNil(v):
			return nil, nil
		case depth > maxDepth:
			return nil, errTooDeep
		}
		items := make([]any, v.Len())
		for i := range items {
			node, err := inner.write(v.Index(i), depth+1)
			if err != nil {
				return nil, In(err, Item("item", i))
			}
			items[i] = node
		}
		return items, nil
	}, inner.err
}

func (made planner) mapping(typ reflect.Type, p *plan) (writer, error) {
	if typ.Key().Kind() != reflect.String {
		return nil, Refuse("the keys of a %s are no texts, and names of fields are", typ)
	}
	inner := made.plan(typ.Elem())
	p.isRecord = inner.isRecord
	return func(v reflect.Value, depth int) (any, error) {
		switch {
		case v.IsNil():
			return nil, nil
		case depth > maxDepth:
			return nil, errTooDeep
		}
		names := v.MapKeys()
		slices.SortFunc(names, func(a, b reflect.Value) int { return strings.Compare(a.String(), b.String()) })
		members := make(value.Object, len(names))
		for i, name := range names {
			node, err := inner.write(v.MapIndex(name), depth+1)
			if err != nil {
				return nil, In(err, tree.Quote(name.String()))
			}
			members[i] = value.Member{Name: name.String(), Value: node}
		}
		return tree.UserMap(members), nil
	}, inner.err
}

// structure is how a struct is written by its tags. Its members have the order of their names,
// as those of a map have.
type structure struct {
	layout  *layout.Layout
	members []member
}

type member struct {
	layout.Field
	plan *plan
	// isZero is nil when no option asks for it.
	isZero func(v reflect.Value) bool
}

func (made planner) structure(typ reflect.Type) (structure, error) {
	s := structure{layout: layout.Of(typ)}
	switch {
	case s.layout.Err != nil:
		return s, s.layout.Err
	case s.layout.Lost:
		return s, Refuse("the struct %s embeds a %s whose value belongs to no field: give it a tag, or `shamir:\"-\"`", typ, s.layout.Embedded)
	}
	for _, field := range s.layout.Fields {
		m := member{Field: field, plan: made.plan(field.Type)}
		if m.plan.err != nil {
			return s, In(m.plan.err, tree.Quote(field.Name))
		}
		if field.NullZero || field.OmitZero {
			m.isZero = zeroOf(field.Type)
		}
		s.members = append(s.members, m)
	}
	slices.SortFunc(s.members, func(a, b member) int { return strings.Compare(a.Name, b.Name) })
	return s, nil
}

func (s structure) write(v reflect.Value, depth int) (any, error) {
	if depth > maxDepth {
		return nil, errTooDeep
	}
	members := make(value.Object, 0, len(s.members))
	for i := range s.members {
		m := &s.members[i]
		field := v.FieldByIndex(m.Index)
		isZero := m.isZero != nil && m.isZero(field)
		if isZero && m.OmitZero {
			continue
		}
		var node any
		if !isZero {
			var err error
			if node, err = m.plan.write(field, depth+1); err != nil {
				return nil, In(err, tree.Quote(m.Name))
			}
		}
		members = append(members, value.Member{Name: m.Name, Value: node})
	}
	if s.layout.Rest == nil {
		return tree.UserMap(members), nil
	}
	rest := sortedMembers(v.FieldByIndex(s.layout.Rest).Interface().(map[string]any))
	for _, other := range rest {
		if s.layout.Has(other.Name) {
			return nil, In(Refuse("the struct has a field of this name, and its rest has one too"), tree.Quote(other.Name))
		}
	}
	if err := Stored.fill(rest, depth); err != nil {
		return nil, err
	}
	members = append(members, rest...)
	slices.SortFunc(members, byName)
	return tree.UserMap(members), nil
}

// zeroOf tells the zero value of a type as package encoding/json does for omitzero: by the
// method IsZero, if there is one.
func zeroOf(typ reflect.Type) func(v reflect.Value) bool {
	type zeroer interface{ IsZero() bool }
	zeroerType := reflect.TypeFor[zeroer]()
	switch {
	case typ.Kind() == reflect.Pointer && typ.Implements(zeroerType):
		return func(v reflect.Value) bool { return v.IsNil() || v.Interface().(zeroer).IsZero() }
	case typ.Kind() != reflect.Pointer && reflect.PointerTo(typ).Implements(zeroerType):
		return func(v reflect.Value) bool { return addressable(v).Addr().Interface().(zeroer).IsZero() }
	}
	return reflect.Value.IsZero
}
