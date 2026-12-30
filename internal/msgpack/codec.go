// Package msgpack implements the bounded, canonical MessagePack value codec used by the numeric wire.
package msgpack

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"unicode/utf8"
)

const (
	maxSize       = 16 << 20
	maxDepth      = 256
	maxContainer  = 1 << 16
	maxValueCount = 1 << 20
)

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

// Encode encodes one supported value with canonical, shortest-width MessagePack
// markers. Supported values are nil, bool, uint64, negative int64, float32,
// float64, string, []byte, Ext, []any, and Map. float32 and float64 retain their
// respective MessagePack markers; integer widths are minimized.
func Encode(v any) ([]byte, error) {
	measure := encoder{size: 0}
	if err := measure.value(v, 1); err != nil {
		return nil, err
	}
	out := make([]byte, 0, measure.size)
	w := encoder{out: out}
	if err := w.write(v, 1); err != nil {
		return nil, err
	}
	return w.out, nil
}

// Decode parses exactly one canonical MessagePack value. It rejects unsupported
// markers, non-canonical widths, invalid UTF-8, excessive nesting/count/size,
// truncated input, and trailing bytes. EXT values are returned as Ext without
// interpreting their type-specific payloads.
func Decode(data []byte) (any, error) {
	if len(data) == 0 {
		return nil, errors.New("msgpack: empty input")
	}
	if len(data) > maxSize {
		return nil, errors.New("msgpack: input exceeds size limit")
	}
	d := decoder{data: data}
	v, err := d.value(1)
	if err != nil {
		return nil, err
	}
	if d.pos != len(data) {
		return nil, errors.New("msgpack: trailing bytes")
	}
	return v, nil
}

type encoder struct {
	out   []byte
	size  int
	nodes int
}

func (e *encoder) addSize(n int) error {
	if n < 0 || n > maxSize-e.size {
		return errors.New("msgpack: encoded value exceeds size limit")
	}
	e.size += n
	return nil
}

func (e *encoder) addNode() error {
	if e.nodes >= maxValueCount {
		return errors.New("msgpack: value count exceeds limit")
	}
	e.nodes++
	return nil
}

func (e *encoder) value(v any, depth int) error {
	if err := e.addNode(); err != nil {
		return err
	}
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
		if len(x) > maxSize {
			return errors.New("msgpack: string exceeds size limit")
		}
		return e.addSize(strHeaderSize(len(x)) + len(x))
	case []byte:
		if len(x) > maxSize {
			return errors.New("msgpack: binary value exceeds size limit")
		}
		return e.addSize(binHeaderSize(len(x)) + len(x))
	case Ext:
		if len(x.Data) > maxSize {
			return errors.New("msgpack: extension value exceeds size limit")
		}
		return e.addSize(extHeaderSize(len(x.Data)) + len(x.Data))
	case []any:
		if depth > maxDepth {
			return errors.New("msgpack: nesting depth exceeds limit")
		}
		if len(x) > maxContainer {
			return errors.New("msgpack: array count exceeds limit")
		}
		if err := e.addSize(arrayHeaderSize(len(x))); err != nil {
			return err
		}
		for _, item := range x {
			if err := e.value(item, depth+1); err != nil {
				return err
			}
		}
		return nil
	case Map:
		if depth > maxDepth {
			return errors.New("msgpack: nesting depth exceeds limit")
		}
		if len(x) > maxContainer {
			return errors.New("msgpack: map count exceeds limit")
		}
		if err := e.addSize(mapHeaderSize(len(x))); err != nil {
			return err
		}
		for _, entry := range x {
			if err := e.value(entry.Key, depth+1); err != nil {
				return fmt.Errorf("msgpack: map key: %w", err)
			}
			if err := e.value(entry.Value, depth+1); err != nil {
				return err
			}
		}
		return nil
	default:
		return fmt.Errorf("msgpack: unsupported Go value type %T", v)
	}
}

func (e *encoder) write(v any, depth int) error {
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
		e.writeBytes(x)
	case Ext:
		e.writeExt(x)
	case []any:
		e.writeArrayHeader(len(x))
		for _, item := range x {
			if err := e.write(item, depth+1); err != nil {
				return err
			}
		}
	case Map:
		e.writeMapHeader(len(x))
		for _, entry := range x {
			if err := e.write(entry.Key, depth+1); err != nil {
				return err
			}
			if err := e.write(entry.Value, depth+1); err != nil {
				return err
			}
		}
	default:
		return fmt.Errorf("msgpack: unsupported Go value type %T", v)
	}
	return nil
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

func (e *encoder) writeBytes(v []byte) {
	n := len(v)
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
	e.out = append(e.out, v...)
}

