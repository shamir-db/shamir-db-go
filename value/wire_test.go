package value

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"math"
	"math/big"
	"os"
	"reflect"
	"testing"

	"github.com/shamir-db/shamir-db-go/internal/msgpack"
)

func TestExactIntegerAndCompositeRoundTrip(t *testing.T) {
	maxUint := new(big.Int).SetUint64(math.MaxUint64)
	input := map[string]any{
		"null":                  nil,
		"bool":                  true,
		"negative":              int64(math.MinInt64),
		"small_unsigned":        uint64(math.MaxInt64),
		"big_unsigned":          maxUint,
		"large_decimal_integer": new(big.Int).Add(maxUint, big.NewInt(1)),
		"fraction":              float64(1.25),
		"not_a_number":          math.NaN(),
		"infinity":              math.Inf(-1),
		"text":                  "plain",
		"bytes":                 []byte{0, 0xff},
		"list":                  List{int64(3), "three"},
		"set":                   Set{"a", int64(2)},
		"nested_fields":         FieldMap{FieldID(2): uint64(1), FieldID(9): "x"},
	}
	wire, schema, err := ToWireWithSchema(input)
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := msgpack.Encode(wire)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := msgpack.Decode(encoded)
	if err != nil {
		t.Fatal(err)
	}
	public, err := FromWireWithSchema(decoded, schema)
	if err != nil {
		t.Fatal(err)
	}
	result := public.(map[string]any)
	if result["negative"] != int64(math.MinInt64) || result["small_unsigned"] != uint64(math.MaxInt64) {
		t.Fatalf("integer type or exactness lost: %#v", result)
	}
	if got, ok := result["big_unsigned"].(*big.Int); !ok || got.Cmp(maxUint) != 0 {
		t.Fatalf("uint64 max = %#v, want *big.Int %s", result["big_unsigned"], maxUint)
	}
	if got, ok := result["large_decimal_integer"].(*big.Int); !ok || got.Cmp(new(big.Int).Add(maxUint, big.NewInt(1))) != 0 {
		t.Fatalf("large integer = %#v, want exact *big.Int", result["large_decimal_integer"])
	}
	if !math.IsNaN(result["not_a_number"].(float64)) || !math.IsInf(result["infinity"].(float64), -1) {
		t.Fatal("non-finite float did not round trip")
	}
	if !reflect.DeepEqual(result["bytes"], []byte{0, 0xff}) {
		t.Fatalf("bytes = %#v", result["bytes"])
	}
	if got, ok := result["set"].(Set); !ok || !reflect.DeepEqual(got, input["set"]) {
		t.Fatalf("set round trip = %#v (%T), want %#v (Set)", result["set"], result["set"], input["set"])
	}
	if !reflect.DeepEqual(result["nested_fields"], input["nested_fields"]) {
		t.Fatalf("field map = %#v, want %#v", result["nested_fields"], input["nested_fields"])
	}
}

func TestExactDecimalAndRecordID(t *testing.T) {
	for _, text := range []string{"0", "1", "0.000000001", "999999999999.999999999", "-123.456", "79228162514264337593543950335"} {
		decimal, err := ParseDecimal(text)
		if err != nil {
			t.Fatalf("ParseDecimal(%q): %v", text, err)
		}
		wire, err := ToWire(decimal)
		if err != nil || wire != text {
			t.Fatalf("decimal %q wire = %#v, %v", text, wire, err)
		}
		decoded, err := DecimalFromWire(wire)
		if err != nil || decoded != decimal {
			t.Fatalf("decimal %q decode = %q, %v", text, decoded, err)
		}
	}
	decimal, err := ParseDecimal("-12345678901234567890.0000000000000000001e+4")
	if err != nil {
		t.Fatal(err)
	}
	wire, err := ToWire(decimal)
	if err != nil || wire != string(decimal) {
		t.Fatalf("decimal wire = %#v, %v", wire, err)
	}
	if got, err := DecimalFromWire(wire); err != nil || got != decimal {
		t.Fatalf("decimal decode = %q, %v", got, err)
	}
	for _, invalid := range []string{"", ".", "1e", "--2", "1_000"} {
		if _, err := ParseDecimal(invalid); err == nil {
			t.Errorf("ParseDecimal(%q) unexpectedly succeeded", invalid)
		}
	}
	var id RecordID
	for i := range id {
		id[i] = byte(i)
	}
	if wire, err := ToWire(id); err != nil || wire != id.String() {
		t.Fatalf("record id wire = %#v, %v", wire, err)
	}
	decoded, err := RecordIDFromWire(id.String())
	if err != nil || decoded != id {
		t.Fatalf("record id wire decode = %v, %v", decoded, err)
	}
	parsed, err := ParseRecordID(id.String())
	if err != nil || parsed != id {
		t.Fatalf("record id round trip = %v, %v", parsed, err)
	}
	if _, err := ParseRecordID("0OIl"); err == nil {
		t.Fatal("invalid base58 id unexpectedly succeeded")
	}
}

