package tree

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/shamir-db/shamir-db-go/value"
)

// maxSafeInteger is the largest integer that every reader of JSON keeps exactly.
const maxSafeInteger = 1<<53 - 1

// whole is a number of a text that has no fraction and is still no integer: `5.0`,
// `1e3`, `-0`. Readers disagree about it, so only a place for a float takes it.
type whole float64

// Parse reads one JSON text. Size, depth and number of values are bounded before
// anything of that size is built, and an object names each member once.
func Parse(text []byte) (any, error) {
	if len(text) > MaxBytes {
		return nil, steps(nil).fail(KindLimit, fmt.Sprintf("a request takes at most %d bytes, not %d", MaxBytes, len(text)))
	}
	r := reader{text: text}
	parsed, err := r.value()
	if err != nil {
		return nil, err
	}
	if _, more := r.peek(); more {
		return nil, r.broken("expected the end of the document")
	}
	return parsed, nil
}

type reader struct {
	text   []byte
	at     int
	values int
	// path has one step for each array and object that is open.
	path steps
}

func (r *reader) broken(message string) error {
	return r.path.fail(KindJSON, fmt.Sprintf("not JSON at byte %d: %s", r.at, message))
}

// peek gives the next byte that is not space.
func (r *reader) peek() (byte, bool) {
	for ; r.at < len(r.text); r.at++ {
		switch char := r.text[r.at]; char {
		case ' ', '\n', '\r', '\t':
		default:
			return char, true
		}
	}
	return 0, false
}

func (r *reader) eat(char byte) bool {
	next, ok := r.peek()
	if ok && next == char {
		r.at++
		return true
	}
	return false
}

func (r *reader) count() error {
	r.values++
	if r.values > maxValues {
		return r.path.fail(KindLimit, tooMany)
	}
	return nil
}

var (
	tooMany = fmt.Sprintf("a request holds at most %d values", maxValues)
	tooDeep = fmt.Sprintf("nested deeper than %d levels", maxDepth)
)

func (r *reader) value() (any, error) {
	if err := r.count(); err != nil {
		return nil, err
	}
	char, _ := r.peek()
	switch {
	case char == '{':
		return r.object()
	case char == '[':
		return r.array()
	case char == '"':
		text, err := r.string()
		if err != nil {
			return nil, err
		}
		return text, nil
	case char == '-' || char >= '0' && char <= '9':
		return r.number()
	case r.word("null"):
		return nil, nil
	case r.word("true"):
		return true, nil
	case r.word("false"):
		return false, nil
	}
	return nil, r.broken("expected a value")
}

func (r *reader) word(word string) bool {
	if len(r.text)-r.at < len(word) || string(r.text[r.at:r.at+len(word)]) != word {
		return false
	}
	r.at += len(word)
	return true
}

// enter steps into the array or object that starts here.
func (r *reader) enter() error {
	if len(r.path) >= maxDepth {
		return r.path.fail(KindLimit, tooDeep)
	}
	r.at++
	return nil
}

// inside reads a value one step deeper.
func (r *reader) inside(s step) (any, error) {
	r.path = append(r.path, s)
	inner, err := r.value()
	r.path = r.path[:len(r.path)-1]
	return inner, err
}

// another reports whether one more item follows; otherwise the end was read.
func (r *reader) another(end byte) (bool, error) {
	if r.eat(',') {
		return true, nil
	}
	if r.eat(end) {
		return false, nil
	}
	return false, r.broken("expected `,` or `" + string(end) + "`")
}

func (r *reader) array() (any, error) {
	if err := r.enter(); err != nil {
		return nil, err
	}
	items := []any{}
	if r.eat(']') {
		return items, nil
	}
	for {
		item, err := r.inside(step{index: len(items)})
		if err != nil {
			return nil, err
		}
		items = append(items, item)
		if more, err := r.another(']'); err != nil || !more {
			return items, err
		}
	}
}

func (r *reader) object() (any, error) {
	if err := r.enter(); err != nil {
		return nil, err
	}
	members := value.Object{}
	if r.eat('}') {
		return members, nil
	}
	for more := true; more; {
		name, err := r.name()
		if err != nil {
			return nil, err
		}
		inner, err := r.inside(step{name: name, index: -1})
		if err != nil {
			return nil, err
		}
		members = append(members, value.Member{Name: name, Value: inner})
		if more, err = r.another('}'); err != nil {
			return nil, err
		}
	}
	if err := r.path.checkNames(members); err != nil {
		return nil, err
	}
	return members, nil
}

// smallObject is the size up to which names are compared without a set.
const smallObject = 8

// checkNames refuses an object that names a member twice.
func (path steps) checkNames(members value.Object) error {
	var seen map[string]struct{}
	if len(members) > smallObject {
		seen = make(map[string]struct{}, len(members))
	}
	for i, member := range members {
		twice := false
		if seen == nil {
			for _, earlier := range members[:i] {
				twice = twice || earlier.Name == member.Name
			}
		} else {
			_, twice = seen[member.Name]
			seen[member.Name] = struct{}{}
		}
		if twice {
			return append(path, step{name: member.Name, index: -1}).fail(KindShape, "the member is given twice")
		}
	}
	return nil
}

