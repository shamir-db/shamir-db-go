package tree

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"math/big"
	"reflect"
	"strings"
	"testing"

	"github.com/shamir-db/shamir-db-go/value"
)

func refused(t *testing.T, err error, kind Kind, path, words string) {
	t.Helper()
	var refusal *Error
	if !errors.As(err, &refusal) {
		t.Errorf("got %v, want a refusal at %s with %q", err, path, words)
		return
	}
	if refusal.Kind != kind || refusal.Path != path || !strings.Contains(refusal.Message, words) {
		t.Errorf("got kind %d, %v, want kind %d at %s with %q", refusal.Kind, err, kind, path, words)
	}
}

func object(pairs ...any) value.Object {
	members := value.Object{}
	for i := 0; i < len(pairs); i += 2 {
		members = append(members, value.Member{Name: pairs[i].(string), Value: pairs[i+1]})
	}
	return members
}

func TestTextThatIsNotJSON(t *testing.T) {
	for _, test := range []struct{ text, path, words string }{
		{"", "$", "byte 0: expected a value"},
		{"  ", "$", "byte 2: expected a value"},
		{"{", "$", "byte 1: expected a member name"},
		{"[1,]", "$[1]", "byte 3: expected a value"},
		{"[1 2]", "$", "byte 3: expected `,` or `]`"},
		{`{"op": "ping",}`, "$", "byte 14: expected a member name"},
		{`{"op": "ping"} x`, "$", "byte 15: expected the end"},
		{`{"op" "ping"}`, "$", "byte 6: expected `:`"},
		{`{"op": 1 "x": 1}`, "$", "expected `,` or `}`"},
		{`{op: "ping"}`, "$", "expected a member name"},
		{`{"op": 'ping'}`, "$.op", "expected a value"},
		{`{"op": "pi`, "$.op", "a string is not closed"},
		{`{"op": "pi\"`, "$.op", "a string is not closed"},
		{`{"a": {"b c": [0, "\ud800"]}}`, `$.a["b c"][1]`, "not valid JSON text"},
		{`"\udc00"`, "$", "not valid JSON text"},
		{`"\ud83dx"`, "$", "not valid JSON text"},
		{`"\ud83d\n"`, "$", "not valid JSON text"},
		{`"\ud83d\u0041"`, "$", "not valid JSON text"},
		{`"\ud83d\u"`, "$", "not valid JSON text"},
		{`"\u12"`, "$", "not valid JSON text"},
		{`"\u12g4"`, "$", "not valid JSON text"},
		{`"\x"`, "$", "not valid JSON text"},
		{"\"a\nb\"", "$", "not valid JSON text"},
		{"\"a\x00b\"", "$", "not valid JSON text"},
		{"\"\xff\"", "$", "not valid JSON text"},
		{`{"op": 01}`, "$.op", "a number is not valid JSON"},
		{`{"op": 1.}`, "$.op", "a number is not valid JSON"},
		{`{"op": .5}`, "$.op", "expected a value"},
		{`{"op": +1}`, "$.op", "expected a value"},
		{`-`, "$", "a number is not valid JSON"},
		{`1e`, "$", "a number is not valid JSON"},
		{`1e+`, "$", "a number is not valid JSON"},
		{`1-2`, "$", "a number is not valid JSON"},
		{`1.2.3`, "$", "a number is not valid JSON"},
		{`{"op": nul}`, "$.op", "expected a value"},
		{`{"op": NaN}`, "$.op", "expected a value"},
		{"\ufeff{}", "$", "byte 0: expected a value"},
		{"\x00", "$", "expected a value"},
	} {
		_, err := Parse([]byte(test.text))
		refused(t, err, KindJSON, test.path, test.words)
	}
}

func TestTextThatIsJSON(t *testing.T) {
	for text, want := range map[string]any{
		" null ":                     nil,
		"true":                       true,
		"\t[ false , [ ] , { } ]\n":  []any{false, []any{}, value.Object{}},
		"0":                          int64(0),
		"-9007199254740991":          int64(-maxSafeInteger),
		"9007199254740991":           int64(maxSafeInteger),
		"-1.5e-3":                    -0.0015,
		"0.1":                        0.1,
		"5.0":                        whole(5),
		"1E3":                        whole(1000),
		"1e-400":                     whole(0),
		`"\"\\\/\b\f\n\r\t"`:         "\"\\/\b\f\n\r\t",
		`"\u00e9\uD83D\ude00\uFFFD"`: "\u00e9\U0001F600\uFFFD",
		"\"\u05d0\U0001F600\x7f\"":   "\u05d0\U0001F600\x7f",
		`{"b": 1, "a": {"": [2]}}`:   object("b", int64(1), "a", object("", []any{int64(2)})),
	} {
		got, err := Parse([]byte(text))
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("%s: got %#v, %v, want %#v", text, got, err, want)
		}
	}
	zero, err := Parse([]byte("-0"))
	if number, ok := zero.(whole); err != nil || !ok || !math.Signbit(float64(number)) {
		t.Errorf("-0: got %#v, %v", zero, err)
	}
}

