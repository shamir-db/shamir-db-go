// Package msgpack implements the bounded, canonical MessagePack value codec used by the numeric wire.
package msgpack

const (
	// MaxBytes is the largest frame of the wire.
	MaxBytes = 16 << 20
	// MaxDepth is how deep arrays and maps are nested.
	MaxDepth = 256
	// MaxRequestValues is how many scalars, keys, arrays and maps the server accepts in
	// one request.
	MaxRequestValues = 1 << 21
)

// Limits bound a value before memory is taken for it.
type Limits struct {
	Bytes int
	// Values counts scalars, keys, arrays and maps. Zero is no limit of its own: each of
	// them takes a byte, so the bytes bound them.
	Values int
	Depth  int
}

// frame is what one frame of the wire may hold.
var frame = Limits{Bytes: MaxBytes, Depth: MaxDepth}

// Entry is one ordered MessagePack map entry. Map entries are never sorted or
// collapsed, so duplicate keys and their original order are preserved.
type Entry struct {
	Key   any
	Value any
}

// Map is an ordered MessagePack map. It is distinct from Go's unordered map.
type Map []Entry

// Ext is a MessagePack extension value. Type is the signed extension type code;
// Data is copied when decoded and is encoded using the canonical length marker.
type Ext struct {
	// Type is the signed MessagePack extension type code.
	Type int8
	// Data is the extension payload.
	Data []byte
}

// Packed is written as the BIN of its encoded value. No decoder gives one.
type Packed struct {
	Value any
}

// PackedExt is written as the extension of its encoded value. No decoder gives one.
type PackedExt struct {
	Type  int8
	Value any
}

func isFixExtLength(n uint64) bool {
	switch n {
	case 1, 2, 4, 8, 16:
		return true
	default:
		return false
	}
}
