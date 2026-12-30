package tree

import (
	"fmt"
	"strconv"
	"strings"
)

// Limits of a request. The server has the same.
const (
	// MaxBytes is the size of the text.
	MaxBytes = 16 << 20
	// maxDepth is how deep arrays and objects are nested.
	maxDepth = 256
	// maxValues counts values and names together.
	maxValues = 1 << 21
)

// step leads from a value to one inside of it: a name, or an index when it is not -1.
type step struct {
	name  string
	index int
}

func (s step) append(path *strings.Builder) {
	if s.index >= 0 {
		path.WriteString("[" + strconv.Itoa(s.index) + "]")
		return
	}
	if isPlain(s.name) {
		path.WriteString("." + Clip(s.name))
		return
	}
	path.WriteString("[" + Quote(s.name) + "]")
}

// isPlain reports whether a name needs no quotes in a path.
func isPlain(name string) bool {
	for _, char := range []byte(name) {
		switch {
		case char >= 'a' && char <= 'z', char >= 'A' && char <= 'Z', char >= '0' && char <= '9':
		case char == '_', char == '$', char == '@', char == '-':
		default:
			return false
		}
	}
	return name != ""
}

// steps lead from the request to the value that is being read.
type steps []step

func (path steps) fail(kind Kind, message string) error {
	var text strings.Builder
	text.WriteByte('$')
	for _, step := range path {
		step.append(&text)
	}
	return &Error{Kind: kind, Path: text.String(), Message: message}
}

// Place is where a value stands in a request; nil is the request itself. The path is
// made only for a refusal. A tree is bounded before it is walked, so a place needs no
// depth.
type Place struct {
	parent *Place
	step   step
}

// Key is the place of a member.
func (at *Place) Key(name string) *Place {
	return &Place{parent: at, step: step{name: name, index: -1}}
}

// Index is the place of an item.
func (at *Place) Index(index int) *Place { return &Place{parent: at, step: step{index: index}} }

// Refuse says that the value in this place has not the form it needs.
func (at *Place) Refuse(format string, args ...any) error { return at.Fail(KindShape, format, args...) }

// Fail is a refusal of any kind in this place.
func (at *Place) Fail(kind Kind, format string, args ...any) error {
	var path steps
	for place := at; place != nil; place = place.parent {
		path = append(path, place.step)
	}
	for left, right := 0, len(path)-1; left < right; left, right = left+1, right-1 {
		path[left], path[right] = path[right], path[left]
	}
	return path.fail(kind, fmt.Sprintf(format, args...))
}
