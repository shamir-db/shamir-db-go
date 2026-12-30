// Package canonical makes the bytes that a checksum or a tag is computed of. They do not
// depend on the wire: every client and the server make the same ones of the same
// operation, whatever ids its names have.
//
// All lengths and counts are 32 bits, all numbers are big-endian, a text is its length and
// its UTF-8 bytes, a flag is one byte, and a value that may be missing is 0, or 1 and the
// value.
//
// An operation is given in its named form, as package form makes it. A member that is left
// out counts as what the wire dictionary says for it.
package canonical

import (
	"encoding/binary"
	"fmt"
	"math"

	"github.com/shamir-db/shamir-db-go/internal/named/tree"
	"github.com/shamir-db/shamir-db-go/value"
)

// encoder gathers the bytes.
type encoder struct{ bytes []byte }

func (e *encoder) byte(number byte)     { e.bytes = append(e.bytes, number) }
func (e *encoder) uint16(number uint16) { e.bytes = binary.BigEndian.AppendUint16(e.bytes, number) }
func (e *encoder) uint32(number uint32) { e.bytes = binary.BigEndian.AppendUint32(e.bytes, number) }
func (e *encoder) uint64(number uint64) { e.bytes = binary.BigEndian.AppendUint64(e.bytes, number) }

func (e *encoder) float(number float64) { e.uint64(math.Float64bits(number)) }

func (e *encoder) flag(on bool) {
	if on {
		e.byte(1)
		return
	}
	e.byte(0)
}

// count writes how many items or bytes follow. A request is far smaller than the limit.
func (e *encoder) count(items int) { e.uint32(uint32(items)) }

func (e *encoder) data(bytes []byte) {
	e.count(len(bytes))
	e.bytes = append(e.bytes, bytes...)
}

func (e *encoder) text(text string) {
	e.count(len(text))
	e.bytes = append(e.bytes, text...)
}

func (e *encoder) texts(texts []string) {
	e.count(len(texts))
	for _, text := range texts {
		e.text(text)
	}
}

func (e *encoder) optionalText(text string, given bool) {
	e.flag(given)
	if given {
		e.text(text)
	}
}

func (e *encoder) optionalNumber(number uint64, given bool) {
	e.flag(given)
	if given {
		e.uint64(number)
	}
}

// reader reads the members of one object. The first one that has not the form of the
// member is remembered: it would be a mistake of this module.
type reader struct {
	of      string
	members value.Object
	err     *error
}

// open begins to read an operation. Its errors go to err.
func open(op value.Object, err *error) reader {
	of := ""
	if len(op) > 0 {
		of = op[0].Name
	}
	return reader{of: of, members: op, err: err}
}

func (r reader) get(name string) (node any, given bool) {
	node, given = tree.Get(r.members, name)
	return node, given && node != nil
}

func (r reader) fail(name string) {
	if *r.err == nil {
		*r.err = fmt.Errorf("canonical: the member %s of %s has another form", name, r.of)
	}
}

func (r reader) optionalText(name string) (text string, given bool) {
	node, given := r.get(name)
	if !given {
		return "", false
	}
	text, isText := tree.TextOf(node)
	if !isText {
		r.fail(name)
	}
	return text, true
}

func (r reader) text(name string) string {
	text, given := r.optionalText(name)
	if !given {
		r.fail(name)
	}
	return text
}

func (r reader) textOr(name, otherwise string) string {
	if text, given := r.optionalText(name); given {
		return text
	}
	return otherwise
}

// repo is the repository of an operation, `main` when it names none.
func (r reader) repo() string { return r.textOr("repo", "main") }

func (r reader) optionalFlag(name string) (on, given bool) {
	node, given := r.get(name)
	if !given {
		return false, false
	}
	on, isFlag := node.(bool)
	if !isFlag {
		r.fail(name)
	}
	return on, true
}

func (r reader) flag(name string) bool {
	on, _ := r.optionalFlag(name)
	return on
}

func (r reader) optionalNumber(name string) (number uint64, given bool) {
	node, given := r.get(name)
	if !given {
		return 0, false
	}
	view, err := tree.Look(node, nil)
	switch {
	case err == nil && view.Kind == tree.Uint:
		return view.Uint, true
	case err != nil || view.Kind != tree.Int || view.Int < 0:
		r.fail(name)
	}
	return uint64(view.Int), true
}

func (r reader) items(name string) []any {
	node, given := r.get(name)
	if !given {
		return nil
	}
	items, isList := tree.ItemsOf(node)
	if !isList {
		r.fail(name)
	}
	return items
}

func (r reader) texts(name string) []string { return r.textsOf(name, r.items(name)) }

func (r reader) textsOf(name string, items []any) []string {
	texts := make([]string, len(items))
	for i, item := range items {
		text, isText := tree.TextOf(item)
		if !isText {
			r.fail(name)
		}
		texts[i] = text
	}
	return texts
}

// object reads an object inside of this one.
func (r reader) object(name string) (inner reader, given bool) {
	node, given := r.get(name)
	if !given {
		return reader{}, false
	}
	return r.inside(name, node), true
}

func (r reader) inside(name string, node any) reader {
	members, isObject := node.(value.Object)
	if !isObject {
		r.fail(name)
	}
	return reader{of: r.of + "." + name, members: members, err: r.err}
}
