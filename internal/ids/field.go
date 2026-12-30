// Package ids converts the ids of the database to their forms on the wire and back: a
// field id is the key of a document map, a record id is a text.
package ids

import (
	"encoding/binary"
	"math"
)

// FieldKey gives the key of a document map: the id in the least of 1, 2, 4 or 8 bytes,
// the lowest byte first.
func FieldKey(id uint64) []byte {
	var data [8]byte
	binary.LittleEndian.PutUint64(data[:], id)
	return append([]byte(nil), data[:width(id)]...)
}

// ParseFieldKey reads the key of a document map. Zero is no field id, and only the key
// that FieldKey gives is accepted.
func ParseFieldKey(key []byte) (id uint64, ok bool) {
	var data [8]byte
	if len(key) > len(data) {
		return 0, false
	}
	copy(data[:], key)
	id = binary.LittleEndian.Uint64(data[:])
	return id, id != 0 && len(key) == width(id)
}

func width(id uint64) int {
	switch {
	case id <= math.MaxUint8:
		return 1
	case id <= math.MaxUint16:
		return 2
	case id <= math.MaxUint32:
		return 4
	default:
		return 8
	}
}
