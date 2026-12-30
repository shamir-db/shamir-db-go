package value

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"math"
	"os"
	"reflect"
	"testing"

	"github.com/shamir-db/shamir-db-go/internal/msgpack"
)

func TestDocumentWireRoundTripVectors(t *testing.T) {
	const vectorPath = "../testdata/contract/crates/query/shamir-query-types/src/wire/tests/wire_dictionary/vectors/numeric_vectors.json"
	data, err := os.ReadFile(vectorPath)
	if err != nil {
		t.Fatal(err)
	}
	var vectors []struct {
		Name   string `json:"name"`
		Family string `json:"family"`
		Kind   string `json:"kind"`
		Hex    string `json:"hex"`
	}
	if err := json.Unmarshal(data, &vectors); err != nil {
		t.Fatal(err)
	}
	checked := 0
	for _, vector := range vectors {
		if vector.Family != "DVal" || vector.Kind != "accept" {
			continue
		}
		t.Run(vector.Name, func(t *testing.T) {
			wireBytes, err := hex.DecodeString(vector.Hex)
			if err != nil {
				t.Fatal(err)
			}
			wireValue, err := msgpack.Decode(wireBytes)
			if err != nil {
				t.Fatal(err)
			}
			public, err := DocumentFromWire(wireValue)
			if err != nil {
				t.Fatalf("DocumentFromWire: %v", err)
			}
			converted, err := DocumentToWire(public)
			if err != nil {
				t.Fatalf("DocumentToWire: %v", err)
			}
			encoded, err := msgpack.Encode(converted)
			if err != nil || !bytes.Equal(encoded, wireBytes) {
				t.Fatalf("round trip = %x, %v; want %x", encoded, err, wireBytes)
			}
		})
		checked++
	}
	if checked != 3 {
		t.Fatalf("checked %d DVal vectors, want 3", checked)
	}
}

func TestDocumentWirePreservesTypesAndCanonicalFieldIDs(t *testing.T) {
	input := FieldMap{
		1:   int64(-2),
		256: uint64(math.MaxUint64),
		9:   List{true, float64(1.5), []byte{0, 255}, "text", nil},
	}
	wire, err := DocumentToWire(input)
	if err != nil {
		t.Fatal(err)
	}
	entries, ok := wire.(msgpack.Map)
	if !ok {
		t.Fatalf("wire type = %T, want msgpack.Map", wire)
	}
	if len(entries) != 3 || !reflect.DeepEqual(entries[0].Key, []byte{1}) || !reflect.DeepEqual(entries[1].Key, []byte{9}) || !reflect.DeepEqual(entries[2].Key, []byte{0, 1}) {
		t.Fatalf("field keys are not sorted canonical binary IDs: %#v", entries)
	}
	encoded, err := msgpack.Encode(wire)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := msgpack.Decode(encoded)
	if err != nil {
		t.Fatal(err)
	}
	public, err := DocumentFromWire(decoded)
	if err != nil {
		t.Fatal(err)
	}
	got := public.(FieldMap)
	if got[1] != int64(-2) || got[256] != uint64(math.MaxUint64) {
		t.Fatalf("integer types or values changed: %#v", got)
	}
	if !reflect.DeepEqual(got[9], List{true, float64(1.5), []byte{0, 255}, "text", nil}) {
		t.Fatalf("document list changed: %#v", got[9])
	}
}

func TestDocumentWirePreservesFloat32Bits(t *testing.T) {
	values := []float32{
		1.5,
		float32(math.Copysign(0, -1)),
		math.Float32frombits(0x00000001),
		math.Float32frombits(0x7fc01234),
	}
	input := FieldMap{1: List{values[0], values[1], values[2], values[3]}}
	wire, err := DocumentToWire(input)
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
	public, err := DocumentFromWire(decoded)
	if err != nil {
		t.Fatal(err)
	}
	got := public.(FieldMap)[1].(List)
	for i, want := range values {
		value, ok := got[i].(float32)
		if !ok || math.Float32bits(value) != math.Float32bits(want) {
			t.Errorf("document float32[%d] = %#v (%T), want bits %08x", i, got[i], got[i], math.Float32bits(want))
		}
	}
}

func TestDocumentWireRejectsInvalidMapsAndExtensions(t *testing.T) {
	invalid := []any{
		msgpack.Map{{Key: "field", Value: uint64(1)}},
		msgpack.Map{{Key: []byte{1, 0}, Value: uint64(1)}},
		msgpack.Map{{Key: []byte{0}, Value: uint64(1)}},
		msgpack.Map{{Key: []byte{1}, Value: uint64(1)}, {Key: []byte{1}, Value: uint64(2)}},
		msgpack.Ext{Type: 3, Data: []byte{0x92, 1, 1}},
		msgpack.Ext{Type: 2, Data: []byte{0x91, 1}},
		msgpack.Ext{Type: 2, Data: []byte{0x92, 1, 0}},
	}
	for _, wire := range invalid {
		if _, err := DocumentFromWire(wire); err == nil {
			t.Errorf("DocumentFromWire(%#v) unexpectedly succeeded", wire)
		}
		if _, err := DocumentToWire(wire); err == nil {
			t.Errorf("DocumentToWire(%#v) unexpectedly succeeded", wire)
		}
	}
}

// An integer has one Go type whatever its sign is, and the extensions have names.
func TestDocumentTypesAreThoseOfThisPackage(t *testing.T) {
	encoded := func(value any) []byte {
		data, err := msgpack.Encode(value)
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	parameter := encoded(msgpack.Map{{Key: uint64(12), Value: msgpack.Map{{Key: uint64(0), Value: uint64(1)}}}})
	for _, test := range []struct{ wire, want any }{
		{uint64(5), int64(5)},
		{int64(-5), int64(-5)},
		{uint64(math.MaxInt64), int64(math.MaxInt64)},
		{uint64(math.MaxInt64 + 1), uint64(math.MaxInt64 + 1)},
		{msgpack.Ext{Type: 1, Data: parameter}, Computed(parameter)},
		{msgpack.Ext{Type: 2, Data: encoded([]any{uint64(3), uint64(300)})}, Reflected{Scope: 3, Field: 300}},
	} {
		got, err := DocumentFromWire(test.wire)
		if err != nil || !reflect.DeepEqual(got, test.want) {
			t.Errorf("%v became %#v, %v, want %#v", test.wire, got, err, test.want)
		}
		if wire, err := DocumentToWire(test.want); err != nil || !reflect.DeepEqual(wire, test.wire) {
			t.Errorf("%#v became %v, %v, want %v", test.want, wire, err, test.wire)
		}
	}
	for _, wrong := range []any{Computed{0xc1}, Computed{0}, Reflected{Scope: 1}} {
		if wire, err := DocumentToWire(wrong); err == nil {
			t.Errorf("%#v became %v", wrong, wire)
		}
	}
}