func TestNumbersThatDoNotFit(t *testing.T) {
	for _, test := range []struct{ text, path, words string }{
		{`{"n": 9007199254740992}`, "$.n", "$i64"},
		{`{"n": -9007199254740992}`, "$.n", "$i64"},
		{`{"n": 123456789012345678901234567890}`, "$.n", "$u64"},
		{`[1e999]`, "$[0]", "beyond the range"},
	} {
		_, err := Parse([]byte(test.text))
		refused(t, err, KindShape, test.path, test.words)
	}
}

func TestMemberGivenTwice(t *testing.T) {
	_, err := Parse([]byte(`{"a": [{"op": 1, "op": 2}]}`))
	refused(t, err, KindShape, "$.a[0].op", "given twice")
	// An escaped name is the same name.
	_, err = Parse([]byte(`{"op": 1, "\u006fp": 2}`))
	refused(t, err, KindShape, "$.op", "given twice")
	var many []string
	for i := range 20 {
		many = append(many, fmt.Sprintf(`"f%d": 1`, i))
	}
	_, err = Parse([]byte("{" + strings.Join(many, ", ") + `, "f3": 2}`))
	refused(t, err, KindShape, "$.f3", "given twice")
	if _, err = Parse([]byte("{" + strings.Join(many, ", ") + "}")); err != nil {
		t.Error(err)
	}
}

func TestLimitsOfAText(t *testing.T) {
	_, err := Parse(bytes.Repeat([]byte{' '}, MaxBytes+1))
	refused(t, err, KindLimit, "$", "at most 16777216 bytes")
	for _, nest := range [][2]string{{"[", "]"}, {`{"x":`, "}"}} {
		nested := func(depth int) []byte {
			return []byte(strings.Repeat(nest[0], depth) + "1" + strings.Repeat(nest[1], depth))
		}
		if _, err := Parse(nested(maxDepth)); err != nil {
			t.Error(err)
		}
		var refusal *Error
		for _, text := range [][]byte{nested(maxDepth + 1), nested(100_000), []byte(strings.Repeat(nest[0], 100_000))} {
			if _, err := Parse(text); !errors.As(err, &refusal) || refusal.Kind != KindLimit || !strings.Contains(refusal.Message, "256 levels") {
				t.Errorf("a text that is too deep: %v", err)
			}
		}
	}
	// The array counts too.
	full := "[" + strings.Repeat("1,", maxValues-2) + "1]"
	if _, err := Parse([]byte(full)); err != nil {
		t.Error(err)
	}
	_, err = Parse([]byte("[1," + full[1:]))
	refused(t, err, KindLimit, fmt.Sprintf("$[%d]", maxValues-1), "at most 2097152 values")
}

func TestPlaces(t *testing.T) {
	long := strings.Repeat("\u05d0", 65)
	var root *Place
	for want, at := range map[string]*Place{
		"$":                                    root,
		"$.a-b_$@9[7]":                         root.Key("a-b_$@9").Index(7),
		`$["two words"][""]["\"\n"]`:           root.Key("two words").Key("").Key("\"\n"),
		`$["` + long[:128] + `..."]`:           root.Key(long),
		"$." + strings.Repeat("n", 64) + "...": root.Key(strings.Repeat("n", 1000)),
	} {
		refused(t, at.Refuse("%s here", "no"), KindShape, want, "no here")
	}
	if text := Quote(long[:128]); text != `"`+long[:128]+`"` {
		t.Errorf("64 characters were cut: %s", text)
	}
	if text := (&Error{Path: "$.a", Message: "no"}).Error(); text != "named: $.a: no" {
		t.Errorf("got %q", text)
	}
}

func bigInt(text string) *big.Int {
	number, _ := new(big.Int).SetString(text, 10)
	return number
}

