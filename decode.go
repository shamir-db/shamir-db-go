package shamir

import (
	"encoding"
	"errors"
	"fmt"
	"math"
	"math/big"
	"reflect"
	"slices"
	"strings"
	"sync"

	"github.com/shamir-db/shamir-db-go/value"
)

// Answer is what Decode takes: a *Result, a *Reply or a Row.
type Answer interface {
	content() (content, error)
}

// content is what is decoded: rows, or one value.
type content struct {
	rows   []Row
	isRows bool
	value  any
}

func (r *Result) content() (content, error) {
	switch {
	case r == nil:
		return content{}, errors.New("there is no result: no operation has this alias, or its result was left out")
	case len(r.Corrupt) > 0:
		return content{}, fmt.Errorf("the server could not read %d records and has left them out: "+
			"Result.Corrupt names them, and each of the Rows beside them can be decoded", len(r.Corrupt))
	case r.Results != nil:
		return content{}, errors.New("the operation is a batch: decode those of its Results")
	case r.Turns != nil:
		return content{}, errors.New("the operation is a loop: decode the results of its Turns")
	case r.Receipt != nil:
		return content{value: r.Receipt}, nil
	case r.Skipped && len(r.Rows) == 0:
		return content{}, errors.New("the operation was skipped")
	case r.returned || len(r.Rows) == 0 && r.Value != nil:
		return content{value: r.Value}, nil
	}
	return content{rows: r.Rows, isRows: true}, nil
}

func (r *Reply) content() (content, error) {
	switch {
	case r == nil:
		return content{}, errors.New("there is no reply")
	case r.Results != nil:
		return content{}, errors.New("a batch has a result for each operation: decode those")
	case r.Page != nil:
		return r.Page.content()
	}
	return content{value: r.Members}, nil
}

func (r Row) content() (content, error) { return content{rows: []Row{r}, isRows: true}, nil }

// Decode makes a Go value of a result:
//
//	type User struct {
//		ID   value.RecordID `shamir:"_id"`
//		Name string         `shamir:"name"`
//		Age  *int           `shamir:"age"`
//	}
//
//	adults, err := shamir.Decode[[]User](results.Get("adults"))
//	ada, err := shamir.Decode[User](results.Get("ada"))
//
// A slice takes all rows; anything else needs exactly one, and none is ErrNotFound. A result
// with records that the server could not read is refused, see Result.Corrupt. A
// receipt of an administrative operation and the value of a function are decoded in the same
// way: Decode[receipt.Table], Decode[int64].
//
// Each exported field of a struct has a tag with the name of its member, or `shamir:"-"`.
// `_id` is the record id. `shamir:"name,nullzero"` takes null for the zero value of the
// field. `shamir:",rest"` on a map[string]any takes the members that have no field; without
// it they are passed over. The fields of an embedded struct without a tag belong to the
// struct around it.
//
// Nothing is changed on the way: an integer has to fit its field, a float does not become an
// integer, an integer becomes a float only when that is exact, and null needs a pointer, a
// slice, a map, an any or `nullzero`. Only a float32 rounds. A field that the record does not have keeps
// the zero value of its type. A text is also read into a value.Decimal, a value.RecordID, a
// big.Int and every type with UnmarshalText, such as time.Time.
//
// Every error is an *Error. Its place leads to the value, and no error shows one. Its outcome
// is Applied: the request itself has run.
func Decode[T any](from Answer) (T, error) {
	var out T
	fail := func(code Code, place string, err error) (T, error) {
		var none T
		return none, &Error{Code: code, Message: err.Error(), Place: place, Outcome: Applied, Err: err}
	}
	if from == nil {
		return fail(ErrDecode, "", errors.New("there is nothing to decode"))
	}
	c, err := from.content()
	if err != nil {
		return fail(ErrDecode, "", err)
	}
	target := reflect.ValueOf(&out).Elem()
	switch {
	case !c.isRows:
		err = decode(target, c.value)
	case target.Kind() == reflect.Slice && target.Type().Elem().Kind() != reflect.Uint8:
		all := reflect.MakeSlice(target.Type(), len(c.rows), len(c.rows))
		for i := range c.rows {
			if err = decodeRow(all.Index(i), &c.rows[i]); err != nil {
				err = inside(err, fmt.Sprintf("row %d", i))
				break
			}
		}
		target.Set(all)
	case len(c.rows) == 0:
		return fail(ErrNotFound, "", errors.New("there is no record"))
	case len(c.rows) > 1:
		err = fmt.Errorf("there are %d records: decode them into a slice", len(c.rows))
	default:
		err = decodeRow(target, &c.rows[0])
	}
	if err != nil {
		var placed *misfit
		if errors.As(err, &placed) {
			return fail(ErrDecode, placed.place(), errors.New(placed.reason))
		}
		return fail(ErrDecode, "", err)
	}
	return out, nil
}

