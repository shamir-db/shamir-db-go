package lower

import (
	"slices"
	"strconv"
	"strings"

	"github.com/shamir-db/shamir-db-go/internal/msgpack"
	"github.com/shamir-db/shamir-db-go/internal/named/tree"
	"github.com/shamir-db/shamir-db-go/internal/schema"
)

// columns are the output columns of a query: its selected items, then the grouping keys
// that are not selected.
type columns struct {
	// all: the query selects whole rows, which have no columns.
	all bool
	// visible finds a column by its label, for `order_by` and `having`; labels finds
	// it for a path of `$query`, where a key hides an item of the same label.
	visible, labels map[string]uint64
	// sources are the fields that the items show, nil for a computed one.
	sources [][]string
	// group are the slots of the grouping keys.
	group []uint64
}

// groupSlots are the output slots of the grouping keys.
func (c *columns) groupSlots() []any {
	slots := []any{}
	if c != nil {
		for _, slot := range c.group {
			slots = append(slots, slot)
		}
	}
	return slots
}

// pathOf gives a field path, or nil when the value is none.
func pathOf(node any) []string {
	if name, ok := node.(string); ok {
		return []string{name}
	}
	items, _ := tree.ItemsOf(node)
	path := make([]string, 0, len(items))
	for _, item := range items {
		name, ok := item.(string)
		if !ok {
			return nil
		}
		path = append(path, name)
	}
	if len(path) == 0 {
		return nil
	}
	return path
}

// defaultLabel is the label of an item without an alias, as the server gives it.
func defaultLabel(kind string, item any) string {
	text := func(name string) string {
		text, _ := get(item, name).(string)
		return text
	}
	withField := func(name string) string {
		if path := pathOf(get(item, "field")); path != nil {
			return name + "_" + strings.Join(path, ".")
		}
		return name
	}
	switch kind {
	case "field":
		if path := pathOf(get(item, "path")); path != nil {
			return path[len(path)-1]
		}
		return "field"
	case "count_all":
		return "count"
	case "aggregate":
		return strings.ToLower(withField(text("func")))
	case "aggregate_fn":
		return withField(text("name"))
	case "function":
		return text("name")
	}
	return "expr"
}

// columnsOf reads the columns of a query. What is wrong with an item is said when the
// item itself is lowered.
func columnsOf(query tree.Members, at *tree.Place) (*columns, error) {
	c := &columns{visible: map[string]uint64{}, labels: map[string]uint64{}}
	selection, _ := query.Get("select")
	items, listed := tree.ItemsOf(get(selection, "items"))
	kindOf := func(item any) string {
		kind, _ := get(item, "type").(string)
		return kind
	}
	if !listed {
		c.all = true
		c.sources = append(c.sources, nil)
	} else {
		c.all = slices.ContainsFunc(items, func(item any) bool { return kindOf(item) == "all" })
	}
	for i, item := range items {
		kind := kindOf(item)
		var source []string
		if kind == "field" {
			source = pathOf(get(item, "path"))
		}
		c.sources = append(c.sources, source)
		if kind == "" || c.all {
			continue
		}
		label, given := get(item, "alias").(string)
		if !given {
			label = defaultLabel(kind, item)
		}
		if _, twice := c.visible[label]; twice {
			return nil, at.Key("select").Key("items").Index(i).Refuse("two columns have the label %s: give one an alias", tree.Quote(label))
		}
		c.visible[label] = uint64(i)
		c.labels[label] = uint64(i)
	}
	grouping, _ := query.Get("group_by")
	keys, _ := tree.ItemsOf(get(grouping, "fields"))
	c.addKeys(keys)
	return c, nil
}

// addKeys gives each grouping key its slot: that of the item that selects it, or one
// after the items.
func (c *columns) addKeys(keys []any) {
	selected := map[string]uint64{}
	for i, source := range c.sources {
		if _, known := selected[joined(source)]; source != nil && !known {
			selected[joined(source)] = uint64(i)
		}
	}
	next := uint64(len(c.sources))
	for _, key := range keys {
		path := pathOf(key)
		if slot, known := selected[joined(path)]; known && path != nil {
			c.group = append(c.group, slot)
			continue
		}
		c.group = append(c.group, next)
		if path != nil {
			label := path[len(path)-1]
			if _, known := c.visible[label]; !known {
				c.visible[label] = next
			}
			c.labels[label] = next
		}
		next++
	}
}

// joined tells paths apart: a name with a quote in it is escaped.
func joined(path []string) string {
	var text strings.Builder
	for _, name := range path {
		text.WriteString(strconv.Quote(name))
	}
	return text.String()
}

// outputOf is the column that a single name means, if it is not simply the field.
func (c *columns) outputOf(node any) (slot uint64, ok bool) {
	path := pathOf(node)
	if len(path) != 1 || c.all {
		return 0, false
	}
	slot, ok = c.visible[path[0]]
	if !ok || slot >= uint64(len(c.sources)) || slices.Equal(c.sources[slot], path) {
		return 0, false
	}
	return slot, true
}

// readQuery lowers a query. Its columns are known before its clauses are read.
func (w *walk) readQuery(members []*schema.Member, m tree.Members, at *tree.Place, in scope) (msgpack.Map, error) {
	read, err := columnsOf(m, at)
	if err != nil {
		return nil, err
	}
	if table, given := m.Get("from"); given {
		in.repo = repoOfTable(table)
	}
	temporal, _ := m.Get("temporal")
	if read.all && get(temporal, "kind") == "history" {
		// The server adds these members only when they have ids.
		for _, name := range []string{"_version", "_ts"} {
			w.names.Note(in.repo, name, in.use)
		}
	}
	if err := unknown(members, m, at); err != nil {
		return nil, err
	}
	in.read = read
	entries := make(msgpack.Map, 0, len(members))
	for _, member := range members {
		in.outputs = member.Name == "group_by" || member.Name == "order_by"
		if entries, err = w.member(entries, member, m, at, in); err != nil {
			return nil, err
		}
	}
	return entries, nil
}