// A tag and the Go value that it stands for give the same view.
func TestTagsAndGoValues(t *testing.T) {
	const huge = "1208925819614629174706176"
	for _, test := range []struct {
		text string
		node any
		want View
	}{
		{"null", nil, View{Kind: Null}},
		{"true", true, View{Kind: Bool, Bool: true}},
		{"5", int64(5), View{Kind: Int, Int: 5}},
		{`{"$i64": "-9223372036854775808"}`, int64(math.MinInt64), View{Kind: Int, Int: math.MinInt64}},
		{`{"$i64": "5"}`, uint64(5), View{Kind: Int, Int: 5}},
		{`{"$u64": "9223372036854775807"}`, uint64(math.MaxInt64), View{Kind: Int, Int: math.MaxInt64}},
		{`{"$u64": "18446744073709551615"}`, uint64(math.MaxUint64), View{Kind: Uint, Uint: math.MaxUint64}},
		{`{"$big": "-7"}`, bigInt("-7"), View{Kind: Int, Int: -7}},
		{`{"$big": "9223372036854775808"}`, *bigInt("9223372036854775808"), View{Kind: Uint, Uint: 1 << 63}},
		{`{"$big": "` + huge + `"}`, bigInt(huge), View{Kind: Big, Text: huge}},
		{`{"$dec": "-0.10"}`, value.Decimal("-0.10"), View{Kind: Decimal, Text: "-0.10"}},
		{`{"$f64": "5"}`, 5.0, View{Kind: Float, Float: 5}},
		{"1.5", 1.5, View{Kind: Float, Float: 1.5}},
		{`{"$f64": "1e3"}`, 1e3, View{Kind: Float, Float: 1000}},
		{`{"$f64": "Infinity"}`, math.Inf(1), View{Kind: Float, Float: math.Inf(1)}},
		{`{"$f64": "-Infinity"}`, math.Inf(-1), View{Kind: Float, Float: math.Inf(-1)}},
		{`"a"`, "a", View{Kind: Text, Text: "a"}},
		{`"1111111111111112"`, value.RecordID{15: 1}, View{Kind: Text, Text: "1111111111111112"}},
		{`{"$bin": ""}`, []byte{}, View{Kind: Bytes, Bytes: []byte{}}},
		{`{"$bin": "-_8"}`, []byte{0xfb, 0xff}, View{Kind: Bytes, Bytes: []byte{0xfb, 0xff}}},
		{"[1]", value.List{int64(1)}, View{Kind: List, Items: []any{int64(1)}}},
		{`{"$set": [1]}`, value.Set{int64(1)}, View{Kind: Set, Items: []any{int64(1)}}},
	} {
		parsed, err := Parse([]byte(test.text))
		if err != nil {
			t.Error(err)
			continue
		}
		if err := Check(test.node); err != nil {
			t.Error(err)
		}
		for _, node := range []any{parsed, test.node} {
			if got, err := Look(node, nil); err != nil || !reflect.DeepEqual(got, test.want) {
				t.Errorf("%s as %T: got %+v, %v, want %+v", test.text, node, got, err, test.want)
			}
		}
	}
	for _, node := range []any{object("$f64", "NaN"), math.NaN()} {
		if got, err := Look(node, nil); err != nil || got.Kind != Float || !math.IsNaN(got.Float) || got.IsFinite() {
			t.Errorf("NaN: got %+v, %v", got, err)
		}
	}
	if got, err := Look(whole(5), nil); err != nil || got.Kind != Whole || got.Float != 5 {
		t.Errorf("5.0: got %+v, %v", got, err)
	}
}

func TestMapsAndObjects(t *testing.T) {
	names := func(m Members) (names []string) {
		for name := range m.All() {
			names = append(names, name)
		}
		return names
	}
	for _, test := range []struct {
		node  any
		kind  ViewKind
		names []string
		path  string
	}{
		{object("$map", object("$fn", int64(1))), Map, []string{"$fn"}, "$.x.$map"},
		{map[string]any{"b": nil, "$fn": nil}, Map, []string{"$fn", "b"}, "$.x"},
		{map[string]any{"$i64": "5"}, Map, []string{"$i64"}, "$.x"},
		{object("$fn", "NOW"), Object, []string{"$fn"}, "$.x"},
		{object("$weight", int64(1)), Object, []string{"$weight"}, "$.x"},
		{object("$i64", "5", "$u64", "5"), Object, []string{"$i64", "$u64"}, "$.x"},
		{object(), Object, nil, "$.x"},
	} {
		view, err := Look(test.node, (*Place)(nil).Key("x"))
		if err != nil || view.Kind != test.kind || !reflect.DeepEqual(names(view.Members), test.names) {
			t.Errorf("%v: got %+v, %v", test.node, view, err)
			continue
		}
		refused(t, view.At.Refuse("here"), KindShape, test.path, "here")
	}
}