// name reads `"name":`.
func (r *reader) name() (string, error) {
	if err := r.count(); err != nil {
		return "", err
	}
	if char, _ := r.peek(); char != '"' {
		return "", r.broken("expected a member name")
	}
	name, err := r.string()
	if err != nil {
		return "", err
	}
	if !r.eat(':') {
		return "", r.broken("expected `:` after a member name")
	}
	return name, nil
}

func (r *reader) string() (string, error) {
	start := r.at + 1
	end := start
	for end < len(r.text) && r.text[end] != '"' {
		if r.text[end] == '\\' {
			end++
		}
		end++
	}
	if end >= len(r.text) {
		return "", r.broken("a string is not closed")
	}
	r.at = end + 1
	text, ok := unescape(r.text[start:end])
	if !ok {
		return "", r.broken("a string is not valid JSON text")
	}
	return text, nil
}

// unescape reads what stands between the quotes of a string.
func unescape(raw []byte) (string, bool) {
	if !utf8.Valid(raw) {
		return "", false
	}
	var text strings.Builder
	text.Grow(len(raw))
	for at := 0; at < len(raw); at++ {
		char := raw[at]
		if char < ' ' {
			return "", false
		}
		if char != '\\' {
			text.WriteByte(char)
			continue
		}
		at++
		switch raw[at] {
		case '"', '\\', '/':
			text.WriteByte(raw[at])
		case 'b':
			text.WriteByte('\b')
		case 'f':
			text.WriteByte('\f')
		case 'n':
			text.WriteByte('\n')
		case 'r':
			text.WriteByte('\r')
		case 't':
			text.WriteByte('\t')
		case 'u':
			unit, ok := codeUnit(raw[at+1:])
			at += 4
			if ok && utf16.IsSurrogate(unit) {
				// Two of them make one character, one alone makes none.
				var low rune
				if at+2 < len(raw) && raw[at+1] == '\\' && raw[at+2] == 'u' {
					low, _ = codeUnit(raw[at+3:])
				}
				at += 6
				unit = utf16.DecodeRune(unit, low)
				ok = unit != utf8.RuneError
			}
			if !ok {
				return "", false
			}
			text.WriteRune(unit)
		default:
			return "", false
		}
	}
	return text.String(), true
}

// codeUnit reads the four hexadecimal digits after `\u`.
func codeUnit(raw []byte) (rune, bool) {
	if len(raw) < 4 {
		return 0, false
	}
	unit := rune(0)
	for _, char := range raw[:4] {
		switch {
		case char >= '0' && char <= '9':
			char -= '0'
		case char >= 'a' && char <= 'f':
			char -= 'a' - 10
		case char >= 'A' && char <= 'F':
			char -= 'A' - 10
		default:
			return 0, false
		}
		unit = unit<<4 | rune(char)
	}
	return unit, true
}

func (r *reader) number() (any, error) {
	start := r.at
	for r.at < len(r.text) && strings.IndexByte("0123456789-+.eE", r.text[r.at]) >= 0 {
		r.at++
	}
	text := string(r.text[start:r.at])
	form := formOf(text)
	if form == noNumber {
		return nil, r.broken("a number is not valid JSON")
	}
	if form == integerForm && text != "-0" {
		number, err := strconv.ParseInt(text, 10, 64)
		if err != nil || number > maxSafeInteger || number < -maxSafeInteger {
			return nil, r.path.fail(KindShape, `an integer beyond +-(2^53-1) is written as text: {"$i64": "..."} or {"$u64": "..."}`)
		}
		return number, nil
	}
	number, err := strconv.ParseFloat(text, 64)
	if err != nil {
		return nil, r.path.fail(KindShape, "a number is beyond the range of a 64-bit float")
	}
	if number == math.Trunc(number) {
		return whole(number), nil
	}
	return number, nil
}

type numberForm uint8

const (
	noNumber numberForm = iota
	integerForm
	// floatForm has a fraction or an exponent.
	floatForm
)

// formOf reads the grammar of a JSON number.
func formOf(text string) numberForm {
	form := integerForm
	mantissa, exponent := strings.TrimPrefix(text, "-"), ""
	if at := strings.IndexAny(mantissa, "eE"); at >= 0 {
		mantissa, exponent = mantissa[:at], mantissa[at+1:]
		if exponent != "" && (exponent[0] == '+' || exponent[0] == '-') {
			exponent = exponent[1:]
		}
		if !areDigits(exponent) {
			return noNumber
		}
		form = floatForm
	}
	integer, fraction, split := strings.Cut(mantissa, ".")
	if split {
		if !areDigits(fraction) {
			return noNumber
		}
		form = floatForm
	}
	if !areDigits(integer) || len(integer) > 1 && integer[0] == '0' {
		return noNumber
	}
	return form
}

func areDigits(text string) bool {
	for _, char := range []byte(text) {
		if char < '0' || char > '9' {
			return false
		}
	}
	return text != ""
}
