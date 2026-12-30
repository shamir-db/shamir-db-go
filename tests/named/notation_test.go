package named_test

import (
	"encoding/hex"
	"fmt"
	"math/big"
	"strconv"
	"strings"
	"testing"

	"github.com/shamir-db/shamir-db-go/internal/ids"
	"github.com/shamir-db/shamir-db-go/internal/msgpack"
)

// notation reads the trees of testdata/cases; testCase describes them. The first error
// ends the reading.
type notation struct {
	rest string
	err  error
}

func parseNotation(text string) (any, error) {
	n := notation{rest: text}
	node := n.value()
	if n.skip(); n.err == nil && n.rest != "" {
		n.fail("the end")
	}
	return node, n.err
}

func (n *notation) fail(expected string) {
	if n.err == nil {
		n.err = fmt.Errorf("expected %s at %.40q", expected, n.rest)
	}
}

// skip leaves out spaces; commas say nothing.
func (n *notation) skip() { n.rest = strings.TrimLeft(n.rest, " \n,") }

func (n *notation) eat(word string) bool {
	n.skip()
	rest, found := strings.CutPrefix(n.rest, word)
	if found {
		n.rest = rest
	}
	return found
}

// until takes what stands before the end.
func (n *notation) until(end string) string {
	text, rest, found := strings.Cut(n.rest, end)
	if !found {
		n.fail(end)
	}
	n.rest = rest
	return text
}

func (n *notation) value() any {
	switch {
	case n.eat("nil"):
		return nil
	case n.eat("true"):
		return true
	case n.eat("false"):
		return false
	case n.eat("f64("):
		return n.float(64)
	case n.eat("f32("):
		return float32(n.float(32))
	case n.eat("h'"):
		data, err := hex.DecodeString(n.until("'"))
		if err != nil {
			n.fail("hexadecimal digits")
		}
		return data
	case n.eat("bin("):
		return n.packed()
	case n.eat("ext1("):
		return msgpack.Ext{Type: 1, Data: n.packed()}
	case n.eat("["):
		items := []any{}
		for n.err == nil && !n.eat("]") {
			items = append(items, n.value())
		}
		return items
	case n.eat("{"):
		entries := msgpack.Map{}
		for n.err == nil && !n.eat("}") {
			key := n.key()
			entries = append(entries, msgpack.Entry{Key: key, Value: n.value()})
		}
		return entries
	case strings.HasPrefix(n.rest, `"`):
		quoted, err := strconv.QuotedPrefix(n.rest)
		text, unquoteErr := strconv.Unquote(quoted)
		if err != nil || unquoteErr != nil {
			n.fail("a text")
		}
		n.rest = n.rest[len(quoted):]
		return text
	}
	return n.integer()
}

func (n *notation) float(bits int) float64 {
	number, err := strconv.ParseFloat(n.until(")"), bits)
	if err != nil {
		n.fail("a number")
	}
	return number
}

func (n *notation) packed() []byte {
	inner := n.value()
	if !n.eat(")") {
		n.fail("`)`")
	}
	if n.err != nil {
		return nil
	}
	var data []byte
	data, n.err = msgpack.Encode(inner)
	return data
}

func (n *notation) key() any {
	isField := n.eat("#")
	number := n.integer()
	if !n.eat(":") {
		n.fail("`:`")
	}
	if id, ok := number.(uint64); ok && isField {
		return ids.FieldKey(id)
	}
	return number
}

func (n *notation) integer() any {
	end := strings.IndexFunc(n.rest, func(char rune) bool { return char != '-' && (char < '0' || char > '9') })
	if end < 0 {
		end = len(n.rest)
	}
	text := n.rest[:end]
	if number, err := strconv.ParseUint(text, 10, 64); err == nil {
		n.rest = n.rest[end:]
		return number
	}
	number, err := strconv.ParseInt(text, 10, 64)
	if err != nil {
		n.fail("a value")
	}
	n.rest = n.rest[end:]
	return number
}

// render writes a tree in the notation. Bytes that hold a map are shown as one.
func render(node any) string {
	switch node := node.(type) {
	case nil:
		return "nil"
	case string:
		return strconv.Quote(node)
	case float32:
		return fmt.Sprintf("f32(%v)", node)
	case float64:
		return fmt.Sprintf("f64(%v)", node)
	case []byte:
		if inner, err := msgpack.Decode(node); err == nil {
			if _, isMap := inner.(msgpack.Map); isMap {
				return "bin(" + render(inner) + ")"
			}
		}
		return "h'" + hex.EncodeToString(node) + "'"
	case msgpack.Ext:
		inner, err := msgpack.Decode(node.Data)
		if err != nil {
			return fmt.Sprintf("ext%d(h'%x')", node.Type, node.Data)
		}
		return fmt.Sprintf("ext%d(%s)", node.Type, render(inner))
	case []any:
		items := make([]string, len(node))
		for i, item := range node {
			items[i] = render(item)
		}
		return "[" + strings.Join(items, ", ") + "]"
	case msgpack.Map:
		entries := make([]string, len(node))
		for i, entry := range node {
			key := render(entry.Key)
			if data, isField := entry.Key.([]byte); isField {
				id, _ := ids.ParseFieldKey(data)
				key = fmt.Sprintf("#%d", id)
			}
			entries[i] = key + ": " + render(entry.Value)
		}
		return "{" + strings.Join(entries, ", ") + "}"
	default:
		return fmt.Sprint(node)
	}
}

func TestNotation(t *testing.T) {
	const text = `{0: [nil, true, false, -5, 18446744073709551615, f64(0.5), f32(1.5), "a \"b\"", h'00ff'], 1: bin({#300: ext1({12: {0: 1}})}), 2: {}}`
	node, err := parseNotation(text)
	if err != nil {
		t.Fatal(err)
	}
	if got := render(node); got != text {
		t.Errorf("got  %s\nwant %s", got, text)
	}
	for _, wrong := range []string{"", "{", "[1", "{1 2}", "{x: 1}", "h'0", "h'0x'", "f64(x)", "bin(1", `"a`, "1 2", "-"} {
		if node, err := parseNotation(wrong); err == nil {
			t.Errorf("%q was read as %v", wrong, node)
		}
	}
}

func bigInt(text string) *big.Int {
	number, _ := new(big.Int).SetString(text, 10)
	return number
}
