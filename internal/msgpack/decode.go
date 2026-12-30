package msgpack

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"unicode/utf8"
)

// Decode parses exactly one canonical MessagePack value. It rejects unsupported
// markers, non-canonical widths, invalid UTF-8, excessive nesting and size,
// truncated input, and trailing bytes. EXT values are returned as Ext without
// interpreting their type-specific payloads.
func Decode(data []byte) (any, error) { return DecodeWithin(data, frame) }

// DecodeWithin is Decode with other limits. Nothing is allocated for a value that is
// beyond them or that is shorter than it says.
func DecodeWithin(data []byte, limits Limits) (any, error) { return decode(data, limits, false) }

// DecodeAnyWidth is Decode for bytes that the server passes on as another client has
// written them: a number or a length may take more bytes than it needs.
func DecodeAnyWidth(data []byte) (any, error) { return decode(data, frame, true) }

func decode(data []byte, limits Limits, anyWidth bool) (any, error) {
	if err := scan(data, limits); err != nil {
		return nil, err
	}
	d := decoder{data: data, anyWidth: anyWidth}
	return d.value()
}

var errTruncated = errors.New("msgpack: truncated input")

// scan reads the markers of one value and builds nothing. It keeps one sum: the values
// that all open arrays and maps still owe. Each of them takes a byte, so a sum beyond
// the bytes that are left is refused at once, and a value that passes is as large as it
// says.
func scan(data []byte, limits Limits) error {
	if len(data) > limits.Bytes {
		return errors.New("msgpack: input exceeds size limit")
	}
	var open []int
	owed, values, at := 1, 0, 0
	for owed > 0 {
		for len(open) > 0 && open[len(open)-1] == 0 {
			open = open[:len(open)-1]
		}
		if len(open) > 0 {
			open[len(open)-1]--
		}
		owed--
		values++
		size, inner, isContainer, err := extent(data[at:])
		if err != nil {
			return err
		}
		if size > uint64(len(data)-at) || inner > uint64(len(data)-at) {
			return errTruncated
		}
		at += int(size)
		if isContainer {
			if len(open) >= limits.Depth {
				return fmt.Errorf("msgpack: nested deeper than %d levels", limits.Depth)
			}
			open = append(open, int(inner))
			owed += int(inner)
		}
		if owed > len(data)-at {
			return errTruncated
		}
		if limits.Values > 0 && values+owed > limits.Values {
			return fmt.Errorf("msgpack: more than %d values", limits.Values)
		}
	}
	if at != len(data) {
		return errors.New("msgpack: trailing bytes")
	}
	return nil
}

// extent gives the bytes of one value: all of a scalar, the header of an array or a map,
// whose values follow.
func extent(data []byte) (size, inner uint64, isContainer bool, err error) {
	if len(data) == 0 {
		return 0, 0, false, errTruncated
	}
	marker := data[0]
	switch {
	case marker <= 0x7f, marker >= 0xe0, marker == 0xc0, marker == 0xc2, marker == 0xc3:
		return 1, 0, false, nil
	case marker <= 0x8f:
		return 1, 2 * uint64(marker&0x0f), true, nil
	case marker <= 0x9f:
		return 1, uint64(marker & 0x0f), true, nil
	case marker <= 0xbf:
		return 1 + uint64(marker&0x1f), 0, false, nil
	case marker == 0xc1:
		return 0, 0, false, errors.New("msgpack: reserved marker 0xc1")
	case marker <= 0xc6:
		return sized(data, 1<<(marker-0xc4), 0)
	case marker <= 0xc9:
		return sized(data, 1<<(marker-0xc7), 1)
	case marker == 0xca:
		return 5, 0, false, nil
	case marker == 0xcb:
		return 9, 0, false, nil
	case marker <= 0xcf:
		return 1 + 1<<(marker-0xcc), 0, false, nil
	case marker <= 0xd3:
		return 1 + 1<<(marker-0xd0), 0, false, nil
	case marker <= 0xd8:
		return 2 + 1<<(marker-0xd4), 0, false, nil
	case marker <= 0xdb:
		return sized(data, 1<<(marker-0xd9), 0)
	}
	// Arrays and maps with two or four bytes of length.
	width := 2
	if marker == 0xdd || marker == 0xdf {
		width = 4
	}
	count, err := length(data, width)
	if marker >= 0xde {
		count *= 2
	}
	return 1 + uint64(width), count, true, err
}

// sized is the extent of a scalar behind a length of `width` bytes and more bytes of
// header.
func sized(data []byte, width int, more uint64) (size, inner uint64, isContainer bool, err error) {
	count, err := length(data, width)
	return 1 + uint64(width) + more + count, 0, false, err
}

func length(data []byte, width int) (uint64, error) {
	if len(data) <= width {
		return 0, errTruncated
	}
	return unsigned(data[1 : 1+width]), nil
}

// unsigned reads a number of 1, 2, 4 or 8 bytes.
func unsigned(data []byte) uint64 {
	number := uint64(0)
	for _, char := range data {
		number = number<<8 | uint64(char)
	}
	return number
}

// decoder reads what scan has accepted: every length fits.
type decoder struct {
	data     []byte
	pos      int
	anyWidth bool
}

func (d *decoder) take(n uint64) []byte {
	start := d.pos
	d.pos += int(n)
	return d.data[start:d.pos]
}