// misfit is a value that does not fit, and the way to it from the inside out.
type misfit struct {
	steps  []string
	reason string
}

func (m *misfit) Error() string { return m.place() + ": " + m.reason }

func (m *misfit) place() string {
	steps := slices.Clone(m.steps)
	slices.Reverse(steps)
	return strings.Join(steps, ", ")
}

func refuse(format string, args ...any) error { return &misfit{reason: fmt.Sprintf(format, args...)} }

func inside(err error, step string) error {
	var placed *misfit
	if errors.As(err, &placed) {
		placed.steps = append(placed.steps, step)
	}
	return err
}

// idMember is the name of the record id among the members of a struct.
const idMember = "_id"

func decodeRow(target reflect.Value, row *Row) error {
	for target.Kind() == reflect.Pointer {
		target.Set(reflect.New(target.Type().Elem()))
		target = target.Elem()
	}
	if isSpecial(target) {
		return refuse("a record does not fit a %s", target.Type())
	}
	if target.Kind() != reflect.Struct {
		return decode(target, row.Fields)
	}
	var id any
	if row.ID != (value.RecordID{}) {
		id = row.ID.String()
	}
	return decodeStruct(target, row.Fields, id)
}

// decode writes a value of a reply into target.
func decode(target reflect.Value, v any) error {
	if done, err := decodeSpecial(target, v); done {
		return err
	}
	if v == nil {
		switch target.Kind() {
		case reflect.Pointer, reflect.Interface, reflect.Map, reflect.Slice:
			target.SetZero()
			return nil
		}
		return refuse("null does not fit a %s: use a pointer or the option nullzero", target.Type())
	}
	misfits := func() error { return refuse("%s does not fit a %s", kindOf(v), target.Type()) }
	switch target.Kind() {
	case reflect.Pointer:
		target.Set(reflect.New(target.Type().Elem()))
		return decode(target.Elem(), v)
	case reflect.Interface:
		if target.NumMethod() > 0 {
			return misfits()
		}
		target.Set(reflect.ValueOf(v))
	case reflect.Bool:
		flag, ok := v.(bool)
		if !ok {
			return misfits()
		}
		target.SetBool(flag)
	case reflect.String:
		text, ok := v.(string)
		if !ok {
			return misfits()
		}
		target.SetString(text)
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		number, ok := v.(int64)
		if !ok || target.OverflowInt(number) {
			return misfits()
		}
		target.SetInt(number)
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		number, ok := v.(uint64)
		if signed, isSigned := v.(int64); isSigned {
			number, ok = uint64(signed), signed >= 0
		}
		if !ok || target.OverflowUint(number) {
			return misfits()
		}
		target.SetUint(number)
	case reflect.Float32, reflect.Float64:
		number, ok := floatOf(v)
		if !ok || target.OverflowFloat(number) {
			return misfits()
		}
		target.SetFloat(number)
	case reflect.Slice, reflect.Array:
		return decodeList(target, v)
	case reflect.Map:
		return decodeMap(target, v)
	case reflect.Struct:
		members, ok := v.(map[string]any)
		if !ok {
			return misfits()
		}
		return decodeStruct(target, members, nil)
	default:
		return misfits()
	}
	return nil
}

