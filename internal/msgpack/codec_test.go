package msgpack

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"math"
	"os"
	"reflect"
	"strings"
	"testing"
)

func TestEncodeCanonicalPrimitives(t *testing.T) {
	cases := []struct {
		name  string
		value any
		hex   string
	}{
		{"nil", nil, "c0"},
		{"false", false, "c2"},
		{"true", true, "c3"},
		{"uint-0", uint64(0), "00"},
		{"uint-127", uint64(127), "7f"},
		{"uint-128", uint64(128), "cc80"},
		{"uint-255", uint64(255), "ccff"},
		{"uint-256", uint64(256), "cd0100"},
		{"uint-65535", uint64(65535), "cdffff"},
		{"uint-65536", uint64(65536), "ce00010000"},
		{"uint-4294967295", uint64(4294967295), "ceffffffff"},
		{"uint-4294967296", uint64(4294967296), "cf0000000100000000"},
		{"uint-max", uint64(math.MaxUint64), "cfffffffffffffffff"},
		{"int-minus-1", int64(-1), "ff"},
		{"int-minus-32", int64(-32), "e0"},
		{"int-minus-33", int64(-33), "d0df"},
		{"int-minus-128", int64(-128), "d080"},
		{"int-minus-129", int64(-129), "d1ff7f"},
		{"int-minus-32768", int64(-32768), "d18000"},
		{"int-minus-32769", int64(-32769), "d2ffff7fff"},
		{"int-minus-2147483648", int64(math.MinInt32), "d280000000"},
		{"int-minus-2147483649", int64(math.MinInt32 - 1), "d3ffffffff7fffffff"},
		{"int-min", int64(math.MinInt64), "d38000000000000000"},
		{"float32", float32(1.5), "ca3fc00000"},
		{"float64", float64(1.5), "cb3ff8000000000000"},
		{"empty-string", "", "a0"},
		{"string", "hi", "a26869"},
		{"empty-bytes", []byte{}, "c400"},
		{"bytes", []byte{0, 0xff}, "c40200ff"},
		{"ext-empty", Ext{Type: -1, Data: []byte{}}, "c700ff"},
		{"ext-fixext1", Ext{Type: 1, Data: []byte{0xaa}}, "d401aa"},
		{"ext-fixext2", Ext{Type: 2, Data: []byte{0xaa, 0xbb}}, "d502aabb"},
		{"ext-fixext4", Ext{Type: 3, Data: []byte{1, 2, 3, 4}}, "d60301020304"},
		{"ext-fixext8", Ext{Type: 4, Data: []byte{1, 2, 3, 4, 5, 6, 7, 8}}, "d7040102030405060708"},
		{"ext-fixext16", Ext{Type: 5, Data: make([]byte, 16)}, "d80500000000000000000000000000000000"},
		{"ext-ext8", Ext{Type: -2, Data: []byte{1, 2, 3}}, "c703fe010203"},
		{"ext-ext8-max", Ext{Type: 7, Data: make([]byte, 255)}, "c7ff07" + strings.Repeat("00", 255)},
		{"ext-ext16", Ext{Type: 6, Data: make([]byte, 256)}, "c8010006" + strings.Repeat("00", 256)},
		{"empty-array", []any{}, "90"},
		{"empty-map", Map{}, "80"},
		{"ordered-map", Map{{Key: uint64(2), Value: "b"}, {Key: uint64(1), Value: "a"}}, "8202a16201a161"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := Encode(tc.value)
			if err != nil {
				t.Fatalf("Encode: %v", err)
			}
			if hex.EncodeToString(got) != tc.hex {
				t.Fatalf("Encode = %x, want %s", got, tc.hex)
			}
		})
	}
}

func TestRoundTripValues(t *testing.T) {
	values := []any{
		nil, false, true, uint64(0), uint64(math.MaxUint64), int64(-1), int64(math.MinInt64),
		float32(1.5), float32(math.Copysign(0, -1)), float32(math.Inf(1)),
		float64(1.5), "snowman ☃", []byte{0, 1, 255},
		Ext{Type: -128, Data: []byte{}}, Ext{Type: 127, Data: []byte{0, 1, 255}},
		[]any{float32(1.5), Ext{Type: 1, Data: []byte{0xff}}},
		[]any{nil, uint64(7), int64(-9), []any{"nested"}},
		Map{{Key: "duplicate", Value: uint64(1)}, {Key: "duplicate", Value: uint64(2)}},
		Map{{Key: []byte{1}, Value: "bin-key"}, {Key: uint64(1), Value: "integer-key"}},
	}
	for _, original := range values {
		encoded, err := Encode(original)
		if err != nil {
			t.Fatalf("Encode(%#v): %v", original, err)
		}
		decoded, err := Decode(encoded)
		if err != nil {
			t.Fatalf("Decode(%x): %v", encoded, err)
		}
		if !reflect.DeepEqual(decoded, original) {
			t.Fatalf("round trip = %#v, want %#v", decoded, original)
		}
		reencoded, err := Encode(decoded)
		if err != nil || !bytes.Equal(encoded, reencoded) {
			t.Fatalf("canonical re-encode = %x, %v; want %x", reencoded, err, encoded)
		}
	}
}