func (d *decoder) number(width uint64) uint64 { return unsigned(d.take(width)) }

// narrow refuses a number or a length that a shorter marker holds.
func (d *decoder) narrow(isShort bool, what string) error {
	if isShort && !d.anyWidth {
		return errors.New("msgpack: non-canonical " + what)
	}
	return nil
}

// length reads a length of `width` bytes; `least` is the smallest that needs them.
func (d *decoder) length(width, least uint64, what string) (uint64, error) {
	n := d.number(width)
	return n, d.narrow(n < least, what+" length")
}

func (d *decoder) value() (any, error) {
	marker := d.take(1)[0]
	switch {
	case marker <= 0x7f:
		return uint64(marker), nil
	case marker >= 0xe0:
		return int64(int8(marker)), nil
	case marker <= 0x8f:
		return d.mapping(uint64(marker&0x0f), nil)
	case marker <= 0x9f:
		return d.array(uint64(marker&0x0f), nil)
	case marker <= 0xbf:
		return d.text(uint64(marker&0x1f), nil)
	}
	switch marker {
	case 0xc0:
		return nil, nil
	case 0xc2:
		return false, nil
	case 0xc3:
		return true, nil
	case 0xc4:
		return d.bytes(d.length(1, 0, "bin8"))
	case 0xc5:
		return d.bytes(d.length(2, 1<<8, "bin16"))
	case 0xc6:
		return d.bytes(d.length(4, 1<<16, "bin32"))
	case 0xc7:
		n := d.number(1)
		return d.ext(n, d.narrow(isFixExtLength(n), "ext8 length"))
	case 0xc8:
		return d.ext(d.length(2, 1<<8, "ext16"))
	case 0xc9:
		return d.ext(d.length(4, 1<<16, "ext32"))
	case 0xca:
		return math.Float32frombits(binary.BigEndian.Uint32(d.take(4))), nil
	case 0xcb:
		return math.Float64frombits(binary.BigEndian.Uint64(d.take(8))), nil
	case 0xcc:
		return d.unsigned(1, 1<<7)
	case 0xcd:
		return d.unsigned(2, 1<<8)
	case 0xce:
		return d.unsigned(4, 1<<16)
	case 0xcf:
		return d.unsigned(8, 1<<32)
	case 0xd0:
		return d.signed(int64(int8(d.number(1))), -32)
	case 0xd1:
		return d.signed(int64(int16(d.number(2))), math.MinInt8)
	case 0xd2:
		return d.signed(int64(int32(d.number(4))), math.MinInt16)
	case 0xd3:
		return d.signed(int64(d.number(8)), math.MinInt32)
	case 0xd4, 0xd5, 0xd6, 0xd7, 0xd8:
		return d.ext(1<<(marker-0xd4), nil)
	case 0xd9:
		return d.text(d.length(1, 1<<5, "str8"))
	case 0xda:
		return d.text(d.length(2, 1<<8, "str16"))
	case 0xdb:
		return d.text(d.length(4, 1<<16, "str32"))
	case 0xdc:
		return d.array(d.length(2, 1<<4, "array16"))
	case 0xdd:
		return d.array(d.length(4, 1<<16, "array32"))
	case 0xde:
		return d.mapping(d.length(2, 1<<4, "map16"))
	case 0xdf:
		return d.mapping(d.length(4, 1<<16, "map32"))
	default:
		return nil, fmt.Errorf("msgpack: unsupported or reserved marker 0x%02x", marker)
	}
}

func (d *decoder) unsigned(width, least uint64) (any, error) {
	number := d.number(width)
	if err := d.narrow(number < least, "unsigned integer"); err != nil {
		return nil, err
	}
	return number, nil
}

// signed gives a negative number, or the unsigned form of another one that was written
// with a signed marker. `short` is the least number that a shorter marker holds.
func (d *decoder) signed(number, short int64) (any, error) {
	if err := d.narrow(number >= short, "signed integer"); err != nil {
		return nil, err
	}
	if number >= 0 {
		return uint64(number), nil
	}
	return number, nil
}

func (d *decoder) array(count uint64, err error) (any, error) {
	if err != nil {
		return nil, err
	}
	items := make([]any, count)
	for i := range items {
		if items[i], err = d.value(); err != nil {
			return nil, err
		}
	}
	return items, nil
}

func (d *decoder) mapping(count uint64, err error) (any, error) {
	if err != nil {
		return nil, err
	}
	entries := make(Map, count)
	for i := range entries {
		if entries[i].Key, err = d.value(); err != nil {
			return nil, err
		}
		if entries[i].Value, err = d.value(); err != nil {
			return nil, err
		}
	}
	return entries, nil
}

func (d *decoder) text(n uint64, err error) (any, error) {
	if err != nil {
		return nil, err
	}
	text := d.take(n)
	if !utf8.Valid(text) {
		return nil, errors.New("msgpack: invalid UTF-8 string")
	}
	return string(text), nil
}

func (d *decoder) bytes(n uint64, err error) (any, error) {
	if err != nil {
		return nil, err
	}
	return append([]byte{}, d.take(n)...), nil
}

func (d *decoder) ext(n uint64, err error) (any, error) {
	if err != nil {
		return nil, err
	}
	typ := int8(d.take(1)[0])
	return Ext{Type: typ, Data: append([]byte{}, d.take(n)...)}, nil
}
