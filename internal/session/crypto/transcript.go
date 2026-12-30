package crypto

import "encoding/binary"

// Transcript builds the bytes of a signature or a MAC: a domain tag, then
// fields in a fixed order. Strings carry a 32-bit big-endian length.
type Transcript struct {
	bytes []byte
}

// NewTranscript starts with a domain tag.
func NewTranscript(tag string) *Transcript { return &Transcript{bytes: []byte(tag)} }

// Bytes adds a length and the bytes.
func (t *Transcript) Bytes(b []byte) *Transcript {
	t.bytes = binary.BigEndian.AppendUint32(t.bytes, uint32(len(b)))
	t.bytes = append(t.bytes, b...)
	return t
}

// Text adds a length and the text.
func (t *Transcript) Text(s string) *Transcript { return t.Bytes([]byte(s)) }

// U8 adds one byte.
func (t *Transcript) U8(v uint8) *Transcript {
	t.bytes = append(t.bytes, v)
	return t
}

// U64 adds a big-endian integer.
func (t *Transcript) U64(v uint64) *Transcript {
	t.bytes = binary.BigEndian.AppendUint64(t.bytes, v)
	return t
}

// OptionalText adds a presence byte and, if present, the text.
func (t *Transcript) OptionalText(s string, present bool) *Transcript {
	if !present {
		return t.U8(0)
	}
	return t.U8(1).Text(s)
}

// OptionalU32 adds a presence byte and, if present, a big-endian integer.
func (t *Transcript) OptionalU32(v uint32, present bool) *Transcript {
	if !present {
		return t.U8(0)
	}
	t.U8(1)
	t.bytes = binary.BigEndian.AppendUint32(t.bytes, v)
	return t
}

// Finish returns the bytes.
func (t *Transcript) Finish() []byte { return t.bytes }
