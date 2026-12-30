package frame

import (
	"fmt"
	"unicode/utf8"

	"github.com/shamir-db/shamir-db-go/internal/msgpack"
	"github.com/shamir-db/shamir-db-go/internal/session/crypto"
	"github.com/shamir-db/shamir-db-go/internal/session/fault"
)

// reader takes positional MessagePack apart in place. Like the server's own
// reader it accepts every width of a length or a number; internal/msgpack
// accepts only the shortest. After the first failure every read gives zero.
type reader struct {
	rest    []byte
	what    string
	item    int
	failure error
	// unsignedOnly refuses a signed marker even for a value that is not negative.
	unsignedOnly bool
}

// begin is the one way from the bytes of the peer to a reader. limit is the
// one of the stage, MaxBeforeLogin or MaxAfterLogin: a longer frame is refused
// before a byte of it is looked at. What is left is exactly one value. Counts
// in it promise nothing: memory is taken only for elements that are there.
func begin(in []byte, what string, limit int) *reader {
	r := &reader{rest: in, what: what}
	if len(in) > limit {
		large := tooLarge(fault.Protocol, uint64(len(in)), limit)
		large.Step = what
		r.failure = large
		return r
	}
	switch size := extent(in); {
	case size < 0:
		r.fail("malformed or truncated")
	case size != len(in):
		r.fail("bytes after the value")
	}
	return r
}

// open begins a frame that is an array of count elements.
func open(in []byte, what string, limit int, count uint64) *reader {
	r := begin(in, what, limit)
	if n := r.array(); r.ok() && n != count {
		r.fail(fmt.Sprintf("an array of %d elements, not %d", n, count))
	}
	return r
}

// openTagged is open for a frame whose first element is tag.
func openTagged(in []byte, what string, limit int, tag, count uint64) *reader {
	r := open(in, what, limit, count)
	if got := r.uint(); r.ok() && got != tag {
		r.fail("another frame")
	}
	return r
}

func (r *reader) fail(reason string) {
	if r.ok() {
		r.failure = fault.New(fault.Protocol, fault.CodeLayout, r.what, fmt.Sprintf("element %d: %s", r.item, reason))
	}
}

func (r *reader) ok() bool { return r.failure == nil }

// sealed returns v, or its zero value and the error of r.
func sealed[T any](v T, r *reader) (T, error) {
	if !r.ok() {
		var zero T
		return zero, r.failure
	}
	return v, nil
}

func (r *reader) take(n uint64) []byte {
	if !r.ok() {
		return nil
	}
	if n > uint64(len(r.rest)) {
		r.fail("truncated")
		return nil
	}
	out := r.rest[:n]
	r.rest = r.rest[n:]
	return out
}

// marker returns the never used 0xc1 when nothing is left.
func (r *reader) marker() byte {
	b := r.take(1)
	if len(b) == 0 {
		return 0xc1
	}
	return b[0]
}

func (r *reader) number(width uint64) uint64 {
	var n uint64
	for _, b := range r.take(width) {
		n = n<<8 | uint64(b)
	}
	return n
}

func (r *reader) array() uint64 {
	switch m := r.marker(); {
	case m >= 0x90 && m <= 0x9f:
		return uint64(m & 0x0f)
	case m == 0xdc:
		return r.number(2)
	case m == 0xdd:
		return r.number(4)
	}
	r.fail("not an array")
	return 0
}

// atArray reports whether an array is next.
func (r *reader) atArray() bool {
	return r.ok() && len(r.rest) > 0 && (r.rest[0]&0xf0 == 0x90 || r.rest[0] == 0xdc || r.rest[0] == 0xdd)
}

func (r *reader) mapping() uint64 {
	switch m := r.marker(); {
	case m >= 0x80 && m <= 0x8f:
		return uint64(m & 0x0f)
	case m == 0xde:
		return r.number(2)
	case m == 0xdf:
		return r.number(4)
	}
	r.fail("not a map")
	return 0
}

func (r *reader) uint() uint64 {
	r.item++
	m := r.marker()
	switch {
	case m <= 0x7f:
		return uint64(m)
	case m >= 0xcc && m <= 0xcf:
		return r.number(uint64(1) << (m - 0xcc))
	case m >= 0xd0 && m <= 0xd3 && !r.unsignedOnly:
		width := uint64(1) << (m - 0xd0)
		n := r.number(width)
		if n>>(8*width-1) == 0 {
			return n
		}
	}
	r.fail("not an unsigned number")
	return 0
}