func TestFloat32Forms(t *testing.T) {
	for _, v := range []float32{0, float32(math.Copysign(0, -1)), 1.5, float32(math.Inf(1)), float32(math.Inf(-1)), float32(math.NaN())} {
		data, err := Encode(v)
		if err != nil {
			t.Fatalf("Encode(%v): %v", v, err)
		}
		if len(data) != 5 || data[0] != 0xca {
			t.Fatalf("Encode(%v) = %x, want f32 marker", v, data)
		}
		got, err := Decode(data)
		if err != nil {
			t.Fatalf("Decode(%x): %v", data, err)
		}
		f := got.(float32)
		if math.IsNaN(float64(v)) {
			if !math.IsNaN(float64(f)) {
				t.Fatalf("Decode NaN = %v", f)
			}
		} else if math.Float32bits(f) != math.Float32bits(v) {
			t.Fatalf("Decode bits = %x, want %x", math.Float32bits(f), math.Float32bits(v))
		}
	}
}

func TestFloat64Forms(t *testing.T) {
	for _, v := range []float64{0, math.Copysign(0, -1), 1.5, math.Inf(1), math.Inf(-1), math.NaN()} {
		data, err := Encode(v)
		if err != nil {
			t.Fatalf("Encode(%v): %v", v, err)
		}
		got, err := Decode(data)
		if err != nil {
			t.Fatalf("Decode(%x): %v", data, err)
		}
		f := got.(float64)
		if math.IsNaN(v) {
			if !math.IsNaN(f) {
				t.Fatalf("Decode NaN = %v", f)
			}
		} else if math.Float64bits(f) != math.Float64bits(v) {
			t.Fatalf("Decode bits = %x, want %x", math.Float64bits(f), math.Float64bits(v))
		}
	}
}

func TestDecodeRejectsMalformedAndNonCanonical(t *testing.T) {
	cases := []struct {
		name string
		data []byte
	}{
		{"empty", nil},
		{"reserved-marker", []byte{0xc1}},
		{"truncated-float32", []byte{0xca, 0x3f}},
		{"truncated-u64", []byte{0xcf}},
		{"truncated-string", []byte{0xa1}},
		{"truncated-bin", []byte{0xc4, 2, 0xff}},
		{"invalid-utf8", []byte{0xa1, 0xff}},
		{"trailing-byte", []byte{0, 0}},
		{"uint8-too-small", []byte{0xcc, 0x7f}},
		{"uint16-too-small", []byte{0xcd, 0, 0xff}},
		{"uint32-too-small", []byte{0xce, 0, 0, 0xff, 0xff}},
		{"uint64-too-small", []byte{0xcf, 0, 0, 0, 0, 0, 0, 0xff, 0xff}},
		{"int8-fixint-range", []byte{0xd0, 0xe0}},
		{"int16-int8-range", []byte{0xd1, 0xff, 0x80}},
		{"int32-int16-range", []byte{0xd2, 0xff, 0xff, 0x80, 0x00}},
		{"int64-int32-range", []byte{0xd3, 0xff, 0xff, 0xff, 0xff, 0x80, 0x00, 0x00, 0x00}},
		{"str8-fixstr-range", []byte{0xd9, 0x1f}},
		{"str16-str8-range", []byte{0xda, 0, 0xff}},
		{"str32-str16-range", []byte{0xdb, 0, 0, 0xff, 0xff}},
		{"bin16-bin8-range", []byte{0xc5, 0, 0xff}},
		{"bin32-bin16-range", []byte{0xc6, 0, 0, 0xff, 0xff}},
		{"ext8-fixext-range", []byte{0xc7, 1, 2, 0}},
		{"ext16-ext8-range", []byte{0xc8, 0, 0xff}},
		{"ext32-ext16-range", []byte{0xc9, 0, 0, 0xff, 0xff}},
		{"truncated-ext-type", []byte{0xc7, 0}},
		{"truncated-ext-data", []byte{0xd4, 1}},
		{"array16-fixarray-range", []byte{0xdc, 0, 15}},
		{"map16-fixmap-range", []byte{0xde, 0, 15}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := Decode(tc.data); err == nil {
				t.Fatalf("Decode(%x) unexpectedly succeeded", tc.data)
			}
		})
	}
}