func TestNewRecordID(t *testing.T) {
	first, second := NewRecordID(), NewRecordID()
	if first == second || first == (RecordID{}) {
		t.Errorf("got %s and %s", first, second)
	}
	if again, err := ParseRecordID(first.String()); err != nil || again != first {
		t.Errorf("%s is read as %s, %v", first, again, err)
	}
}

func TestSchemaAwareNestedQueryValueRoundTrip(t *testing.T) {
	maxUint := new(big.Int).SetUint64(math.MaxUint64)
	decimal, err := ParseDecimal("-12345678901234567890.0000000000000000001e+4")
	if err != nil {
		t.Fatal(err)
	}
	var id RecordID
	for i := range id {
		id[i] = byte(15 - i)
	}
	original := map[string]any{
		"set": Set{
			Decimal("12.3400"),
			new(big.Int).Set(maxUint),
			uint64(math.MaxUint64),
			id,
			List{Set{decimal, new(big.Int).Add(maxUint, big.NewInt(1))}},
		},
		"record":     id,
		"decimal":    decimal,
		"big":        new(big.Int).Add(maxUint, big.NewInt(1)),
		"big_small":  big.NewInt(42),
		"big_signed": big.NewInt(-1),
		"u64":        uint64(math.MaxUint64),
	}
	wire, schema, err := ToWireWithSchema(original)
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := msgpack.Encode(wire)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := msgpack.Decode(encoded)
	if err != nil {
		t.Fatal(err)
	}
	got, err := FromWireWithSchema(decoded, schema)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, original) {
		t.Fatalf("schema-aware round trip = %#v, want %#v", got, original)
	}
	reencodedValue, err := ToWire(got)
	if err != nil {
		t.Fatal(err)
	}
	reencoded, err := msgpack.Encode(reencodedValue)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(reencoded, encoded) {
		t.Fatalf("schema-aware re-encode = %x, want %x", reencoded, encoded)
	}
}

func TestFromWirePromotesUnsignedIntegersAndRejectsBadMaps(t *testing.T) {
	for _, test := range []struct {
		wire any
		want any
	}{
		{uint64(9), int64(9)},
		{uint64(math.MaxInt64), int64(math.MaxInt64)},
		{uint64(math.MaxInt64 + 1), new(big.Int).SetUint64(math.MaxInt64 + 1)},
	} {
		got, err := FromWire(test.wire)
		if err != nil {
			t.Fatal(err)
		}
		if want, ok := test.want.(*big.Int); ok {
			if got.(*big.Int).Cmp(want) != 0 {
				t.Fatalf("FromWire(%v) = %v, want %v", test.wire, got, want)
			}
		} else if got != test.want {
			t.Fatalf("FromWire(%v) = %#v, want %#v", test.wire, got, test.want)
		}
	}
	for _, original := range []any{
		new(big.Int).SetUint64(math.MaxInt64),
		new(big.Int).SetUint64(math.MaxInt64 + 1),
		big.NewInt(-1),
		big.NewInt(42),
		*big.NewInt(42),
	} {
		wire, schema, err := ToWireWithSchema(original)
		if err != nil {
			t.Fatal(err)
		}
		decoded, err := FromWireWithSchema(wire, schema)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(decoded, original) {
			t.Fatalf("schema-aware BigInt %T %v decoded as %T %#v", original, original, decoded, decoded)
		}
	}
	invalid := []any{
		msgpack.Map{{Key: []byte{1}, Value: "x"}, {Key: []byte{1}, Value: "y"}},
		msgpack.Map{{Key: []byte{0}, Value: "x"}},
		msgpack.Map{{Key: "name", Value: "x"}, {Key: []byte{3}, Value: "y"}},
		msgpack.Map{{Key: []byte{1, 0}, Value: "x"}},
	}
	for _, wire := range invalid {
		if _, err := FromWire(wire); err == nil {
			t.Errorf("FromWire(%#v) unexpectedly succeeded", wire)
		}
	}
}

