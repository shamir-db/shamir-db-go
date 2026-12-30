package tree

import (
	"encoding/base64"
	"fmt"
	"math"
	"math/big"
	"strconv"
	"strings"

	"github.com/shamir-db/shamir-db-go/value"
)

// ViewKind says what a value is.
type ViewKind uint8

// The kinds of a value.
const (
	Null ViewKind = iota
	Bool
	// Int is an integer of 64 bits with a sign, Uint one above that, Big one beyond.
	Int
	Uint
	Big
	Decimal
	Float
	// Whole is a number of a text that may be an integer or a float: `5.0`.
	Whole
	Text
	Bytes
	List
	Set
	// Object is an object that is no tag, Map a map of the user, whatever its names say.
	Object
	Map
)

// View is one value, read once: a tag of a text and the Go value that it stands for
// give the same.
type View struct {
	Kind  ViewKind
	Bool  bool
	Int   int64
	Uint  uint64
	Float float64
	// Text is also the decimal text of a Big and of a Decimal.
	Text  string
	Bytes []byte
	Items []any
	// Members are those of an Object or a Map, At is the place they stand in.
	Members Members
	At      *Place
}

// Look reads one value. An object with one unknown name that begins with `$` is an
// Object: the caller knows whether it is an expression.
func Look(node any, at *Place) (View, error) {
	switch node := node.(type) {
	case nil:
		return View{Kind: Null}, nil
	case bool:
		return View{Kind: Bool, Bool: node}, nil
	case int64:
		return View{Kind: Int, Int: node}, nil
	case uint64:
		return lookUnsigned(node), nil
	case float64:
		return View{Kind: Float, Float: node}, nil
	case whole:
		return View{Kind: Whole, Float: float64(node)}, nil
	case big.Int:
		return lookInteger(node.String()), nil
	case *big.Int:
		return lookInteger(node.String()), nil
	case value.Decimal:
		return lookDecimal(string(node), at)
	case []byte:
		return View{Kind: Bytes, Bytes: node}, nil
	case value.Set:
		return View{Kind: Set, Items: node}, nil
	case map[string]any:
		return View{Kind: Map, Members: membersOfMap(node), At: at}, nil
	case value.Object:
		return lookObject(node, at)
	}
	if text, ok := TextOf(node); ok {
		return View{Kind: Text, Text: text}, nil
	}
	if items, ok := ItemsOf(node); ok {
		return View{Kind: List, Items: items}, nil
	}
	return View{}, at.Refuse("%s has no form in a request", KindOf(node))
}

func lookObject(object value.Object, at *Place) (View, error) {
	members := Members{entries: object}
	tag, inner, single := members.Single()
	if !single || !strings.HasPrefix(tag, "$") {
		return View{Kind: Object, Members: members, At: at}, nil
	}
	takes := func(what string) (View, error) {
		return View{}, at.Refuse("%s takes %s, not %s", tag, what, KindOf(inner))
	}
	switch tag {
	case "$set":
		if items, ok := ItemsOf(inner); ok {
			return View{Kind: Set, Items: items}, nil
		}
		return takes("an array")
	case "$map":
		if entries, ok := MembersOf(inner); ok {
			return View{Kind: Map, Members: entries, At: at.Key(tag)}, nil
		}
		return takes("an object")
	case "$i64", "$u64", "$big", "$dec", "$f64", "$bin":
		if text, ok := inner.(string); ok {
			return lookTag(tag, text, at)
		}
		return takes("a text")
	}
	return View{Kind: Object, Members: members, At: at}, nil
}

func lookTag(tag, text string, at *Place) (View, error) {
	switch tag {
	case "$dec":
		return lookDecimal(text, at)
	case "$f64":
		return lookFloat(text, at)
	case "$bin":
		data, err := base64.RawURLEncoding.Strict().DecodeString(text)
		if err != nil || strings.ContainsAny(text, "\r\n") {
			return View{}, at.Refuse("$bin takes base64url without padding, in its canonical form")
		}
		return View{Kind: Bytes, Bytes: data}, nil
	}
	if formOf(text) != integerForm || text == "-0" {
		return View{}, at.Refuse("the text of %s is not a decimal integer", tag)
	}
	view := lookInteger(text)
	switch {
	case tag == "$i64" && view.Kind != Int:
		return View{}, at.Refuse("the integer is out of range for i64")
	case tag == "$u64" && (view.Kind == Big || view.Int < 0):
		return View{}, at.Refuse("the integer is out of range for u64")
	}
	return view, nil
}

func lookUnsigned(number uint64) View {
	if number <= math.MaxInt64 {
		return View{Kind: Int, Int: int64(number)}
	}
	return View{Kind: Uint, Uint: number}
}

// lookInteger reads the decimal text of an integer of any size.
func lookInteger(text string) View {
	if number, err := strconv.ParseInt(text, 10, 64); err == nil {
		return View{Kind: Int, Int: number}
	}
	if number, err := strconv.ParseUint(text, 10, 64); err == nil {
		return View{Kind: Uint, Uint: number}
	}
	return View{Kind: Big, Text: text}
}

// lookDecimal reads an exact decimal: digits, a fraction, no exponent.
func lookDecimal(text string, at *Place) (View, error) {
	if formOf(text) == noNumber || strings.ContainsAny(text, "eE") {
		return View{}, at.Refuse("the text is not a decimal number: digits, a fraction behind a point, no exponent")
	}
	return View{Kind: Decimal, Text: text}, nil
}

func lookFloat(text string, at *Place) (View, error) {
	switch text {
	case "NaN":
		return View{Kind: Float, Float: math.NaN()}, nil
	case "Infinity":
		return View{Kind: Float, Float: math.Inf(1)}, nil
	case "-Infinity":
		return View{Kind: Float, Float: math.Inf(-1)}, nil
	}
	number, err := strconv.ParseFloat(text, 64)
	if formOf(text) == noNumber || err != nil {
		return View{}, at.Refuse("the text is not a 64-bit float")
	}
	return View{Kind: Float, Float: number}, nil
}

// IsFinite reports whether a Float is a number that a request can carry.
func (view View) IsFinite() bool { return !math.IsNaN(view.Float) && !math.IsInf(view.Float, 0) }

// KindOf names a value in a refusal.
func KindOf(node any) string {
	switch node.(type) {
	case nil:
		return "null"
	case bool:
		return "a boolean"
	case int64, uint64, float64, whole, big.Int, *big.Int:
		return "a number"
	case string:
		return "a string"
	case value.Object:
		return "an object"
	case []any, value.List:
		return "an array"
	case value.Decimal:
		return "a decimal"
	case []byte:
		return "bytes"
	case value.RecordID:
		return "a record id"
	case value.Set:
		return "a set"
	case map[string]any:
		return "a map"
	default:
		return fmt.Sprintf("a value of the Go type %T", node)
	}
}
