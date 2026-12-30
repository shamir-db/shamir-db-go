package msgpack

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"reflect"
	"strings"
	"testing"
)

// nested opens an array of `count` items inside of the first item of another one, and
// is `size` bytes long.
func nested(levels int, count uint32, size int) []byte {
	data := make([]byte, 0, size)
	for range levels {
		data = append(data, 0xdd)
		data = binary.BigEndian.AppendUint32(data, count)
	}
	return append(data, make([]byte, size-len(data))...)
}

// Each array alone fits into the bytes that are left, all of them together do not. The
// sum is checked before the first of them is built.
func TestNestedHeadersAllocateNothing(t *testing.T) {
	const size = 4 << 20
	hostile := nested(MaxDepth, size-5*MaxDepth, size)
	maps := bytes.Repeat([]byte{0xdf, 0, 0x10, 0, 0}, 4)
	for name, data := range map[string][]byte{
		"arrays":             hostile,
		"maps":               append(maps, make([]byte, 3<<20)...),
		"array with nothing": {0xdd, 0, 1, 0, 1},
		"map with nothing":   {0xdf, 0, 1, 0, 1},
		"array of 16 bits":   {0xdc, 0xff, 0xff},
		"map of 16 bits":     {0xde, 0xff, 0xff},
		"largest map":        {0xdf, 0xff, 0xff, 0xff, 0xff, 0},
		"largest text":       {0xdb, 0xff, 0xff, 0xff, 0xff, 'x'},
		"owed after a text":  {0x93, 0xa2, 'a', 'b', 0xc0},
	} {
		if value, err := Decode(data); err == nil {
			t.Errorf("%s: read as %T", name, value)
		}
		// The stack of open arrays grows a few times; no array of the input is built.
		if allocations := testing.AllocsPerRun(3, func() { _, _ = Decode(data) }); allocations > 20 {
			t.Errorf("%s: %v allocations for a refusal", name, allocations)
		}
	}
	result := testing.Benchmark(func(b *testing.B) {
		b.ReportAllocs()
		for range b.N {
			_, _ = Decode(hostile)
		}
	})
	if bytes := result.AllocedBytesPerOp(); bytes > 64<<10 {
		t.Errorf("%d bytes are allocated for a refusal", bytes)
	}
}

func TestDepth(t *testing.T) {
	deep := func(levels int) []byte { return append(bytes.Repeat([]byte{0x91}, levels), 0xc0) }
	if value, err := Decode(deep(MaxDepth)); err != nil {
		t.Error(err)
	} else if _, err := Encode(value); err != nil {
		t.Error(err)
	}
	if _, err := Decode(deep(MaxDepth + 1)); err == nil {
		t.Error("a value that is too deep was read")
	}
	if _, err := Encode([]any{nestedValue(MaxDepth)}); err == nil {
		t.Error("a value that is too deep was written")
	}
	// Siblings are not inside of each other, the last of them neither.
	if _, err := DecodeWithin([]byte{0x93, 0x90, 0x91, 0x01, 0x91, 0x90}, Limits{Bytes: 6, Depth: 3}); err != nil {
		t.Error(err)
	}
	if _, err := DecodeWithin([]byte{0x93, 0x90, 0x91, 0x01, 0x91, 0x90}, Limits{Bytes: 6, Depth: 2}); err == nil {
		t.Error("three levels were read with a limit of two")
	}
}

func nestedValue(levels int) any {
	var value any
	for range levels {
		value = []any{value}
	}
	return value
}

// A reader that does not know the sender yet takes much less.
func TestLimitsOfTheCaller(t *testing.T) {
	data, err := Encode(Map{{Key: uint64(1), Value: []any{"a", nil}}, {Key: uint64(2), Value: true}})
	if err != nil {
		t.Fatal(err)
	}
	// The map, two keys, the array, two items and one value.
	enough := Limits{Bytes: len(data), Values: 7, Depth: 2}
	if _, err := DecodeWithin(data, enough); err != nil {
		t.Error(err)
	}
	for name, limits := range map[string]Limits{
		"size limit": {Bytes: len(data) - 1, Values: 7, Depth: 2},
		"6 values":   {Bytes: len(data), Values: 6, Depth: 2},
		"1 levels":   {Bytes: len(data), Values: 7, Depth: 1},
	} {
		value, err := DecodeWithin(data, limits)
		if err == nil || !strings.Contains(err.Error(), name) {
			t.Errorf("%s: read as %v, %v", name, value, err)
		}
		again, _ := Decode(data)
		if body, err := EncodeWithin(again, limits); err == nil || !strings.Contains(err.Error(), name) {
			t.Errorf("%s: written as %x, %v", name, body, err)
		}
	}
	again, _ := Decode(data)
	if size, err := Measure(again, enough); err != nil || size != len(data) {
		t.Errorf("measured %d, %v, want %d", size, err, len(data))
	}
}

