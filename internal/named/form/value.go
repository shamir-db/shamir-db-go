package form

import (
	"errors"
	"fmt"
	"math"
	"math/big"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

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

// Values does the same for the arguments of a call; what names one of them in a mistake.
func Values(given []any, what string) ([]any, error) {
	nodes := make([]any, len(given))
	for i, item := range given {
		node, err := Operand.value(item, 0)
		if err != nil {
			return nil, In(err, what+" "+strconv.Itoa(i))
		}
		nodes[i] = node
	}
	return nodes, nil
}

func (place Place) value(given any, depth int) (any, error) {
	if depth > maxDepth {
		return nil, Refuse("values are nested deeper than %d levels", maxDepth)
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
	case string:
		return Text(given)
	case []byte:
		return append([]byte{}, given...), nil
	case big.Int:
		return new(big.Int).Set(&given), nil
	case *big.Int:
		if given == nil {
			return nil, Refuse("a nil *big.Int is no number")
		}
		return new(big.Int).Set(given), nil
	case value.Decimal:
		return decimal(given)
	case value.RecordID:
		return given, nil
	case []any:
		return place.items(given, depth)
	case value.List:
		return place.items(given, depth)
	case value.Set:
		return nil, Refuse("a request carries no sets: give a list")
	case map[string]any:
		if place == Operand {
			return nil, errNoMap
		}
		members := make(value.Object, 0, len(given))
		for name, inner := range given {
			members = append(members, value.Member{Name: name, Value: inner})
		}
		slices.SortFunc(members, func(a, b value.Member) int { return strings.Compare(a.Name, b.Name) })
		return place.members(members, depth)
	case value.Object:
		if place == Operand {
			return nil, errNoMap
		}
		return place.members(slices.Clone(given), depth)
	case Expression:
		return place.expression(given)
	}
	return nil, Refuse("a value of the Go type %T has no form in a request", given)
}

var errNoMap = Refuse("a map is no value here: only a record that is written holds maps")

func (place Place) items(given []any, depth int) (any, error) {
	items := make([]any, len(given))
	for i, item := range given {
		node, err := place.value(item, depth+1)
		if err != nil {
			return nil, In(err, "item "+strconv.Itoa(i))
		}
		items[i] = node
	}
	return items, nil
}

// members converts a map in place; the slice belongs to this package already.
func (place Place) members(members value.Object, depth int) (any, error) {
	for i, member := range members {
		node, err := place.value(member.Value, depth+1)
		if err != nil {
			return nil, In(err, tree.Quote(member.Name))
		}
		members[i].Value = node
	}
	return tree.UserMap(members), nil
}

func (place Place) expression(given Expression) (any, error) {
	part, kind := given.Expression()
	switch {
	case part.Err != nil:
		return nil, part.Err
	case kind == 0:
		return nil, Refuse("the expression is empty: a variable of the Go type %T was never set", given)
	case kind == Constant:
	case place == Data:
		return nil, Refuse("only data may stand here, not an expression")
	case place == Stored && kind == Field:
		return nil, Refuse("a field of the record can be read only by the arguments of a function here")
	}
	return part.Tree, nil
}

func finite(number float64) (any, error) {
	if math.IsNaN(number) || math.IsInf(number, 0) {
		return nil, Refuse("NaN and the infinities have no form in a request")
	}
	return number, nil
}

// Text checks a text of the caller.
func Text(text string) (any, error) {
	if !utf8.ValidString(text) {
		return nil, Refuse("the text %s is not valid UTF-8", tree.Quote(text))
	}
	return text, nil
}

// decimal takes the decimals that a request can carry: no exponent, no `+`.
func decimal(given value.Decimal) (any, error) {
	if _, err := tree.Look(given, nil); err != nil {
		var refused *tree.Error
		if errors.As(err, &refused) {
			err = Refuse("%s: write its digits without an exponent", refused.Message)
		}
		return nil, err
	}
	return given, nil
}

// Name checks the name that a caller gives to something.
func Name(name, what string) error {
	if name == "" {
		return Refuse("%s has no name", what)
	}
	_, err := Text(name)
	return err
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

// Quote gives a name of the caller for a step of a mistake.
func Quote(what, name string) string { return fmt.Sprintf("%s %s", what, tree.Quote(name)) }