// floatOf gives a number as a float when that is exact.
func floatOf(v any) (number float64, ok bool) {
	switch v := v.(type) {
	case float64:
		return v, true
	case int64:
		number = float64(v)
		// Above the range of int64 the conversion back is not defined.
		return number, number < math.MaxInt64 && int64(number) == v
	case uint64:
		number = float64(v)
		return number, number < math.MaxUint64 && uint64(number) == v
	}
	return 0, false
}

// isSpecial reports whether decodeSpecial knows a type. None of them is made of a record.
func isSpecial(target reflect.Value) bool {
	if !target.CanAddr() {
		return false
	}
	switch target.Addr().Interface().(type) {
	case *value.RecordID, *value.Decimal, *big.Int, encoding.TextUnmarshaler:
		return true
	}
	return false
}

// decodeSpecial knows the types that are not decoded by their kind.
func decodeSpecial(target reflect.Value, v any) (done bool, err error) {
	if !target.CanAddr() || v == nil {
		return false, nil
	}
	text, isText := v.(string)
	switch own := target.Addr().Interface().(type) {
	case *value.RecordID:
		id, err := value.ParseRecordID(text)
		if !isText || err != nil {
			return true, refuse("%s is no record id", kindOf(v))
		}
		*own = id
		return true, nil
	case *value.Decimal:
		switch v.(type) {
		case int64, uint64:
			text, isText = fmt.Sprint(v), true
		}
		decimal, err := value.ParseDecimal(text)
		if !isText || err != nil {
			return true, refuse("%s is no exact decimal", kindOf(v))
		}
		*own = decimal
		return true, nil
	case *big.Int:
		switch number := v.(type) {
		case int64:
			own.SetInt64(number)
		case uint64:
			own.SetUint64(number)
		default:
			if _, ok := own.SetString(text, 10); !isText || !ok {
				return true, refuse("%s is no integer", kindOf(v))
			}
		}
		return true, nil
	case encoding.TextUnmarshaler:
		if !isText {
			return true, refuse("%s does not fit a %s, which is read from a text", kindOf(v), target.Type())
		}
		if err := own.UnmarshalText([]byte(text)); err != nil {
			// The error may show the text.
			return true, refuse("the text is no %s", target.Type())
		}
		return true, nil
	}
	return false, nil
}

func decodeList(target reflect.Value, v any) error {
	if data, ok := v.([]byte); ok && target.Type().Elem().Kind() == reflect.Uint8 {
		if target.Kind() == reflect.Slice {
			target.SetBytes(data)
			return nil
		}
		if target.Len() != len(data) {
			return refuse("%d bytes do not fit a %s", len(data), target.Type())
		}
		reflect.Copy(target, reflect.ValueOf(data))
		return nil
	}
	items, ok := v.([]any)
	if !ok {
		return refuse("%s does not fit a %s", kindOf(v), target.Type())
	}
	if target.Kind() == reflect.Slice {
		target.Set(reflect.MakeSlice(target.Type(), len(items), len(items)))
	} else if target.Len() != len(items) {
		return refuse("a list of %d does not fit a %s", len(items), target.Type())
	}
	for i, item := range items {
		if err := decode(target.Index(i), item); err != nil {
			return inside(err, fmt.Sprintf("item %d", i))
		}
	}
	return nil
}

func decodeMap(target reflect.Value, v any) error {
	members, ok := v.(map[string]any)
	typ := target.Type()
	if !ok || typ.Key().Kind() != reflect.String {
		return refuse("%s does not fit a %s", kindOf(v), typ)
	}
	out := reflect.MakeMapWithSize(typ, len(members))
	for name, member := range members {
		inner := reflect.New(typ.Elem()).Elem()
		if err := decode(inner, member); err != nil {
			return inside(err, fmt.Sprintf("field %q", name))
		}
		out.SetMapIndex(reflect.ValueOf(name).Convert(typ.Key()), inner)
	}
	target.Set(out)
	return nil
}

