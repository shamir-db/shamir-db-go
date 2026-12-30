package msgpack

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"unicode/utf8"
)

// Encode encodes one supported value with canonical, shortest-width MessagePack
// markers. Supported values are nil, bool, uint64, negative int64, float32,
// float64, string, []byte, Ext, Packed, PackedExt, []any, and Map. float32 and float64
// retain their respective MessagePack markers; integer widths are minimized.
func Encode(v any) ([]byte, error) { return EncodeWithin(v, frame) }

// EncodeWithin is Encode with other limits.
func EncodeWithin(v any, limits Limits) ([]byte, error) {
	e := encoder{limits: limits}
	if err := e.measure(v, 1); err != nil {
		return nil, err
	}
	e.out = make([]byte, 0, e.size)
	e.write(v)
	return e.out, nil
}

// Measure says whether EncodeWithin would accept a value, and how long it would be.
func Measure(v any, limits Limits) (size int, err error) {
	e := encoder{limits: limits}
	err = e.measure(v, 1)
	return e.size, err
}

// encoder walks a value twice: the first time it is measured and checked, then it is
// written, which cannot fail.
type encoder struct {
	limits Limits
	size   int
	values int
	// packed are the sizes of the packed values, in the order both walks meet them.
	packed []int
	out    []byte
}

func (e *encoder) addSize(n int) error {
	if n < 0 || n > e.limits.Bytes-e.size {
		return errors.New("msgpack: encoded value exceeds size limit")
	}
	e.size += n
	return nil
}

func (e *encoder) measure(v any, depth int) error {
	if e.limits.Values > 0 && e.values >= e.limits.Values {
		return fmt.Errorf("msgpack: more than %d values", e.limits.Values)
	}
	e.values++
	switch x := v.(type) {
	case nil, bool:
		return e.addSize(1)
	case uint64:
		return e.addSize(uintSize(x))
	case int64:
		if x >= 0 {
			return errors.New("msgpack: nonnegative integers must use uint64")
		}
		return e.addSize(intSize(x))
	case float32:
		return e.addSize(5)
	case float64:
		return e.addSize(9)
	case string:
		if !utf8.ValidString(x) {
			return errors.New("msgpack: string is not valid UTF-8")
		}
		return e.addSize(strHeaderSize(len(x)) + len(x))
	case []byte:
		return e.addSize(binHeaderSize(len(x)) + len(x))
	case Ext:
		return e.addSize(extHeaderSize(len(x.Data)) + len(x.Data))
	case Packed:
		return e.measurePacked(x.Value, depth, binHeaderSize)
	case PackedExt:
		return e.measurePacked(x.Value, depth, extHeaderSize)
	case []any:
		if err := e.enter(depth, arrayHeaderSize(len(x))); err != nil {
			return err
		}
		for _, item := range x {
			if err := e.measure(item, depth+1); err != nil {
				return err
			}
		}
		return nil
	case Map:
		if err := e.enter(depth, mapHeaderSize(len(x))); err != nil {
			return err
		}
		for _, entry := range x {
			if err := e.measure(entry.Key, depth+1); err != nil {
				return fmt.Errorf("msgpack: map key: %w", err)
			}
			if err := e.measure(entry.Value, depth+1); err != nil {
				return err
			}
		}
		return nil
	default:
		return fmt.Errorf("msgpack: unsupported Go value type %T", v)
	}
}

func (e *encoder) enter(depth, header int) error {
	if depth > e.limits.Depth {
		return fmt.Errorf("msgpack: nested deeper than %d levels", e.limits.Depth)
	}
	return e.addSize(header)
}

// measurePacked measures a value inside of bytes. For the reader outside the bytes are
// one value, however many they hold; the depth goes on.
func (e *encoder) measurePacked(v any, depth int, header func(int) int) error {
	at, values, before := len(e.packed), e.values, e.size
	e.packed = append(e.packed, 0)
	if depth > e.limits.Depth {
		return fmt.Errorf("msgpack: nested deeper than %d levels", e.limits.Depth)
	}
	limit := e.limits.Values
	e.limits.Values = 0
	err := e.measure(v, depth+1)
	e.limits.Values, e.values = limit, values
	if err != nil {
		return err
	}
	e.packed[at] = e.size - before
	return e.addSize(header(e.packed[at]))
}

func (e *encoder) write(v any) {
	switch x := v.(type) {
	case nil:
		e.out = append(e.out, 0xc0)
	case bool:
		if x {
			e.out = append(e.out, 0xc3)
		} else {
			e.out = append(e.out, 0xc2)
		}
	case uint64:
		e.writeUint(x)
	case int64:
		e.writeInt(x)
	case float32:
		e.out = append(e.out, 0xca)
		e.out = binary.BigEndian.AppendUint32(e.out, math.Float32bits(x))
	case float64:
		e.out = append(e.out, 0xcb)
		e.out = binary.BigEndian.AppendUint64(e.out, math.Float64bits(x))
	case string:
		e.writeString(x)
	case []byte:
		e.writeBinHeader(len(x))
		e.out = append(e.out, x...)
	case Ext:
		e.writeExtHeader(x.Type, len(x.Data))
		e.out = append(e.out, x.Data...)
	case Packed:
		e.writeBinHeader(e.nextPacked())
		e.write(x.Value)
	case PackedExt:
		e.writeExtHeader(x.Type, e.nextPacked())
		e.write(x.Value)
	case []any:
		e.writeArrayHeader(len(x))
		for _, item := range x {
			e.write(item)
		}
	case Map:
		e.writeMapHeader(len(x))
		for _, entry := range x {
			e.write(entry.Key)
			e.write(entry.Value)
		}
	}
}

