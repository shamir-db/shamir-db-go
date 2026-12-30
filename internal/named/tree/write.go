package tree

import (
	"encoding/base64"
	"fmt"
	"math"
	"math/big"
	"slices"
	"strconv"
	"strings"

	"github.com/shamir-db/shamir-db-go/value"
)

// marked are the names that make an expression of an object, whatever stands beside them.
var marked = []string{"$fn", "$query", "$expr", "$cond", "$param", "$event"}

// UserMap gives a map of the user, in its own order, as a value of a tree. When its names
// would be read as a tag or an expression, it is marked as the data that it is.
func UserMap(entries value.Object) value.Object {
	isMarked := func(entry value.Member) bool { return slices.Contains(marked, entry.Name) }
	if len(entries) == 1 && strings.HasPrefix(entries[0].Name, "$") || slices.ContainsFunc(entries, isMarked) {
		return value.Object{{Name: "$map", Value: entries}}
	}
	return entries
}

// Write gives the JSON text of a tree; Parse makes the same request of it. It bounds the
// tree as Check does and does not judge the form: a value.Object is written as it is, so
// a map of the user has to come from UserMap or be a map[string]any.
func Write(root any) ([]byte, error) {
	if err := Check(root); err != nil {
		return nil, err
	}
	var w writer
	w.value(root)
	if len(w.text) > MaxBytes {
		return nil, steps(nil).fail(KindLimit, fmt.Sprintf("a request takes at most %d bytes, not %d", MaxBytes, len(w.text)))
	}
	return w.text, nil
}

// WriteWithin gives the JSON text of a tree that this module has made of a reply. It bounds
// the text only, while it is written, and judges nothing.
func WriteWithin(root any, limit int) ([]byte, error) {
	w := writer{limit: limit}
	w.value(root)
	if len(w.text) > limit {
		return nil, steps(nil).fail(KindLimit, fmt.Sprintf("the named reply is larger than %d bytes", limit))
	}
	return w.text, nil
}

type writer struct {
	text []byte
	// limit, if it is not zero, stops the writing: the text is refused then.
	limit int
}

func (w *writer) raw(text string) { w.text = append(w.text, text...) }

func (w *writer) value(node any) {
	if w.limit > 0 && len(w.text) > w.limit {
		return
	}
	switch node := node.(type) {
	case nil:
		w.raw("null")
	case bool:
		w.text = strconv.AppendBool(w.text, node)
	case int64:
		w.integer(node)
	case uint64:
		w.unsigned(node)
	case float64:
		w.float(node)
	case big.Int:
		w.big(&node)
	case *big.Int:
		w.big(node)
	case value.Decimal:
		w.tag("$dec", string(node))
	case []byte:
		w.tag("$bin", base64.RawURLEncoding.EncodeToString(node))
	case string:
		w.string(node)
	case value.RecordID:
		w.string(node.String())
	case []any:
		w.items(node)
	case value.List:
		w.items(node)
	case value.Set:
		w.raw(`{"$set":`)
		w.items(node)
		w.raw("}")
	case value.Object:
		w.members(node)
	case map[string]any:
		w.members(UserMap(membersOfMap(node).entries))
	}
}

func (w *writer) items(items []any) {
	w.raw("[")
	for i, item := range items {
		if i > 0 {
			w.raw(",")
		}
		w.value(item)
	}
	w.raw("]")
}

func (w *writer) members(members value.Object) {
	w.raw("{")
	for i, member := range members {
		if i > 0 {
			w.raw(",")
		}
		w.string(member.Name)
		w.raw(":")
		w.value(member.Value)
	}
	w.raw("}")
}

// tag writes a value that JSON cannot hold.
func (w *writer) tag(name, text string) {
	w.raw(`{"` + name + `":`)
	w.string(text)
	w.raw("}")
}

func (w *writer) integer(number int64) {
	if number > maxSafeInteger || number < -maxSafeInteger {
		w.tag("$i64", strconv.FormatInt(number, 10))
		return
	}
	w.text = strconv.AppendInt(w.text, number, 10)
}

func (w *writer) unsigned(number uint64) {
	if number <= math.MaxInt64 {
		w.integer(int64(number))
		return
	}
	w.tag("$u64", strconv.FormatUint(number, 10))
}

func (w *writer) big(number *big.Int) {
	switch view := lookInteger(number.String()); view.Kind {
	case Int:
		w.integer(view.Int)
	case Uint:
		w.unsigned(view.Uint)
	default:
		w.tag("$big", view.Text)
	}
}

// float writes a number with a fraction plainly. A whole one would be read as an integer.
func (w *writer) float(number float64) {
	switch {
	case math.IsNaN(number):
		w.tag("$f64", "NaN")
	case math.IsInf(number, 1):
		w.tag("$f64", "Infinity")
	case math.IsInf(number, -1):
		w.tag("$f64", "-Infinity")
	case number == math.Trunc(number):
		w.tag("$f64", floatText(number))
	default:
		w.raw(floatText(number))
	}
}

// floatText is the shortest text of a float, in the form that JavaScript gives it.
func floatText(number float64) string {
	size := math.Abs(number)
	if size == 0 || size >= 1e-6 && size < 1e21 {
		return strconv.FormatFloat(number, 'f', -1, 64)
	}
	// Go writes an exponent of one digit as two: 1e-07.
	return strings.Replace(strconv.FormatFloat(number, 'e', -1, 64), "e-0", "e-", 1)
}

func (w *writer) string(text string) {
	w.raw(`"`)
	for _, char := range []byte(text) {
		switch {
		case char == '"' || char == '\\':
			w.text = append(w.text, '\\', char)
		case char == '\b':
			w.raw(`\b`)
		case char == '\f':
			w.raw(`\f`)
		case char == '\n':
			w.raw(`\n`)
		case char == '\r':
			w.raw(`\r`)
		case char == '\t':
			w.raw(`\t`)
		case char < ' ':
			w.text = fmt.Appendf(w.text, `\u%04x`, char)
		default:
			w.text = append(w.text, char)
		}
	}
	w.raw(`"`)
}