// place says what the next name of a path of `$query` means.
type place uint8

const (
	// inRecords: the records of an operation.
	inRecords place = iota
	// inRow: one record, or each of them.
	inRow
	// inValue: a value; every name in it is a field.
	inValue
	// inResults: the operations of a nested body.
	inResults
	// inTurns: the turns of a loop.
	inTurns
)

// placeOf is where the path into the result of an operation begins.
func placeOf(entry any) place {
	m, _ := tree.MembersOf(entry)
	body, nested := bodyOf(m)
	if nested && isObject(get(body, "queries")) {
		if m.Has("batch") {
			return inResults
		}
		return inTurns
	}
	if m.Has("call") {
		return inValue
	}
	return inRecords
}

// step is one step of a path: `[]`, `[3]` or `.name`.
type step struct {
	name    string
	index   uint64
	isIndex bool
	isAll   bool
}

// nextStep cuts the first step off a path.
func nextStep(path string) (next step, rest string, ok bool) {
	if inner, bracket := strings.CutPrefix(path, "["); bracket {
		digits, rest, closed := strings.Cut(inner, "]")
		if closed && digits == "" {
			return step{isAll: true}, rest, true
		}
		index, err := strconv.ParseUint(digits, 10, 64)
		return step{index: index, isIndex: true}, rest, closed && err == nil
	}
	path = strings.TrimPrefix(path, ".")
	end := strings.IndexAny(path, ".[]")
	if end < 0 {
		end = len(path)
	}
	return step{name: path[:end]}, path[end:], end > 0
}

// reference lowers `{"$query": alias, "path": ...}`.
func (w *walk) reference(node any, m tree.Members, at *tree.Place, in scope) (any, error) {
	name, err := textOf(node, at.Key("$query"))
	if err != nil {
		return nil, err
	}
	found, err := in.operation(name, at.Key("$query"))
	if err != nil {
		return nil, err
	}
	steps := []any{}
	if node, _ := m.Get("path"); node != nil {
		at := at.Key("path")
		path, err := textOf(node, at)
		if err == nil {
			steps, err = w.steps(path, found.entry, at, in)
		}
		if err != nil {
			return nil, err
		}
	}
	return msgpack.Map{{Key: w.num.refOp, Value: found.slot}, {Key: w.num.refSteps, Value: steps}}, nil
}

// steps lowers a path into the result of an operation.
func (w *walk) steps(path string, entry any, at *tree.Place, in scope) ([]any, error) {
	steps := []any{}
	where := placeOf(entry)
	for rest := path; rest != ""; {
		next, after, ok := nextStep(rest)
		if !ok {
			return nil, at.Refuse("the path is malformed at %s", tree.Quote(rest))
		}
		rest = after
		if next.isAll || next.isIndex {
			if next.isAll {
				steps = append(steps, w.num.stepAll)
			} else {
				steps = append(steps, one(w.num.stepIndex, next.index))
			}
			switch where {
			case inTurns:
				where = inResults
			case inRecords:
				where = inRow
			}
			continue
		}
		switch {
		case where == inResults || where == inTurns:
			nested, ok := nestedOperation(entry, next.name)
			if !ok {
				return nil, at.Refuse("there is no nested operation %s", tree.Quote(next.name))
			}
			steps = append(steps, one(w.num.stepResult, nested.slot))
			entry = nested.entry
			where = placeOf(entry)
		case where == inRecords && next.name == "records":
			// The records are what the path begins with anyway.
		case where == inRecords && next.name == "count":
			steps = append(steps, w.num.stepCount)
			where = inValue
		default:
			step, err := w.nameStep(next.name, where, entry, at, in)
			if err != nil {
				return nil, err
			}
			steps = append(steps, step)
			where = inValue
		}
	}
	return steps, nil
}

// nameStep lowers a name inside of a record: a column, the record id or a field.
func (w *walk) nameStep(name string, where place, entry any, at *tree.Place, in scope) (any, error) {
	if where == inRow {
		if slot, ok := w.labelsOf(entry)[name]; ok {
			return one(w.num.stepColumn, slot), nil
		}
		if name == "_id" {
			return w.num.stepIdentity, nil
		}
	}
	in.repo = repositoryOrMain(entry)
	id, err := w.field(name, at, in)
	if err != nil {
		return nil, err
	}
	return one(w.num.stepField, id), nil
}

// labelsOf are the columns of an operation that is read by others.
func (w *walk) labelsOf(entry any) map[string]uint64 {
	m, _ := tree.MembersOf(entry)
	if labels, known := w.labels[m.First()]; known {
		return labels
	}
	var labels map[string]uint64
	if m.Has("from") {
		// A query whose columns are wrong is refused where it stands.
		if read, err := columnsOf(m, nil); err == nil && !read.all {
			labels = read.labels
		}
	}
	w.labels[m.First()] = labels
	return labels
}

// nestedOperation finds an operation of a nested body by its alias.
func nestedOperation(entry any, name string) (found operation, ok bool) {
	m, _ := tree.MembersOf(entry)
	body, _ := bodyOf(m)
	operations, _ := tree.MembersOf(get(body, "queries"))
	for alias, inner := range operations.All() {
		if found.slot >= maxOperations {
			break
		}
		if base(alias) == base(name) {
			found.entry = inner
			return found, true
		}
		found.slot++
	}
	return operation{}, false
}