func decodeStruct(target reflect.Value, members map[string]any, id any) error {
	layout := layoutOf(target.Type())
	if layout.err != nil {
		return layout.err
	}
	for _, field := range layout.fields {
		member, given := members[field.name]
		if !given && field.name == idMember && id != nil {
			member, given = id, true
		}
		if !given || member == nil && field.nullZero {
			continue
		}
		if err := decode(target.FieldByIndex(field.index), member); err != nil {
			return inside(err, fmt.Sprintf("field %q", field.name))
		}
	}
	if layout.rest == nil {
		return nil
	}
	rest := map[string]any{}
	for name, member := range members {
		if _, known := layout.names[name]; !known {
			rest[name] = member
		}
	}
	target.FieldByIndex(layout.rest).Set(reflect.ValueOf(rest))
	return nil
}

// layout is how the members of a struct are found.
type layout struct {
	fields []layoutField
	names  map[string]struct{}
	// rest is the field for all other members, nil when there is none.
	rest []int
	err  error
}

type layoutField struct {
	name  string
	index []int
	// nullZero: null is the zero value.
	nullZero bool
}

// layouts keeps the layout of each type.
var layouts sync.Map

func layoutOf(typ reflect.Type) *layout {
	if known, ok := layouts.Load(typ); ok {
		return known.(*layout)
	}
	l := &layout{names: map[string]struct{}{}}
	if l.err = l.read(typ, nil); l.err == nil && len(l.fields) == 0 && l.rest == nil {
		l.err = fmt.Errorf("the struct %s has no field with a tag, so it takes nothing of a record", typ)
	}
	known, _ := layouts.LoadOrStore(typ, l)
	return known.(*layout)
}

// tagName is the key of the tags of a struct.
const tagName = "shamir"

func (l *layout) read(typ reflect.Type, above []int) error {
	for i := range typ.NumField() {
		field := typ.Field(i)
		index := append(slices.Clip(above), i)
		tag, tagged := field.Tag.Lookup(tagName)
		name, option, _ := strings.Cut(tag, ",")
		switch {
		case tag == "-":
			continue
		case field.Anonymous && !tagged && field.Type.Kind() == reflect.Struct:
			if err := l.read(field.Type, index); err != nil {
				return err
			}
			continue
		case field.Anonymous && !tagged && field.Type.Kind() == reflect.Pointer:
			return fmt.Errorf("the struct %s embeds a pointer: embed the struct itself, or give the field a tag", typ)
		case !field.IsExported() && !tagged:
			continue
		case !field.IsExported():
			return fmt.Errorf("the field %s.%s has a tag and is not exported", typ, field.Name)
		case option == "rest" && name == "":
			if field.Type != reflect.TypeFor[map[string]any]() || l.rest != nil {
				return fmt.Errorf("the field %s.%s for the rest has to be the only one, and a map[string]any", typ, field.Name)
			}
			l.rest = index
			continue
		case option != "" && option != "nullzero":
			return fmt.Errorf("the tag of %s.%s has the unknown option %q", typ, field.Name, option)
		case name == "":
			return fmt.Errorf("the field %s.%s has no name: give it a tag such as `shamir:\"name\"`, or `shamir:\"-\"`", typ, field.Name)
		}
		if _, twice := l.names[name]; twice {
			return fmt.Errorf("two fields of %s have the name %q", typ, name)
		}
		l.names[name] = struct{}{}
		l.fields = append(l.fields, layoutField{name: name, index: index, nullZero: option == "nullzero"})
	}
	return nil
}

// kindOf names a value in an error, and never shows it.
func kindOf(v any) string {
	switch v := v.(type) {
	case nil:
		return "null"
	case bool:
		return "a boolean"
	case int64, uint64:
		return "an integer"
	case float64:
		return "a float"
	case string:
		return "a text"
	case []byte:
		return fmt.Sprintf("bytes (%d)", len(v))
	case []any:
		return "a list"
	case map[string]any:
		return "an object"
	default:
		return fmt.Sprintf("a %T", v)
	}
}