func TestTagsThatAreWrong(t *testing.T) {
	for text, words := range map[string]string{
		`{"$i64": 5}`:                      "$i64 takes a text, not a number",
		`{"$bin": null}`:                   "$bin takes a text, not null",
		`{"$i64": "05"}`:                   `the text of $i64 is not a decimal integer`,
		`{"$i64": "-0"}`:                   "decimal integer",
		`{"$i64": "+5"}`:                   "decimal integer",
		`{"$i64": "5.0"}`:                  "decimal integer",
		`{"$i64": " 5"}`:                   "decimal integer",
		`{"$i64": "9223372036854775808"}`:  "out of range for i64",
		`{"$i64": "-9223372036854775809"}`: "out of range for i64",
		`{"$u64": "18446744073709551616"}`: "out of range for u64",
		`{"$u64": "-1"}`:                   "out of range for u64",
		`{"$big": "1e5"}`:                  "decimal integer",
		`{"$dec": "1e5"}`:                  "decimal number",
		`{"$dec": ".5"}`:                   "decimal number",
		`{"$dec": "+1.5"}`:                 "decimal number",
		`{"$f64": "inf"}`:                  "64-bit float",
		`{"$f64": "1e999"}`:                "64-bit float",
		`{"$f64": "0x1p4"}`:                "64-bit float",
		`{"$f64": "1_0"}`:                  "64-bit float",
		`{"$bin": "AQ=="}`:                 "base64url",
		`{"$bin": "AR"}`:                   "base64url",
		`{"$bin": "A"}`:                    "base64url",
		`{"$bin": "A+"}`:                   "base64url",
		`{"$bin": "AQ\nID"}`:               "base64url",
		`{"$set": 1}`:                      "$set takes an array, not a number",
		`{"$map": 1}`:                      "$map takes an object, not a number",
	} {
		node, err := Parse([]byte(text))
		if err != nil {
			t.Error(err)
			continue
		}
		_, err = Look(node, (*Place)(nil).Index(0))
		refused(t, err, KindShape, "$[0]", words)
	}
	_, err := Look(value.Decimal("1e5"), nil)
	refused(t, err, KindShape, "$", "decimal number")
	_, err = Look(int(5), nil)
	refused(t, err, KindShape, "$", "the Go type int")
}

func TestCheckOfAGoTree(t *testing.T) {
	good := object("a", []any{nil, true, int64(1), uint64(1), 1.5, "x", []byte{1}, *bigInt("1"), bigInt("1"), value.Decimal("1"), value.RecordID{}},
		"b", value.List{value.Set{map[string]any{"k": value.Object{}}}})
	if err := Check(good); err != nil {
		t.Error(err)
	}
	cycle := map[string]any{}
	cycle["again"] = cycle
	doubled := any(int64(1))
	for range 40 {
		doubled = []any{doubled, doubled}
	}
	nested := func(depth int, inner any) any {
		for range depth {
			inner = []any{inner}
		}
		return inner
	}
	for _, node := range []any{nested(maxDepth, int64(1)), nested(maxDepth-1, []any{}), nested(maxDepth-1, value.Object{})} {
		if err := Check(node); err != nil {
			t.Error(err)
		}
	}
	for _, test := range []struct {
		node        any
		kind        Kind
		path, words string
	}{
		{int(1), KindShape, "$", "the Go type int"},
		{object("a", []any{float32(1)}), KindShape, "$.a[0]", "the Go type float32"},
		{object("a", (*big.Int)(nil)), KindShape, "$.a", "no form"},
		{value.List{value.FieldMap{}}, KindShape, "$[0]", "FieldMap"},
		{map[string]any{"a": whole(1), "b": struct{}{}}, KindShape, "$.a", "no form"},
		{value.Set{"\xff"}, KindShape, "$[0]", "UTF-8"},
		{map[string]any{"\xff": nil}, KindShape, "$", "UTF-8"},
		{object("\xff", nil), KindShape, "$", "UTF-8"},
		{[]any{object("a", nil, "b", nil, "a", nil)}, KindShape, "$[0].a", "given twice"},
		{doubled, KindLimit, "", "values"},
		{cycle, KindLimit, "", "256 levels"},
		{nested(maxDepth+1, int64(1)), KindLimit, "", "256 levels"},
		{nested(maxDepth, []any{}), KindLimit, "", "256 levels"},
	} {
		err := Check(test.node)
		var refusal *Error
		if test.path == "" && errors.As(err, &refusal) {
			test.path = refusal.Path
		}
		refused(t, err, test.kind, test.path, test.words)
	}
}

