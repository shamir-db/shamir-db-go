package named_test

import (
	"bytes"
	"errors"
	"math"
	"math/big"
	"strings"
	"testing"

	"github.com/shamir-db/shamir-db-go/internal/named"
	"github.com/shamir-db/shamir-db-go/internal/named/tree"
	"github.com/shamir-db/shamir-db-go/value"
)

func write(t *testing.T, root any) string {
	t.Helper()
	text, err := tree.Write(root)
	if err != nil {
		t.Fatal(err)
	}
	return string(text)
}

func TestWriteValues(t *testing.T) {
	beyond := new(big.Int).Lsh(big.NewInt(1), 80)
	for _, row := range []struct {
		node any
		want string
	}{
		{nil, `null`},
		{true, `true`},
		{false, `false`},
		{int64(0), `0`},
		{int64(-7), `-7`},
		{int64(1<<53 - 1), `9007199254740991`},
		{int64(1 << 53), `{"$i64":"9007199254740992"}`},
		{int64(math.MinInt64), `{"$i64":"-9223372036854775808"}`},
		{uint64(7), `7`},
		{uint64(math.MaxInt64), `{"$i64":"9223372036854775807"}`},
		{uint64(math.MaxInt64) + 1, `{"$u64":"9223372036854775808"}`},
		{*big.NewInt(-7), `-7`},
		{big.NewInt(math.MaxInt64), `{"$i64":"9223372036854775807"}`},
		{new(big.Int).SetUint64(math.MaxUint64), `{"$u64":"18446744073709551615"}`},
		{beyond, `{"$big":"1208925819614629174706176"}`},
		{1.5, `1.5`},
		{-0.1, `-0.1`},
		{1e-6, `0.000001`},
		{1.5e-7, `1.5e-7`},
		{1.5e-10, `1.5e-10`},
		{5e-324, `5e-324`},
		{5.0, `{"$f64":"5"}`},
		{1e20, `{"$f64":"100000000000000000000"}`},
		{1e21, `{"$f64":"1e+21"}`},
		{math.MaxFloat64, `{"$f64":"1.7976931348623157e+308"}`},
		{0.0, `{"$f64":"0"}`},
		{math.Copysign(0, -1), `{"$f64":"-0"}`},
		{math.NaN(), `{"$f64":"NaN"}`},
		{math.Inf(1), `{"$f64":"Infinity"}`},
		{math.Inf(-1), `{"$f64":"-Infinity"}`},
		{value.Decimal("0.10"), `{"$dec":"0.10"}`},
		{[]byte{}, `{"$bin":""}`},
		{[]byte{0xfa, 0xfb, 0xfc, 0xfd}, `{"$bin":"-vv8_Q"}`},
		{value.RecordID{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16}, `"8DfbjXLth7APvt3qQPgtf"`},
		{"\" \\ / \b\f\n\r\t \x00\x1f\x7f <&> \u2028 Ада \U0001f600", `"\" \\ / \b\f\n\r\t \u0000\u001f` + "\x7f <&> \u2028 Ада \U0001f600" + `"`},
		{[]any{}, `[]`},
		{value.List{int64(1), nil}, `[1,null]`},
		{tree.SetValue{int64(1), "x"}, `{"$set":[1,"x"]}`},
		{value.Object{}, `{}`},
		{value.Object{{Name: "$fn", Value: "NOW"}}, `{"$fn":"NOW"}`},
		{map[string]any{"b": int64(1), "a": int64(2)}, `{"a":2,"b":1}`},
		{map[string]any{}, `{}`},
		{map[string]any{"$fn": "NOW"}, `{"$map":{"$fn":"NOW"}}`},
		{map[string]any{"$ref": "a", "b": nil}, `{"$ref":"a","b":null}`},
	} {
		text := write(t, row.node)
		if text != row.want {
			t.Errorf("%v: got %s, want %s", row.node, text, row.want)
			continue
		}
		// The text means what the tree means.
		parsed, err := tree.Parse([]byte(text))
		if err != nil {
			t.Errorf("%s: %v", text, err)
			continue
		}
		if again := write(t, parsed); again != text {
			t.Errorf("%s was read and written as %s", text, again)
		}
	}
}

func TestUserMaps(t *testing.T) {
	for want, names := range map[string]string{
		"":           "",
		"a":          "a",
		"a b":        "a b",
		"$map: $x":   "$x",
		"$x a":       "$x a",
		"$ref $i64":  "$ref $i64",
		"$map: $ref": "$ref",
		"$map: $map": "$map",
		// Any of these six makes an expression, whatever stands beside it.
		"$map: a $fn":    "a $fn",
		"$map: $query a": "$query a",
		"$map: a $expr":  "a $expr",
		"$map: a $cond":  "a $cond",
		"$map: a $param": "a $param",
		"$map: a $event": "a $event",
	} {
		var entries value.Object
		for _, name := range strings.Fields(names) {
			entries = append(entries, value.Member{Name: name})
		}
		made := tree.UserMap(entries)
		got := ""
		if members, _ := tree.MembersOf(made); members.Len() == 1 && len(entries) > 0 {
			if name, inner, _ := members.Single(); name == "$map" && inner != nil {
				got, made = "$map: ", inner.(value.Object)
			}
		}
		var kept []string
		for _, member := range made {
			kept = append(kept, member.Name)
		}
		if got += strings.Join(kept, " "); got != want {
			t.Errorf("%q: got %q, want %q", names, got, want)
		}
	}
}

// Every request of the cases gives the same bytes after it was written.
func TestWriteRequests(t *testing.T) {
	names := dictionaries()
	for _, c := range loadCases(t) {
		t.Run(c.kind+"/"+c.name, func(t *testing.T) {
			root, err := goTree(c.request())
			if err != nil {
				t.Fatal(err)
			}
			got, want := encode(t, write(t, root), names), encode(t, c.request(), names)
			if !bytes.Equal(got, want) {
				t.Errorf("got %x, want %x", got, want)
			}
		})
	}
}

func TestRefusedTrees(t *testing.T) {
	deep := any(nil)
	for range 257 {
		deep = []any{deep}
	}
	long := strings.Repeat("x", tree.MaxBytes/2)
	for name, row := range map[string]struct {
		node any
		kind named.Kind
		path string
	}{
		"Go type":        {5, named.KindShape, "$"},
		"no UTF-8":       {"\xff", named.KindShape, "$"},
		"name twice":     {value.Object{{Name: "a"}, {Name: "a"}}, named.KindShape, "$.a"},
		"too deep":       {deep, named.KindLimit, "$" + strings.Repeat("[0]", 256)},
		"too many bytes": {[]any{long, long}, named.KindLimit, "$"},
	} {
		_, err := tree.Write(row.node)
		var refused *named.Error
		if !errors.As(err, &refused) || refused.Kind != row.kind || refused.Path != row.path {
			t.Errorf("%s: got %v", name, err)
		}
	}
}