// A number has one form, whatever Go type holds it.
func TestBigIntegersHaveTheFormOfTheirNumber(t *testing.T) {
	beyond := new(big.Int).Add(new(big.Int).SetUint64(math.MaxUint64), big.NewInt(1))
	for _, test := range []struct {
		value *big.Int
		want  any
	}{
		{big.NewInt(5), uint64(5)},
		{big.NewInt(-5), int64(-5)},
		{big.NewInt(math.MinInt64), int64(math.MinInt64)},
		{new(big.Int).SetUint64(math.MaxUint64), uint64(math.MaxUint64)},
		{beyond, "18446744073709551616"},
		{new(big.Int).Sub(big.NewInt(math.MinInt64), big.NewInt(1)), "-9223372036854775809"},
	} {
		wire, err := ToWire(test.value)
		if err != nil || wire != test.want {
			t.Errorf("%v became %#v, %v, want %#v", test.value, wire, err, test.want)
		}
		if again, err := FromWireWithSchema(wire, WireSchema{Kind: WireBigIntPointer}); err != nil || again.(*big.Int).Cmp(test.value) != 0 {
			t.Errorf("%v came back as %v, %v", test.value, again, err)
		}
	}
}

func TestRustQueryValueNumericVectors(t *testing.T) {
	const vectorPath = "../testdata/contract/crates/query/shamir-query-types/src/wire/tests/wire_dictionary/vectors/numeric_vectors.json"
	data, err := os.ReadFile(vectorPath)
	if err != nil {
		t.Fatal(err)
	}
	var vectors []struct {
		Name string `json:"name"`
		Type string `json:"type"`
		Kind string `json:"kind"`
		Hex  string `json:"hex"`
	}
	if err := json.Unmarshal(data, &vectors); err != nil {
		t.Fatal(err)
	}
	checked := 0
	for _, vector := range vectors {
		if vector.Type != "QueryValue" || vector.Kind != "accept" {
			continue
		}
		t.Run(vector.Name, func(t *testing.T) {
			wire, err := hex.DecodeString(vector.Hex)
			if err != nil {
				t.Fatal(err)
			}
			decoded, err := msgpack.Decode(wire)
			if err != nil {
				t.Fatalf("decode vector: %v", err)
			}
			public, err := FromWire(decoded)
			if err != nil {
				t.Fatalf("FromWire vector: %v", err)
			}
			if vector.Type == "QueryValue" && vector.Kind == "accept" {
				switch vector.Name {
				case "query-value-null":
					if public != nil {
						t.Fatalf("public value = %#v", public)
					}
				case "query-value-int-one":
					if public != int64(1) {
						t.Fatalf("public value = %#v (%T)", public, public)
					}
				case "query-value-str-k":
					if public != "k" {
						t.Fatalf("public value = %#v", public)
					}
				case "query-value-map-qty":
					if !reflect.DeepEqual(public, map[string]any{"qty": int64(1)}) {
						t.Fatalf("public value = %#v", public)
					}
				case "query-value-bin-010203":
					if !reflect.DeepEqual(public, []byte{1, 2, 3}) {
						t.Fatalf("public value = %#v", public)
					}
				case "query-value-f64-1-5":
					if public != float64(1.5) {
						t.Fatalf("public value = %#v", public)
					}
				}
			}
			converted, err := ToWire(public)
			if err != nil {
				t.Fatalf("ToWire vector value: %v", err)
			}
			convertedBytes, err := msgpack.Encode(converted)
			if err != nil || !bytes.Equal(convertedBytes, wire) {
				t.Fatalf("value round trip = %x, %v; want %x", convertedBytes, err, wire)
			}
			canonical, err := msgpack.Encode(decoded)
			if err != nil || !bytes.Equal(canonical, wire) {
				t.Fatalf("vector codec round trip = %x, %v; want %x", canonical, err, wire)
			}
		})
		checked++
	}
	if checked != 6 {
		t.Fatalf("checked %d QueryValue vectors, want 6", checked)
	}
}