func (e *encoder) writeExt(v Ext) {
	n := len(v.Data)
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
	e.out = append(e.out, byte(v.Type))
	e.out = append(e.out, v.Data...)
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

type decoder struct {
	data  []byte
	pos   int
	nodes int
}

func (d *decoder) take(n uint64) ([]byte, error) {
	remaining := len(d.data) - d.pos
	if n > uint64(remaining) {
		return nil, errors.New("msgpack: truncated input")
	}
	start := d.pos
	d.pos += int(n)
	return d.data[start:d.pos], nil
}

func (d *decoder) byte() (byte, error) {
	b, err := d.take(1)
	if err != nil {
		return 0, err
	}
	return b[0], nil
}

func (d *decoder) uint(width uint64) (uint64, error) {
	b, err := d.take(width)
	if err != nil {
		return 0, err
	}
	switch width {
	case 1:
		return uint64(b[0]), nil
	case 2:
		return uint64(binary.BigEndian.Uint16(b)), nil
	case 4:
		return uint64(binary.BigEndian.Uint32(b)), nil
	case 8:
		return binary.BigEndian.Uint64(b), nil
	default:
		return 0, errors.New("msgpack: invalid integer width")
	}
}

func (d *decoder) value(depth int) (any, error) {
	if d.nodes >= maxValueCount {
		return nil, errors.New("msgpack: value count exceeds limit")
	}
	d.nodes++
	marker, err := d.byte()
	if err != nil {
		return nil, err
	}
	switch {
	case marker <= 0x7f:
		return uint64(marker), nil
	case marker >= 0xe0:
		return int64(int8(marker)), nil
	case marker >= 0xa0 && marker <= 0xbf:
		return d.stringValue(uint64(marker & 0x1f))
	case marker >= 0x90 && marker <= 0x9f:
		return d.array(uint64(marker&0x0f), depth)
	case marker >= 0x80 && marker <= 0x8f:
		return d.mapping(uint64(marker&0x0f), depth)
	}

	switch marker {
	case 0xc0:
		return nil, nil
	case 0xc2:
		return false, nil
	case 0xc3:
		return true, nil
	case 0xc4:
		n, e := d.uint(1)
		if e != nil {
			return nil, e
		}
		return d.bytesValue(n)
	case 0xc5:
		n, e := d.uint(2)
		if e != nil {
			return nil, e
		}
		if n <= 0xff {
			return nil, errors.New("msgpack: non-canonical bin16 length")
		}
		return d.bytesValue(n)
	case 0xc6:
		n, e := d.uint(4)
		if e != nil {
			return nil, e
		}
		if n <= 0xffff {
			return nil, errors.New("msgpack: non-canonical bin32 length")
		}
		return d.bytesValue(n)
	case 0xc7:
		n, e := d.uint(1)
		if e != nil {
			return nil, e
		}
		if isFixExtLength(n) {
			return nil, errors.New("msgpack: non-canonical ext8 length")
		}
		return d.extValue(n)
	case 0xc8:
		n, e := d.uint(2)
		if e != nil {
			return nil, e
		}
		if n <= 0xff {
			return nil, errors.New("msgpack: non-canonical ext16 length")
		}
		return d.extValue(n)
	case 0xc9:
		n, e := d.uint(4)
		if e != nil {
			return nil, e
		}
		if n <= 0xffff {
			return nil, errors.New("msgpack: non-canonical ext32 length")
		}
		return d.extValue(n)
	case 0xca:
		b, e := d.take(4)
		if e != nil {
			return nil, e
		}
		return math.Float32frombits(binary.BigEndian.Uint32(b)), nil
	case 0xcb:
		b, e := d.take(8)
		if e != nil {
			return nil, e
		}
		return math.Float64frombits(binary.BigEndian.Uint64(b)), nil
	case 0xcc:
		v, e := d.uint(1)
		if e != nil {
			return nil, e
		}
		if v <= 0x7f {
			return nil, errors.New("msgpack: non-canonical uint8")
		}
		return v, nil
	case 0xcd:
		v, e := d.uint(2)
		if e != nil {
			return nil, e
		}
		if v <= 0xff {
			return nil, errors.New("msgpack: non-canonical uint16")
		}
		return v, nil
	case 0xce:
		v, e := d.uint(4)
		if e != nil {
			return nil, e
		}
		if v <= 0xffff {
			return nil, errors.New("msgpack: non-canonical uint32")
		}
		return v, nil
	case 0xcf:
		v, e := d.uint(8)
		if e != nil {
			return nil, e
		}
		if v <= 0xffffffff {
			return nil, errors.New("msgpack: non-canonical uint64")
		}
		return v, nil
	case 0xd0:
		v, e := d.uint(1)
		if e != nil {
			return nil, e
		}
		signed := int64(int8(v))
		if signed >= -32 {
			return nil, errors.New("msgpack: non-canonical int8")
		}
		return signed, nil
	case 0xd1:
		v, e := d.uint(2)
		if e != nil {
			return nil, e
		}
		signed := int64(int16(v))
		if signed >= math.MinInt8 {
			return nil, errors.New("msgpack: non-canonical int16")
		}
		return signed, nil
	case 0xd2:
		v, e := d.uint(4)
		if e != nil {
			return nil, e
		}
		signed := int64(int32(v))
		if signed >= math.MinInt16 {
			return nil, errors.New("msgpack: non-canonical int32")
		}
		return signed, nil
	case 0xd3:
		v, e := d.uint(8)
		if e != nil {
			return nil, e
		}
		signed := int64(v)
		if signed >= math.MinInt32 {
			return nil, errors.New("msgpack: non-canonical int64")
		}
		return signed, nil
	case 0xd4:
		return d.fixExtValue(1)
	case 0xd5:
		return d.fixExtValue(2)
	case 0xd6:
		return d.fixExtValue(4)
	case 0xd7:
		return d.fixExtValue(8)
	case 0xd8:
		return d.fixExtValue(16)
	case 0xd9:
		n, e := d.uint(1)
		if e != nil {
			return nil, e
		}
		if n <= 31 {
			return nil, errors.New("msgpack: non-canonical str8 length")
		}
		return d.stringValue(n)
	case 0xda:
		n, e := d.uint(2)
		if e != nil {
			return nil, e
		}
		if n <= 0xff {
			return nil, errors.New("msgpack: non-canonical str16 length")
		}
		return d.stringValue(n)
	case 0xdb:
		n, e := d.uint(4)
		if e != nil {
			return nil, e
		}
		if n <= 0xffff {
			return nil, errors.New("msgpack: non-canonical str32 length")
		}
		return d.stringValue(n)
	case 0xdc:
		n, e := d.uint(2)
		if e != nil {
			return nil, e
		}
		if n <= 15 {
			return nil, errors.New("msgpack: non-canonical array16 count")
		}
		return d.array(n, depth)
	case 0xdd:
		n, e := d.uint(4)
		if e != nil {
			return nil, e
		}
		if n <= 0xffff {
			return nil, errors.New("msgpack: non-canonical array32 count")
		}
		return d.array(n, depth)
	case 0xde:
		n, e := d.uint(2)
		if e != nil {
			return nil, e
		}
		if n <= 15 {
			return nil, errors.New("msgpack: non-canonical map16 count")
		}
		return d.mapping(n, depth)
	case 0xdf:
		n, e := d.uint(4)
		if e != nil {
			return nil, e
		}
		if n <= 0xffff {
			return nil, errors.New("msgpack: non-canonical map32 count")
		}
		return d.mapping(n, depth)
	default:
		return nil, fmt.Errorf("msgpack: unsupported or reserved marker 0x%02x", marker)
	}
}

func isFixExtLength(n uint64) bool {
	switch n {
	case 1, 2, 4, 8, 16:
		return true
	default:
		return false
	}
}

func (d *decoder) extValue(n uint64) (Ext, error) {
	if n > maxSize {
		return Ext{}, errors.New("msgpack: extension value exceeds size limit")
	}
	typ, err := d.byte()
	if err != nil {
		return Ext{}, err
	}
	payload, err := d.take(n)
	if err != nil {
		return Ext{}, err
	}
	data := make([]byte, len(payload))
	copy(data, payload)
	return Ext{Type: int8(typ), Data: data}, nil
}

func (d *decoder) fixExtValue(n uint64) (Ext, error) {
	return d.extValue(n)
}

func (d *decoder) checkContainer(count uint64, depth int, multiplier uint64) (int, error) {
	if depth > maxDepth {
		return 0, errors.New("msgpack: nesting depth exceeds limit")
	}
	if count > maxContainer {
		return 0, errors.New("msgpack: container count exceeds limit")
	}
	if count > uint64(maxValueCount-d.nodes)/multiplier {
		return 0, errors.New("msgpack: value count exceeds limit")
	}
	slots := count * multiplier
	if slots > uint64(len(d.data)-d.pos) {
		return 0, errors.New("msgpack: container children exceed remaining input")
	}
	return int(count), nil
}

func (d *decoder) array(count uint64, depth int) ([]any, error) {
	n, err := d.checkContainer(count, depth, 1)
	if err != nil {
		return nil, err
	}
	items := make([]any, n)
	for i := range items {
		items[i], err = d.value(depth + 1)
		if err != nil {
			return nil, err
		}
	}
	return items, nil
}

func (d *decoder) mapping(count uint64, depth int) (Map, error) {
	n, err := d.checkContainer(count, depth, 2)
	if err != nil {
		return nil, err
	}
	entries := make(Map, n)
	for i := range entries {
		entries[i].Key, err = d.value(depth + 1)
		if err != nil {
			return nil, err
		}
		entries[i].Value, err = d.value(depth + 1)
		if err != nil {
			return nil, err
		}
	}
	return entries, nil
}

func (d *decoder) stringValue(n uint64) (string, error) {
	if n > maxSize {
		return "", errors.New("msgpack: string exceeds size limit")
	}
	b, err := d.take(n)
	if err != nil {
		return "", err
	}
	if !utf8.Valid(b) {
		return "", errors.New("msgpack: invalid UTF-8 string")
	}
	return string(b), nil
}

func (d *decoder) bytesValue(n uint64) ([]byte, error) {
	if n > maxSize {
		return nil, errors.New("msgpack: binary value exceeds size limit")
	}
	b, err := d.take(n)
	if err != nil {
		return nil, err
	}
	out := make([]byte, len(b))
	copy(out, b)
	return out, nil
}
