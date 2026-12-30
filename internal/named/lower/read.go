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
	// names are the labels by their slots.
	names []string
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

// columnsOf reads the columns of a query. Two columns of one label are refused, because
// a reply could not name them, and so is a column beside the whole record. What else is
// wrong with an item is said when the item itself is lowered.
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
		all := slices.IndexFunc(items, func(item any) bool { return kindOf(item) == "all" })
		if c.all = all >= 0; c.all && len(items) > 1 {
			return nil, at.Key("select").Key("items").Index(all).Refuse(`"all" is the whole record and stands alone, without other columns`)
		}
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
		c.names = append(c.names, label)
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
			c.names = append(c.names, label)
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

// HistoryNames are the number and the time of a version in a history of whole records. The
// server adds them only when both have ids.
var HistoryNames = []string{"_version", "_ts"}

func isHistory(m tree.Members) bool {
	temporal, _ := m.Get("temporal")
	return get(temporal, "kind") == "history"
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
	if read.all && isHistory(m) {
		for _, name := range HistoryNames {
			w.names.Note(in.repo, name, Wish)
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

// target is an operation as the start of a path. Its entry may be of any size and not
// checked yet, so it is read once and not for every reference or step.
type target struct {
	where place
	// repo is the repository of its field names.
	repo string
	// columns are the slots of its output columns, by their labels.
	columns map[string]uint64
	// nested are the operations of its body, by their aliases.
	nested map[string]nestedTarget
}

type nestedTarget struct {
	slot   uint64
	target *target
}

// targetOf reads an operation that others refer to.
func (w *walk) targetOf(entry any) *target {
	m, _ := tree.MembersOf(entry)
	if known := w.targets[m.Identity()]; known != nil {
		return known
	}
	t := &target{where: inRecords, repo: repositoryOrMain(entry), nested: map[string]nestedTarget{}}
	w.targets[m.Identity()] = t
	body, _ := bodyOf(m)
	operations, isBody := tree.MembersOf(get(body, "queries"))
	switch {
	case isBody && m.Has("batch"):
		t.where = inResults
	case isBody:
		t.where = inTurns
	case m.Has("call"):
		t.where = inValue
	}
	slot := uint64(0)
	for name, inner := range operations.All() {
		if slot == maxEntries {
			break
		}
		if _, known := t.nested[base(name)]; !known {
			t.nested[base(name)] = nestedTarget{slot: slot, target: w.targetOf(inner)}
		}
		slot++
	}
	if m.Has("from") {
		// A query whose columns are wrong is refused where it stands.
		if read, err := columnsOf(m, nil); err == nil && !read.all {
			t.columns = read.labels
		}
	}
	return t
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
	from := w.targetOf(entry)
	where := from.where
	for rest := path; rest != ""; {
		next, after, ok := nextStep(rest)
		if !ok {
			return nil, at.Refuse("the path is malformed at %s", tree.Quote(rest))
		}
		rest = after
		var lowered any
		switch {
		case next.isAll || next.isIndex:
			lowered = w.num.stepAll
			if next.isIndex {
				lowered = one(w.num.stepIndex, next.index)
			}
			switch where {
			case inTurns:
				where = inResults
			case inRecords:
				where = inRow
			}
		case where == inResults || where == inTurns:
			nested, ok := from.nested[base(next.name)]
			if !ok {
				return nil, at.Refuse("there is no nested operation %s", tree.Quote(next.name))
			}
			lowered = one(w.num.stepResult, nested.slot)
			from = nested.target
			where = from.where
		case where == inRecords && next.name == "records":
			// The records are what the path begins with anyway.
			continue
		case where == inRecords && next.name == "count":
			lowered = w.num.stepCount
			where = inValue
		default:
			var err error
			if lowered, err = w.nameStep(next.name, where, from, at, in); err != nil {
				return nil, err
			}
			where = inValue
		}
		if err := w.countStep(lowered, at); err != nil {
			return nil, err
		}
		steps = append(steps, lowered)
	}
	return steps, nil
}

// countStep counts a step as the values that it is on the wire. Nobody limits one path;
// what the server limits is the request, and many paths hold as much as a long one.
func (w *walk) countStep(step any, at *tree.Place) error {
	w.stepValues++
	if _, isMap := step.(msgpack.Map); isMap {
		// The map, its key and its value.
		w.stepValues += 2
	}
	if w.stepValues > msgpack.MaxRequestValues {
		return at.Fail(tree.KindLimit, "a request holds at most %d values, the steps of its paths included", msgpack.MaxRequestValues)
	}
	return nil
}

// nameStep lowers a name inside of a record: a column, the record id or a field.
func (w *walk) nameStep(name string, where place, from *target, at *tree.Place, in scope) (any, error) {
	if where == inRow {
		if slot, ok := from.columns[name]; ok {
			return one(w.num.stepColumn, slot), nil
		}
		if name == "_id" {
			return w.num.stepIdentity, nil
		}
	}
	in.repo = from.repo
	id, err := w.field(name, at, in)
	if err != nil {
		return nil, err
	}
	return one(w.num.stepField, id), nil
}