// A reply is bounded by its bytes: many small values are fine.
func TestManyValues(t *testing.T) {
	rows := make([]any, 100_000)
	for i := range rows {
		row := make([]any, 55)
		for j := range row {
			row[j] = uint64(j)
		}
		rows[i] = row
	}
	data, err := Encode(rows)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := Decode(data)
	if err != nil {
		t.Fatal(err)
	}
	if items, ok := decoded.([]any); !ok || len(items) != len(rows) {
		t.Fatalf("not the %d rows", len(rows))
	}
	if _, err := EncodeWithin(rows, Limits{Bytes: MaxBytes, Values: MaxRequestValues, Depth: MaxDepth}); err == nil {
		t.Error("a request with more than five million values was written")
	}
}

// Another client may have written a stored record with wider markers.
func TestAnyWidth(t *testing.T) {
	for _, test := range []struct{ wide, narrow string }{
		{"cc05", "05"},
		{"cd0005", "05"},
		{"ce00000005", "05"},
		{"cf0000000000000005", "05"},
		{"d005", "05"},
		{"d1ffff", "ff"},
		{"d2ffffffff", "ff"},
		{"d3ffffffffffffff80", "d080"},
		{"d30000000000000080", "cc80"},
		{"d90161", "a161"},
		{"da000161", "a161"},
		{"db0000000161", "a161"},
		{"c5000107", "c40107"},
		{"c60000000107", "c40107"},
		{"c70102aa", "d402aa"},
		{"c8000102aa", "d402aa"},
		{"c90000000102aa", "d402aa"},
		{"dc0001c0", "91c0"},
		{"dd00000001c0", "91c0"},
		{"de0001c40105cc07", "81c4010507"},
		{"df00000001c40105cc07", "81c4010507"},
	} {
		wide, err := hex.DecodeString(test.wide)
		if err != nil {
			t.Fatal(err)
		}
		if value, err := Decode(wide); err == nil {
			t.Errorf("%s was read as %v where only the short form is right", test.wide, value)
		}
		value, err := DecodeAnyWidth(wide)
		if err != nil {
			t.Errorf("%s: %v", test.wide, err)
			continue
		}
		if data, err := Encode(value); err != nil || hex.EncodeToString(data) != test.narrow {
			t.Errorf("%s became %x, %v, want %s", test.wide, data, err, test.narrow)
		}
	}
	if _, err := DecodeAnyWidth([]byte{0xd9, 1, 0xff}); err == nil {
		t.Error("a text that is not UTF-8 was read")
	}
}

func TestPackedValues(t *testing.T) {
	inner := Map{{Key: []byte{1}, Value: []any{strings.Repeat("x", 300), PackedExt{Type: 1, Value: uint64(5)}}}}
	data, err := Encode([]any{Packed{Value: inner}, PackedExt{Type: 2, Value: nil}, Packed{Value: Packed{Value: "a"}}})
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := Decode(data)
	if err != nil {
		t.Fatal(err)
	}
	items := decoded.([]any)
	row, err := Decode(items[0].([]byte))
	want := Map{{Key: []byte{1}, Value: []any{strings.Repeat("x", 300), Ext{Type: 1, Data: []byte{5}}}}}
	if err != nil || !reflect.DeepEqual(row, any(want)) {
		t.Errorf("the packed row is %v, %v", row, err)
	}
	if !reflect.DeepEqual(items[1:], []any{Ext{Type: 2, Data: []byte{0xc0}}, []byte{0xc4, 2, 0xa1, 'a'}}) {
		t.Errorf("the other values are %v", items[1:])
	}
	// The reader outside sees one value, but the depth goes on.
	many := Packed{Value: []any{nil, nil, nil}}
	if _, err := EncodeWithin([]any{many}, Limits{Bytes: 100, Values: 2, Depth: 3}); err != nil {
		t.Error(err)
	}
	if _, err := EncodeWithin([]any{many}, Limits{Bytes: 100, Values: 2, Depth: 2}); err == nil {
		t.Error("a packed value is deeper than the limit")
	}
	if _, err := EncodeWithin([]any{many}, Limits{Bytes: 5, Values: 2, Depth: 3}); err == nil {
		t.Error("a packed value is larger than the limit")
	}
	if _, err := Encode(Packed{Value: int(1)}); err == nil {
		t.Error("a packed value of an unknown type was written")
	}
}