func TestFieldMapUsesRustInternerKeyBinVectors(t *testing.T) {
	cases := []struct {
		id   FieldID
		key  []byte
		wire string
	}{
		{FieldID(1), []byte{1}, "81c40101a178"},
		{FieldID(256), []byte{0, 1}, "81c4020001a178"},
	}
	for _, test := range cases {
		wire, err := ToWire(FieldMap{test.id: "x"})
		if err != nil {
			t.Fatal(err)
		}
		encoded, err := msgpack.Encode(wire)
		if err != nil {
			t.Fatal(err)
		}
		if got := hex.EncodeToString(encoded); got != test.wire {
			t.Fatalf("FieldMap(%d) wire = %s, want %s", test.id, got, test.wire)
		}
		decoded, err := msgpack.Decode(encoded)
		if err != nil {
			t.Fatal(err)
		}
		public, err := FromWire(decoded)
		if err != nil || !reflect.DeepEqual(public, FieldMap{test.id: "x"}) {
			t.Fatalf("FieldMap round trip = %#v, %v", public, err)
		}
	}
}

func TestRecordIDWidthVector(t *testing.T) {
	wire, err := hex.DecodeString("c41007070707070707070707070707070707")
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := msgpack.Decode(wire)
	if err != nil {
		t.Fatal(err)
	}
	if id, err := RecordIDKeyFromWire(decoded); err != nil || id != (RecordID{7, 7, 7, 7, 7, 7, 7, 7, 7, 7, 7, 7, 7, 7, 7, 7}) {
		t.Fatalf("record-id raw-bin vector = %v, %v", id, err)
	}
	id, err := RecordIDKeyFromWire([]byte{7, 7, 7, 7, 7, 7, 7, 7, 7, 7, 7, 7, 7, 7, 7, 7})
	if err != nil || id != (RecordID{7, 7, 7, 7, 7, 7, 7, 7, 7, 7, 7, 7, 7, 7, 7, 7}) {
		t.Fatalf("record-id byte vector = %v, %v", id, err)
	}
	if id, err := RecordIDKeyFromWire(string([]byte{7, 7, 7, 7, 7, 7, 7, 7, 7, 7, 7, 7, 7, 7, 7, 7})); err != nil || id[15] != 7 {
		t.Fatalf("raw string record id = %v, %v", id, err)
	}
}

func TestFloat32ValueWireRoundTrip(t *testing.T) {
	values := []float32{
		1.5,
		float32(math.Copysign(0, -1)),
		math.Float32frombits(0x00000001),
		math.Float32frombits(0x7fc01234),
	}
	input := map[string]any{"values": List{values[0], values[1], values[2], values[3]}}
	wire, schema, err := ToWireWithSchema(input)
	if err != nil {
		t.Fatal(err)
	}
	if schema.Entries[0].Value.Elements[0].Kind != WireFloat32 {
		t.Fatalf("float32 schema kind = %q, want %q", schema.Entries[0].Value.Elements[0].Kind, WireFloat32)
	}
	encoded, err := msgpack.Encode(wire)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := msgpack.Decode(encoded)
	if err != nil {
		t.Fatal(err)
	}
	for name, public := range map[string]any{
		"schema": func() any {
			value, err := FromWireWithSchema(decoded, schema)
			if err != nil {
				t.Fatal(err)
			}
			return value
		}(),
		"generic": func() any {
			value, err := FromWire(decoded)
			if err != nil {
				t.Fatal(err)
			}
			return value
		}(),
	} {
		list := public.(map[string]any)["values"].(List)
		for i, want := range values {
			got, ok := list[i].(float32)
			if !ok || math.Float32bits(got) != math.Float32bits(want) {
				t.Errorf("%s float32[%d] = %#v (%T), want bits %08x", name, i, list[i], list[i], math.Float32bits(want))
			}
		}
	}
}

func TestRefusesInexactOrUnsupportedValues(t *testing.T) {
	for _, value := range []any{int(1), uint(1), struct{}{}, func() {}} {
		if _, err := ToWire(value); err == nil {
			t.Errorf("ToWire(%T) unexpectedly succeeded", value)
		}
	}
	if _, err := ToWire(FieldMap{0: "bad"}); err == nil {
		t.Fatal("zero field id unexpectedly succeeded")
	}
	if _, err := RecordIDKeyFromWire(make([]byte, 15)); err == nil {
		t.Fatal("wrong-width GetRecord key accepted")
	}
	if _, err := RecordIDKeyFromWire([]any{uint64(1)}); err == nil {
		t.Fatal("short array GetRecord key accepted")
	}
}