func TestDecodeAcceptsCanonicalSignedWidthBoundaries(t *testing.T) {
	cases := []struct {
		name string
		data []byte
		want int64
	}{
		{"int32-below-int16-min", []byte{0xd2, 0xff, 0xff, 0x7f, 0xff}, -32769},
		{"int64-below-int32-min", []byte{0xd3, 0xff, 0xff, 0xff, 0xff, 0x7f, 0xff, 0xff, 0xff}, int64(math.MinInt32) - 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := Decode(tc.data)
			if err != nil {
				t.Fatalf("Decode(%x): %v", tc.data, err)
			}
			if got != tc.want {
				t.Fatalf("Decode(%x) = %#v, want int64(%d)", tc.data, got, tc.want)
			}
			reencoded, err := Encode(got)
			if err != nil || !bytes.Equal(reencoded, tc.data) {
				t.Fatalf("canonical re-encode = %x, %v; want %x", reencoded, err, tc.data)
			}
		})
	}
}

func TestEncodeRejectsWrongTypesAndNonnegativeSigned(t *testing.T) {
	for _, value := range []any{int(1), int64(0), map[string]any{"x": 1}, uint(1)} {
		if _, err := Encode(value); err == nil {
			t.Errorf("Encode(%T) unexpectedly succeeded", value)
		}
	}
}

func TestDepthAndCountBounds(t *testing.T) {
	deep := []byte{0xc0}
	for i := 0; i < maxDepth; i++ {
		deep = append([]byte{0x91}, deep...)
	}
	if _, err := Decode(deep); err != nil {
		t.Fatalf("depth %d rejected: %v", maxDepth, err)
	}
	deep = append([]byte{0x91}, deep...)
	if _, err := Decode(deep); err == nil {
		t.Fatal("depth limit + 1 accepted")
	}

	// Oversized and implausible headers are rejected before attempting a
	// container allocation or iterating its declared children.
	for _, data := range [][]byte{
		{0xdd, 0, 1, 0, 1}, // array32 count 65537, no children
		{0xdf, 0, 1, 0, 1}, // map32 count 65537, no children
		{0xdc, 0xff, 0xff}, // max array16 count, but no child bytes
		{0xde, 0xff, 0xff}, // max map16 count, but no child bytes
	} {
		if _, err := Decode(data); err == nil {
			t.Errorf("Decode(%x) unexpectedly succeeded", data)
		}
	}
	if _, err := Encode(make([]any, maxValueCount)); err == nil {
		t.Fatal("oversized encoded array accepted")
	}
	if _, err := Encode(Map(make([]Entry, maxValueCount/2))); err == nil {
		t.Fatal("oversized encoded map accepted")
	}
}

// A dictionary may have more than 65536 fields, and more than a million values.
func TestLargeContainers(t *testing.T) {
	entries := make([]any, 1<<19)
	for i := range entries {
		entries[i] = []any{uint64(i), "n"}
	}
	encoded, err := Encode(entries)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := Decode(encoded)
	if err != nil {
		t.Fatal(err)
	}
	if items, ok := decoded.([]any); !ok || len(items) != len(entries) {
		t.Fatalf("not the %d entries", len(entries))
	}
}

func TestEncodeSizeBoundAndCycles(t *testing.T) {
	if _, err := Encode([]byte(strings.Repeat("x", maxSize+1))); err == nil {
		t.Fatal("oversized binary value accepted")
	}
	cycle := make([]any, 1)
	cycle[0] = cycle
	if _, err := Encode(cycle); err == nil {
		t.Fatal("cyclic value accepted")
	}
}

func FuzzReader(f *testing.F) {
	seeds := [][]byte{
		{0xc0}, {0xc2}, {0xc3}, {0x00}, {0xff},
		{0xcc, 0x80}, {0xcd, 0x01, 0x00}, {0xce, 0, 1, 0, 0},
		{0xcf, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff},
		{0xca, 0x3f, 0xc0, 0, 0}, {0xd3, 0x80, 0, 0, 0, 0, 0, 0, 0}, {0xcb, 0x3f, 0xf8, 0, 0, 0, 0, 0, 0},
		{0xc7, 3, 2, 0x92, 1, 1}, {0xd4, 1, 2},
		{0xa1, 'x'}, {0xc4, 0x02, 1, 2}, {0x92, 0xc0, 0x01}, {0x81, 0x01, 0xa1, 'x'},
		{0xc1}, {0xdc, 0xff, 0xff}, {0xdf, 0xff, 0xff, 0xff, 0xff},
	}
	for _, seed := range seeds {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		value, err := Decode(data)
		if err != nil {
			return
		}
		encoded, err := Encode(value)
		if err != nil {
			t.Fatalf("Encode(Decode(%x)): %v", data, err)
		}
		if !bytes.Equal(encoded, data) {
			t.Fatalf("accepted input was not canonical: got %x, input %x", encoded, data)
		}
		decoded, err := Decode(encoded)
		if err != nil {
			t.Fatalf("Decode(Encode(Decode(%x))): %v", data, err)
		}
		reencoded, err := Encode(decoded)
		if err != nil || !bytes.Equal(reencoded, encoded) {
			t.Fatalf("second canonical round trip = %x, %v; want %x", reencoded, err, encoded)
		}
	})
}