// upTo is a number not above limit.
func (r *reader) upTo(limit uint64) uint64 {
	n := r.uint()
	if n > limit {
		r.fail("out of range")
		return 0
	}
	return n
}

func (r *reader) bin() []byte {
	r.item++
	m := r.marker()
	if m < 0xc4 || m > 0xc6 {
		r.fail("not binary")
		return nil
	}
	return r.take(r.number(uint64(1) << (m - 0xc4)))
}

func (r *reader) exact(size int) []byte {
	b := r.bin()
	if r.ok() && len(b) != size {
		r.fail(fmt.Sprintf("%d bytes, not %d", len(b), size))
		return nil
	}
	return b
}

func (r *reader) bin32() (out [32]byte) {
	copy(out[:], r.exact(32))
	return out
}

func (r *reader) bin64() (out [64]byte) {
	copy(out[:], r.exact(64))
	return out
}

func (r *reader) secret32() crypto.Secret { return crypto.NewSecret(r.exact(32)) }

func (r *reader) text() string {
	r.item++
	var b []byte
	switch m := r.marker(); {
	case m >= 0xa0 && m <= 0xbf:
		b = r.take(uint64(m & 0x1f))
	case m >= 0xd9 && m <= 0xdb:
		b = r.take(r.number(uint64(1) << (m - 0xd9)))
	default:
		r.fail("not text")
	}
	if !utf8.Valid(b) {
		r.fail("not UTF-8")
		return ""
	}
	return string(b)
}

func (r *reader) boolean() bool {
	r.item++
	switch r.marker() {
	case 0xc2:
		return false
	case 0xc3:
		return true
	}
	r.fail("not a boolean")
	return false
}

// none consumes a nil, if one is next, and counts it as an element.
func (r *reader) none() bool {
	if !r.ok() || len(r.rest) == 0 || r.rest[0] != 0xc0 {
		return false
	}
	r.item++
	r.rest = r.rest[1:]
	return true
}

// skip passes over the next value, whatever it is.
func (r *reader) skip() {
	r.item++
	if size := extent(r.rest); size >= 0 {
		r.take(uint64(size))
		return
	}
	r.fail("malformed")
}

// extent returns the length of the first value of b, or -1. It takes no memory
// and does not recurse: every element of a container needs a byte of b.
func extent(b []byte) int {
	size := uint64(len(b))
	owed, pos := uint64(1), uint64(0)
	for ; owed > 0; owed-- {
		if pos >= size {
			return -1
		}
		m := b[pos]
		pos++
		var body, items uint64
		// width is the size of a length that follows the marker.
		var width uint64
		switch {
		case m <= 0x7f, m >= 0xe0, m == 0xc0, m == 0xc2, m == 0xc3:
		case m <= 0x8f:
			items = 2 * uint64(m&0x0f)
		case m <= 0x9f:
			items = uint64(m & 0x0f)
		case m <= 0xbf:
			body = uint64(m & 0x1f)
		case m == 0xc1:
			return -1
		case m <= 0xc6:
			width = 1 << (m - 0xc4)
		case m <= 0xc9:
			width = 1 << (m - 0xc7)
			body = 1
		case m == 0xca:
			body = 4
		case m == 0xcb:
			body = 8
		case m <= 0xcf:
			body = 1 << (m - 0xcc)
		case m <= 0xd3:
			body = 1 << (m - 0xd0)
		case m <= 0xd8:
			body = 1 + 1<<(m-0xd4)
		case m <= 0xdb:
			width = 1 << (m - 0xd9)
		case m <= 0xdd:
			width = 2 << (m - 0xdc)
		default:
			width = 2 << (m - 0xde)
		}
		if width > 0 {
			if width > size-pos {
				return -1
			}
			var n uint64
			for _, x := range b[pos : pos+width] {
				n = n<<8 | uint64(x)
			}
			pos += width
			switch {
			case m <= 0xdb:
				body += n
			case m <= 0xdd:
				items = n
			default:
				items = 2 * n
			}
		}
		if body > size-pos {
			return -1
		}
		pos += body
		if owed-1+items > size-pos {
			return -1
		}
		owed += items
	}
	return int(pos)
}

// pack encodes one positional frame.
func pack(what string, items ...any) ([]byte, error) {
	out, err := msgpack.Encode(items)
	if err != nil {
		return nil, fault.Wrap(fault.Local, fault.CodeInput, what, "the frame can not be written", err)
	}
	return out, nil
}