func (e *encoder) nextPacked() int {
	size := e.packed[0]
	e.packed = e.packed[1:]
	return size
}

func uintSize(v uint64) int {
	switch {
	case v <= 0x7f:
		return 1
	case v <= 0xff:
		return 2
	case v <= 0xffff:
		return 3
	case v <= 0xffffffff:
		return 5
	default:
		return 9
	}
}

func intSize(v int64) int {
	switch {
	case v >= -32:
		return 1
	case v >= math.MinInt8:
		return 2
	case v >= math.MinInt16:
		return 3
	case v >= math.MinInt32:
		return 5
	default:
		return 9
	}
}

func strHeaderSize(n int) int {
	switch {
	case n <= 31:
		return 1
	case n <= 0xff:
		return 2
	case n <= 0xffff:
		return 3
	default:
		return 5
	}
}

func binHeaderSize(n int) int {
	switch {
	case n <= 0xff:
		return 2
	case n <= 0xffff:
		return 3
	default:
		return 5
	}
}

func extHeaderSize(n int) int {
	if isFixExtLength(uint64(n)) {
		return 2
	}
	switch {
	case n <= 0xff:
		return 3
	case n <= 0xffff:
		return 4
	default:
		return 6
	}
}

func arrayHeaderSize(n int) int {
	if n <= 15 {
		return 1
	}
	if n <= 0xffff {
		return 3
	}
	return 5
}

func mapHeaderSize(n int) int { return arrayHeaderSize(n) }

func (e *encoder) writeUint(v uint64) {
	switch {
	case v <= 0x7f:
		e.out = append(e.out, byte(v))
	case v <= 0xff:
		e.out = append(e.out, 0xcc, byte(v))
	case v <= 0xffff:
		e.out = append(e.out, 0xcd)
		e.out = binary.BigEndian.AppendUint16(e.out, uint16(v))
	case v <= 0xffffffff:
		e.out = append(e.out, 0xce)
		e.out = binary.BigEndian.AppendUint32(e.out, uint32(v))
	default:
		e.out = append(e.out, 0xcf)
		e.out = binary.BigEndian.AppendUint64(e.out, v)
	}
}

func (e *encoder) writeInt(v int64) {
	switch {
	case v >= -32:
		e.out = append(e.out, byte(int8(v)))
	case v >= math.MinInt8:
		e.out = append(e.out, 0xd0, byte(int8(v)))
	case v >= math.MinInt16:
		e.out = append(e.out, 0xd1)
		e.out = binary.BigEndian.AppendUint16(e.out, uint16(int16(v)))
	case v >= math.MinInt32:
		e.out = append(e.out, 0xd2)
		e.out = binary.BigEndian.AppendUint32(e.out, uint32(int32(v)))
	default:
		e.out = append(e.out, 0xd3)
		e.out = binary.BigEndian.AppendUint64(e.out, uint64(v))
	}
}

func (e *encoder) writeString(v string) {
	n := len(v)
	switch {
	case n <= 31:
		e.out = append(e.out, 0xa0|byte(n))
	case n <= 0xff:
		e.out = append(e.out, 0xd9, byte(n))
	case n <= 0xffff:
		e.out = append(e.out, 0xda)
		e.out = binary.BigEndian.AppendUint16(e.out, uint16(n))
	default:
		e.out = append(e.out, 0xdb)
		e.out = binary.BigEndian.AppendUint32(e.out, uint32(n))
	}
	e.out = append(e.out, v...)
}

func (e *encoder) writeBinHeader(n int) {
	switch {
	case n <= 0xff:
		e.out = append(e.out, 0xc4, byte(n))
	case n <= 0xffff:
		e.out = append(e.out, 0xc5)
		e.out = binary.BigEndian.AppendUint16(e.out, uint16(n))
	default:
		e.out = append(e.out, 0xc6)
		e.out = binary.BigEndian.AppendUint32(e.out, uint32(n))
	}
}

func (e *encoder) writeExtHeader(typ int8, n int) {
	switch n {
	case 1:
		e.out = append(e.out, 0xd4)
	case 2:
		e.out = append(e.out, 0xd5)
	case 4:
		e.out = append(e.out, 0xd6)
	case 8:
		e.out = append(e.out, 0xd7)
	case 16:
		e.out = append(e.out, 0xd8)
	default:
		switch {
		case n <= 0xff:
			e.out = append(e.out, 0xc7, byte(n))
		case n <= 0xffff:
			e.out = append(e.out, 0xc8)
			e.out = binary.BigEndian.AppendUint16(e.out, uint16(n))
		default:
			e.out = append(e.out, 0xc9)
			e.out = binary.BigEndian.AppendUint32(e.out, uint32(n))
		}
	}
	e.out = append(e.out, byte(typ))
}

func (e *encoder) writeArrayHeader(n int) {
	if n <= 15 {
		e.out = append(e.out, 0x90|byte(n))
	} else if n <= 0xffff {
		e.out = append(e.out, 0xdc)
		e.out = binary.BigEndian.AppendUint16(e.out, uint16(n))
	} else {
		e.out = append(e.out, 0xdd)
		e.out = binary.BigEndian.AppendUint32(e.out, uint32(n))
	}
}

func (e *encoder) writeMapHeader(n int) {
	if n <= 15 {
		e.out = append(e.out, 0x80|byte(n))
	} else if n <= 0xffff {
		e.out = append(e.out, 0xde)
		e.out = binary.BigEndian.AppendUint16(e.out, uint16(n))
	} else {
		e.out = append(e.out, 0xdf)
		e.out = binary.BigEndian.AppendUint32(e.out, uint32(n))
	}
}
