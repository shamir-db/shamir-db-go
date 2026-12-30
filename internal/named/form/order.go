package form

import (
	"slices"
	"strings"

	"github.com/shamir-db/shamir-db-go/internal/named/tree"
	"github.com/shamir-db/shamir-db-go/value"
)

// Entry is an operation of a batch: its members and what stands beside them.
type Entry struct {
	Alias   string
	Members value.Object
}

// AliasOf is the name of an alias: a leading `@` is no part of it.
func AliasOf(name string) string { return strings.TrimPrefix(name, "@") }

// CheckOrder refuses operations that wait for each other: none of them could begin. An
// alias that does not exist is found later, with its place.
func CheckOrder(entries []Entry) error {
	index := make(map[string]int, len(entries))
	for i, entry := range entries {
		index[AliasOf(entry.Alias)] = i
	}
	w := waiting{entries: entries, waits: make([][]int, len(entries)), states: make([]state, len(entries))}
	for i, entry := range entries {
		entry.references(func(alias string) {
			if other, known := index[AliasOf(alias)]; known {
				w.waits[i] = append(w.waits[i], other)
			}
		})
	}
	for i := range entries {
		if err := w.visit(i); err != nil {
			return err
		}
	}
	return nil
}

type state uint8

const (
	// open is an operation on the path, done one that leads to no circle.
	open state = iota + 1
	done
)

// waiting is the walk from each operation to those that it waits for.
type waiting struct {
	entries []Entry
	waits   [][]int
	states  []state
	path    []int
}

func (w *waiting) visit(i int) error {
	switch w.states[i] {
	case open:
		return w.refuse(w.path[slices.Index(w.path, i):])
	case done:
		return nil
	}
	w.states[i] = open
	w.path = append(w.path, i)
	for _, other := range w.waits[i] {
		if err := w.visit(other); err != nil {
			return err
		}
	}
	w.path = w.path[:len(w.path)-1]
	w.states[i] = done
	return nil
}

func (w *waiting) refuse(circle []int) error {
	first := Quote("operation", w.entries[circle[0]].Alias)
	if len(circle) == 1 {
		return In(Refuse("it waits for itself"), first)
	}
	names := make([]string, 0, len(circle))
	for _, i := range circle[1:] {
		names = append(names, tree.Quote(w.entries[i].Alias))
	}
	return In(Refuse("it waits for %s, which waits for it", strings.Join(names, ", which waits for ")), first)
}

// references finds the operations that an entry waits for. What stands in a body inside
// refers to that body, and a subscription waits for nothing.
func (entry Entry) references(found func(alias string)) {
	for _, member := range entry.Members {
		switch member.Name {
		case "batch", "for_each", "deliver":
		case "after":
			aliases, _ := member.Value.([]any)
			for _, alias := range aliases {
				name, _ := alias.(string)
				found(name)
			}
		case "bind":
			bindings, _ := member.Value.(value.Object)
			for _, binding := range bindings {
				references(binding.Value, 0, found)
			}
		default:
			references(member.Value, 0, found)
		}
	}
}

func references(node any, depth int, found func(alias string)) {
	if depth > maxDepth {
		return
	}
	switch node := node.(type) {
	case []any:
		for _, item := range node {
			references(item, depth+1, found)
		}
	case value.Object:
		if data, isMarked := Single(node, "$map"); isMarked {
			// Its names are data, whatever they look like.
			entries, _ := data.(value.Object)
			for _, entry := range entries {
				references(entry.Value, depth+2, found)
			}
			return
		}
		for _, member := range node {
			if alias, isText := member.Value.(string); isText && member.Name == "$query" {
				found(alias)
				continue
			}
			references(member.Value, depth+1, found)
		}
	}
}

// Single is the value of an object that has only this member.
func Single(node any, name string) (inner any, ok bool) {
	object, _ := node.(value.Object)
	if len(object) != 1 || object[0].Name != name {
		return nil, false
	}
	return object[0].Value, true
}