func TestMembers(t *testing.T) {
	node := object("a", int64(1), "b", int64(2), "c", nil)
	m, ok := MembersOf(node)
	if !ok || m.Len() != 3 || !m.Has("c") || m.Has("d") {
		t.Errorf("not the members: %+v", m)
	}
	same, _ := MembersOf(node)
	part, _ := MembersOf(node[:1])
	if m.Identity() != same.Without("a").Identity() || m.Identity() == part.Identity() {
		t.Error("an object is not told by its identity")
	}
	if _, _, single := m.Single(); single {
		t.Error("three members are no single one")
	}
	rest := m.Without("a").Without("c")
	if name, inner, single := rest.Single(); !single || name != "b" || inner != int64(2) || m.Len() != 3 {
		t.Errorf("not the member that is left: %+v", rest)
	}
	if _, found := rest.Get("a"); found {
		t.Error("a hidden member was found")
	}
	if inner, found := Get(node, "b"); !found || inner != int64(2) {
		t.Error("a member was not found")
	}
	for _, other := range []any{nil, "b", []any{node}, map[string]any{"b": int64(2)}} {
		if _, found := Get(other, "b"); found {
			t.Errorf("%T has a member", other)
		}
		if members, ok := MembersOf(other); ok || members.Identity() != (Identity{}) {
			t.Errorf("%T is an object", other)
		}
	}
}

// FuzzJSON compares the reader with that of the standard library, which takes more:
// members given twice, lone surrogates, any size of a number.
func FuzzJSON(f *testing.F) {
	for _, seed := range []string{
		`{"op": "ping"}`, `[1, -0, 5.0, 1e3, 0.25, 9007199254740991]`, `"\ud83d\ude00\u00e9\\"`, `{"a": {"b": [null, true, false]}}`,
		`{"$i64": "-5"}`, `{"a": 1, "a": 2}`, `"\ud800"`, `[[[[`, `{"":""}`, "\"\xff\"", `1e999`,
	} {
		f.Add([]byte(seed))
	}
	f.Fuzz(func(t *testing.T, text []byte) {
		parsed, err := Parse(text)
		if err != nil {
			var refusal *Error
			if !errors.As(err, &refusal) || refusal.Path == "" || refusal.Message == "" {
				t.Fatalf("no refusal: %v", err)
			}
			if refusal.Kind == KindJSON && json.Valid(text) && !strings.Contains(refusal.Message, "string") {
				t.Fatalf("%q is refused: %v", text, err)
			}
			return
		}
		decoder := json.NewDecoder(bytes.NewReader(text))
		decoder.UseNumber()
		var other any
		if err := decoder.Decode(&other); err != nil {
			t.Fatalf("%q was accepted: %v", text, err)
		}
		if !agree(parsed, other) {
			t.Fatalf("%q was read as %#v, not %#v", text, parsed, other)
		}
	})
}

func agree(node, other any) bool {
	switch node := node.(type) {
	case int64:
		number, ok := other.(json.Number)
		return ok && number.String() == fmt.Sprint(node)
	case float64:
		return sameFloat(node, other)
	case whole:
		return sameFloat(float64(node), other)
	case []any:
		items, ok := other.([]any)
		if !ok || len(items) != len(node) {
			return false
		}
		for i := range node {
			if !agree(node[i], items[i]) {
				return false
			}
		}
		return true
	case value.Object:
		members, ok := other.(map[string]any)
		if !ok || len(members) != len(node) {
			return false
		}
		for _, member := range node {
			if inner, found := members[member.Name]; !found || !agree(member.Value, inner) {
				return false
			}
		}
		return true
	default:
		return node == other
	}
}

func sameFloat(number float64, other any) bool {
	text, ok := other.(json.Number)
	if !ok {
		return false
	}
	parsed, err := text.Float64()
	return err == nil && parsed == number
}
