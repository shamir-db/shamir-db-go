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
	Members Hidden[value.Object]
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
	for _, member := range entry.Members.Get() {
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

// Waits reports whether an operation of a batch waits for another one.
func Waits(operation value.Object) bool {
	waits := false
	Entry{Members: Hide(operation)}.references(func(string) { waits = true })
	return waits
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

// CheckCompared refuses a comparison with the whole result of an operation that gives
// rows, or with a whole row of it. No value is equal to one, so Ne and NotIn would hold for
// every record. The result of a call may be a plain value and is let through.
func CheckCompared(entries []Entry) error {
	for _, entry := range entries {
		c := comparisons{entries: entries}
		members := entry.Members.Get()
		c.entry(members)
		if c.found == nil {
			continue
		}
		s := speaker{path: c.found, words: []string{Quote("operation", entry.Alias)}}
		s.entry(members)
		return In(Refuse("a result and a row of it are equal to no value: compare a Column, a Field of a row, or the Count"), s.words...)
	}
	return nil
}

// comparisons looks through an operation for the first comparison with whole rows.
type comparisons struct {
	entries []Entry
	// path leads to the node that is looked at, found to the wrong reference.
	path, found []step
}

// inside looks at one part of a node.
func (c *comparisons) inside(s step, look func(any), node any) {
	if c.found != nil || len(c.path) > maxDepth {
		return
	}
	c.path = append(c.path, s)
	look(node)
	c.path = c.path[:len(c.path)-1]
}

func (c *comparisons) member(name string, look func(any), node any) {
	c.inside(step{name: name, index: -1}, look, node)
}

func (c *comparisons) items(look func(any), node any) {
	list, _ := node.([]any)
	for i, item := range list {
		c.inside(step{index: i}, look, item)
	}
}

// each looks at the members of an object that have a way to be looked at.
func (c *comparisons) each(node any, looks map[string]func(any)) {
	object, _ := node.(value.Object)
	for _, member := range object {
		if look := looks[member.Name]; look != nil {
			c.member(member.Name, look, member.Value)
		}
	}
}

func (c *comparisons) entry(node any) {
	values := func(list any) { c.items(c.value, list) }
	c.each(node, map[string]func(any){
		"where":    c.filter,
		"when":     c.filter,
		"group_by": func(group any) { c.each(group, map[string]func(any){"having": c.filter}) },
		"select": func(selection any) {
			column := func(item any) { c.each(item, map[string]func(any){"args": values, "input": c.value}) }
			c.each(selection, map[string]func(any){"items": func(items any) { c.items(column, items) }})
		},
		"values": func(records any) { c.items(c.data, records) },
		"set":    c.data,
		"key":    c.data,
		"value":  c.data,
		"params": values,
		"over":   c.value,
		"bind": func(bindings any) {
			object, _ := bindings.(value.Object)
			for _, binding := range object {
				c.member(binding.Name, c.value, binding.Value)
			}
		},
		"subscribe": func(sources any) {
			c.items(func(source any) { c.each(source, map[string]func(any){"filter": c.filter}) }, sources)
		},
	})
}

func (c *comparisons) filter(node any) {
	c.each(node, map[string]func(any){
		"filters":   func(filters any) { c.items(c.filter, filters) },
		"filter":    c.filter,
		"value":     c.compared,
		"values":    func(values any) { c.items(c.compared, values) },
		"from":      c.compared,
		"to":        c.compared,
		"left":      c.compared,
		"right":     c.compared,
		"expr_args": func(args any) { c.items(c.value, args) },
	})
}

func (c *comparisons) compared(node any) {
	if c.isWhole(node) {
		c.found = append(slices.Clone(c.path), step{name: "$query", index: -1})
		return
	}
	c.value(node)
}

// value looks for comparisons inside of a value.
func (c *comparisons) value(node any) {
	c.items(c.value, node)
	arguments := func(look func(any)) func(any) {
		return func(call any) {
			c.each(call, map[string]func(any){"args": func(args any) { c.items(look, args) }})
		}
	}
	c.each(node, map[string]func(any){
		"$fn":   arguments(c.value),
		"$expr": arguments(c.compared),
		"$cond": func(branches any) {
			c.each(branches, map[string]func(any){"if": c.filter, "then": c.value, "else": c.value})
		},
	})
}

// data looks at a record, whose names are those of the caller.
func (c *comparisons) data(node any) {
	c.items(c.data, node)
	object, _ := node.(value.Object)
	if marked, isMarked := Single(node, "$map"); isMarked {
		c.member("$map", c.fields, marked)
		return
	}
	if len(object) > 0 && isExpression(object) {
		c.value(node)
		return
	}
	c.fields(object)
}

func (c *comparisons) fields(node any) {
	object, _ := node.(value.Object)
	for _, member := range object {
		c.member(member.Name, c.data, member.Value)
	}
}

// isWhole reports whether a value is a reference that ends at rows.
func (c *comparisons) isWhole(node any) bool {
	object, _ := node.(value.Object)
	if len(object) == 0 || object[0].Name != "$query" {
		return false
	}
	alias, _ := object[0].Value.(string)
	path, _ := memberOf(node, "path").(string)
	for _, entry := range c.entries {
		if AliasOf(entry.Alias) == AliasOf(alias) {
			return endsInRows(entry.Members.Get(), path)
		}
	}
	return false
}

// stage is where the path of a reference has come to.
type stage uint8

const (
	// atValue is one value or a list of them.
	atValue stage = iota
	// atRows is a list of rows, or one row.
	atRows
	// atResults are the results of a body inside, by their aliases.
	atResults
)

func stageOf(entry value.Object) stage {
	if len(entry) == 0 {
		return atValue
	}
	switch entry[0].Name {
	case "from", "insert_into", "update", "set", "delete_from":
		return atRows
	case "batch", "over":
		return atResults
	}
	return atValue
}

// endsInRows follows a path into the result of an operation. One that is malformed or leads
// to nothing is refused later.
func endsInRows(entry value.Object, path string) bool {
	at := stageOf(entry)
	inRow := false
	for path != "" {
		if index, isIndex := strings.CutPrefix(path, "["); isIndex {
			digits, rest, closed := strings.Cut(index, "]")
			if !closed || strings.Trim(digits, "0123456789") != "" {
				return false
			}
			inRow = inRow || at == atRows
			path = rest
			continue
		}
		path = strings.TrimPrefix(path, ".")
		end := strings.IndexAny(path, ".[]")
		if end < 0 {
			end = len(path)
		}
		name := path[:end]
		if path = path[end:]; name == "" {
			return false
		}
		switch {
		case at == atResults:
			inner, found := nested(entry, name)
			if !found {
				return false
			}
			entry, at, inRow = inner, stageOf(inner), false
		case at == atRows && !inRow && name == "records":
			// The path begins with the records anyway.
		default:
			at = atValue
		}
	}
	return at != atValue
}

// nested is an operation of the body inside of another one.
func nested(entry value.Object, alias string) (inner value.Object, found bool) {
	body := memberOf(entry, "batch")
	if body == nil {
		body = memberOf(entry, "for_each")
	}
	queries, _ := memberOf(body, "queries").(value.Object)
	for _, query := range queries {
		if AliasOf(query.Name) == AliasOf(alias) {
			inner, found = query.Value.(value.Object)
			return inner, found
		}
	}
	return nil, false
}