func TestNumericVectors(t *testing.T) {
	const vectorPath = "../../testdata/contract/crates/query/shamir-query-types/src/wire/tests/wire_dictionary/vectors/numeric_vectors.json"
	contents, err := os.ReadFile(vectorPath)
	if err != nil {
		t.Fatal(err)
	}
	var vectors []struct {
		Name   string `json:"name"`
		Family string `json:"family"`
		Type   string `json:"type"`
		Kind   string `json:"kind"`
		Hex    string `json:"hex"`
	}
	if err := json.Unmarshal(contents, &vectors); err != nil {
		t.Fatal(err)
	}
	checked := 0
	for _, vector := range vectors {
		if vector.Family != "scalar" || vector.Kind != "accept" || !supportedVectorType(vector.Type) {
			continue
		}
		t.Run(vector.Name, func(t *testing.T) {
			wire, err := hex.DecodeString(vector.Hex)
			if err != nil {
				t.Fatal(err)
			}
			value, err := Decode(wire)
			if err != nil {
				t.Fatalf("Decode vector: %v", err)
			}
			canonical, err := Encode(value)
			if err != nil {
				t.Fatalf("Encode vector value: %v", err)
			}
			if !bytes.Equal(canonical, wire) {
				t.Fatalf("non-identical canonical bytes: got %x, vector %x", canonical, wire)
			}
		})
		checked++
	}
	if checked < 25 {
		t.Fatalf("only checked %d relevant numeric vectors", checked)
	}
}

func TestDValExtensionVectors(t *testing.T) {
	const vectorPath = "../../testdata/contract/crates/query/shamir-query-types/src/wire/tests/wire_dictionary/vectors/numeric_vectors.json"
	contents, err := os.ReadFile(vectorPath)
	if err != nil {
		t.Fatal(err)
	}
	var vectors []struct {
		Name   string `json:"name"`
		Family string `json:"family"`
		Kind   string `json:"kind"`
		Hex    string `json:"hex"`
	}
	if err := json.Unmarshal(contents, &vectors); err != nil {
		t.Fatal(err)
	}
	checked := 0
	for _, vector := range vectors {
		if vector.Family != "DVal" || vector.Kind != "accept" {
			continue
		}
		name := vector.Name
		wire, err := hex.DecodeString(vector.Hex)
		if err != nil {
			t.Fatal(err)
		}
		if len(wire) == 0 || !(wire[0] >= 0xc7 && wire[0] <= 0xc9 || wire[0] >= 0xd4 && wire[0] <= 0xd8) {
			continue
		}
		value, err := Decode(wire)
		if err != nil {
			t.Fatalf("Decode %s: %v", name, err)
		}
		t.Run(name, func(t *testing.T) {
			if _, ok := value.(Ext); !ok {
				t.Fatalf("Decode returned %T, want msgpack.Ext", value)
			}
			canonical, err := Encode(value)
			if err != nil || !bytes.Equal(canonical, wire) {
				t.Fatalf("canonical re-encode = %x, %v; want %x", canonical, err, wire)
			}
			decoded, err := Decode(canonical)
			if err != nil || !reflect.DeepEqual(decoded, value) {
				t.Fatalf("second decode = %#v, %v; want %#v", decoded, err, value)
			}
		})
		checked++
	}
	if checked != 2 {
		t.Fatalf("checked %d DVal EXT accept vectors, want 2", checked)
	}
}

func TestExt32RoundTrip(t *testing.T) {
	value := Ext{Type: -128, Data: make([]byte, 1<<16)}
	encoded, err := Encode(value)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(encoded[:6], []byte{0xc9, 0, 1, 0, 0, 0x80}) {
		t.Fatalf("EXT32 header = %x, want c90001000080", encoded[:6])
	}
	decoded, err := Decode(encoded)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(decoded, value) {
		t.Fatalf("Decode = %#v, want %#v", decoded, value)
	}
}

func TestDecodeExtCopiesPayload(t *testing.T) {
	input := []byte{0xd4, 0x80, 0x11}
	decoded, err := Decode(input)
	if err != nil {
		t.Fatal(err)
	}
	input[2] = 0x22
	if got := decoded.(Ext).Data[0]; got != 0x11 {
		t.Fatalf("decoded payload changed with input: %02x", got)
	}
}

func supportedVectorType(typ string) bool {
	switch typ {
	case "u64", "i64", "f32", "f64", "String", "serde_bytes::ByteBuf":
		return true
	default:
		return false
	}
}
