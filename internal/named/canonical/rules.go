package canonical

import (
	"errors"
	"slices"
	"strings"

	"github.com/shamir-db/shamir-db-go/internal/named/tree"
	"github.com/shamir-db/shamir-db-go/value"
)

// maxDepth is how deep a list or a map in a rule is nested; the server takes no more.
const maxDepth = 64

var (
	errOnlyOlder = errors.New("a new migration takes no rule with OneOf, ForeignKey or Unique: add it by an AddSchemaRule of its own")
	errNever     = errors.New("a migration takes no rule with Scalar or Compare, which depend on more than the field: add it by an AddSchemaRule of its own")
	errDynamic   = errors.New("the default of a rule in a migration is a constant, not a function or another expression")
	errNull      = errors.New("the default of a rule in a migration is not null and has none in its list")
	errNoLiteral = errors.New("the value has no form in the checksum of a migration")
	errDepth     = errors.New("a value of a rule is nested deeper than 64 levels")
)

func (r reader) refuse(err error) {
	if *r.err == nil {
		*r.err = err
	}
}

// rules writes the rules of a table, in their order.
func (e *encoder) rules(r reader, form Form) {
	rules := r.items("schema")
	e.count(len(rules))
	for _, rule := range rules {
		e.rule(r.inside("schema", rule), form)
	}
}

func (e *encoder) rule(r reader, form Form) {
	e.texts(r.texts("path"))
	e.text(r.text("type"))
	for _, name := range []string{"required", "nullable", "unsigned"} {
		e.optionalFlag(r.optionalFlag(name))
	}
	e.bound(r, "min")
	e.bound(r, "max")
	for _, name := range []string{"len", "max_len", "min_len"} {
		e.optionalNumber(r.optionalNumber(name))
	}
	e.allowed(r, form)
	// Null is a default like any other, and none of a migration.
	fallback, given := tree.Get(r.members, "default")
	e.flag(given)
	if given {
		e.literal(r, fallback, form.literals(), 0)
	}
	e.optionalText(r.optionalText("array_of"))
	e.optionalText(r.optionalText("format"))
	for _, name := range []string{"scalar", "compare"} {
		if _, given := r.get(name); given {
			r.refuse(errNever)
		}
	}
	e.foreignKey(r, form)
	unique, given := r.optionalFlag("unique")
	if given && form == Current {
		r.refuse(errOnlyOlder)
	}
	e.optionalFlag(unique, given)
	e.flag(r.flag("auto_now"))
	e.flag(r.flag("auto_now_add"))
}

func (e *encoder) optionalFlag(on, given bool) {
	e.flag(given)
	if given {
		e.flag(on)
	}
}

// bound writes the least or the greatest number: 5 and 5.0 are different ones.
func (e *encoder) bound(r reader, name string) {
	node, given := r.get(name)
	e.flag(given)
	if !given {
		return
	}
	view, err := tree.Look(node, nil)
	switch {
	case err == nil && view.Kind == tree.Int:
		e.byte(0)
		e.uint64(uint64(view.Int))
	case err == nil && view.Kind == tree.Float && view.IsFinite():
		e.byte(1)
		e.float(view.Float)
	default:
		r.fail(name)
	}
}

// allowed writes the values of OneOf.
func (e *encoder) allowed(r reader, form Form) {
	_, given := r.get("one_of")
	e.flag(given)
	if !given {
		return
	}
	if form == Current {
		r.refuse(errOnlyOlder)
	}
	values := r.items("one_of")
	e.count(len(values))
	for _, allowed := range values {
		e.literal(r, allowed, storedTags, 0)
	}
}

// referenceActions are the numbers of what a foreign key does.
var referenceActions = map[string]byte{"no_action": 0, "restrict": 1, "cascade": 2, "set_null": 3}

func (e *encoder) foreignKey(r reader, form Form) {
	key, given := r.object("foreign_key")
	e.flag(given)
	if !given {
		return
	}
	if form == Current {
		r.refuse(errOnlyOlder)
	}
	e.text(key.text("ref_table"))
	e.text(key.text("ref_field"))
	for _, name := range []string{"on_delete", "on_update"} {
		number, known := referenceActions[key.textOr(name, "no_action")]
		if !known {
			key.fail(name)
		}
		e.byte(number)
	}
}

// tags are the numbers of the literals that are not the same everywhere. A map has none in a
// default, where neither it nor null can stand.
type tags struct{ text, bytes, list, entries byte }

var (
	storedTags  = tags{text: 6, bytes: 7, list: 8, entries: 10}
	defaultTags = tags{text: 6, bytes: 7, list: 8}
	olderTags   = tags{text: 5, bytes: 4, list: 6}
)

func (form Form) literals() tags {
	if form == BeforeFieldIDs {
		return olderTags
	}
	return defaultTags
}

const (
	tagNull  = 0
	tagBool  = 1
	tagInt   = 2
	tagFloat = 3
)

func (e *encoder) literal(r reader, node any, tags tags, depth int) {
	if depth > maxDepth {
		r.refuse(errDepth)
		return
	}
	view, err := tree.Look(node, nil)
	if err != nil {
		r.refuse(errNoLiteral)
		return
	}
	switch view.Kind {
	case tree.Null:
		if tags.entries == 0 {
			r.refuse(errNull)
		}
		e.byte(tagNull)
	case tree.Bool:
		e.byte(tagBool)
		e.flag(view.Bool)
	case tree.Int:
		e.byte(tagInt)
		e.uint64(uint64(view.Int))
	case tree.Float:
		if !view.IsFinite() {
			r.refuse(errNoLiteral)
		}
		e.byte(tagFloat)
		e.float(view.Float)
	case tree.Text, tree.Decimal:
		// The server knows a decimal as its text.
		e.byte(tags.text)
		e.text(view.Text)
	case tree.Bytes:
		e.byte(tags.bytes)
		e.data(view.Bytes)
	case tree.List:
		e.byte(tags.list)
		e.count(len(view.Items))
		for _, item := range view.Items {
			e.literal(r, item, tags, depth+1)
		}
	case tree.Object, tree.Map:
		if tags.entries == 0 {
			r.refuse(errDynamic)
			return
		}
		e.entries(r, view.Members, tags, depth)
	default:
		r.refuse(errNoLiteral)
	}
}

// entries writes a map in the order of its names.
func (e *encoder) entries(r reader, members tree.Members, tags tags, depth int) {
	var entries value.Object
	for name, node := range members.All() {
		entries = append(entries, value.Member{Name: name, Value: node})
	}
	slices.SortFunc(entries, func(a, b value.Member) int { return strings.Compare(a.Name, b.Name) })
	e.byte(tags.entries)
	e.count(len(entries))
	for _, entry := range entries {
		e.text(entry.Name)
		var inner encoder
		inner.literal(r, entry.Value, tags, depth+1)
		e.data(inner.bytes)
	}
}
