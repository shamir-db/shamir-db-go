// Package lower turns the tree of a named request into the tree of the numeric wire.
//
// One walk serves every request. The tables of package schema say which members a type
// has, how its variants are told apart and what a left-out member stands for; a type
// that is written in another way in a named request has a function here. What a name
// becomes is decided by Names: the walk that lists the names of a request and the walk
// that makes its bytes are the same.
package lower

import (
	"fmt"
	"math"
	"strings"

	"github.com/shamir-db/shamir-db-go/internal/msgpack"
	"github.com/shamir-db/shamir-db-go/internal/named/tree"
	"github.com/shamir-db/shamir-db-go/internal/schema"
)

// Use says what becomes of a name that has no id.
type Use uint8

const (
	// Read: the name matches nothing.
	Read Use = iota
	// Wish: the name is registered where the user may do that. Without it the reply lacks
	// what the server puts under it.
	Wish
	// Write: the name has to be registered before the request is sent.
	Write
)

// Names answers for the dictionaries of the repositories.
type Names interface {
	// Field gives the id of a field name.
	Field(repo, name string, use Use, at *tree.Place) (uint64, error)
	// Note tells of a name that the server looks for and the request does not carry.
	Note(repo, name string, use Use)
	// Incarnation names the dictionary of a repository, if there is one.
	Incarnation(repo string) (incarnation [16]byte, ok bool)
}

// NeverIssued is the id that no dictionary gives: a name nobody has written, in a read.
// Further such names of a repository count down from it in lexical name order, matching the Rust
// named-form crate; this does not claim that every client uses that ordering.
const NeverIssued = math.MaxUint64

const (
	// queryVersion is the version of the query language that the server takes
	// (CURRENT_QUERY_LANG_VERSION).
	queryVersion = 5
	versionName  = "query_version"
)

const (
	// maxNesting is how deep filters, values and expressions stand inside of each other.
	maxNesting = 64
	// maxData is the same for stored data, the outermost value included.
	maxData = maxNesting + 1
	// maxBodies is how many operations stand inside of each other.
	maxBodies = 10
	// maxEntries is how many operations, bindings or results one body has.
	maxEntries = 1000
)

// walk is the state of one walk over one request.
type walk struct {
	*plan
	names Names
	// repos are the repositories to declare, declared those of the scope table that was
	// written.
	repos, declared []string
	// targets are the operations that a `$query` went through.
	targets map[tree.Identity]*target
	// stepValues counts what the steps of all paths take on the wire.
	stepValues int
}

// scope is what a value has to know of the place it stands in. Each step into a
// request passes its own copy.
type scope struct {
	repo string
	use  Use
	// subscribed: a subscription is compiled once and never sees a later name.
	subscribed bool
	// compared: the value is compared by a filter, not stored.
	compared bool
	operand  operandPlace
	// body are the operations that `$query` and `after` name, params the bindings.
	body   map[string]operation
	params map[string]uint64
	// bodies counts the operations around; the scope table stands at the root only.
	bodies int
	// nesting counts the filters, values or expressions around.
	nesting int
	// read are the columns of the query around, outputs says that a name may be one.
	read    *columns
	outputs bool
	// slot numbers the items of the list around.
	slot uint64
}

// operandPlace says which operand of a stored value is read.
type operandPlace uint8

const (
	// noOperand: a filter or an argument reads the row freely.
	noOperand operandPlace = iota
	insideOperand
	callArgument
)

// part is the scope of an operand inside of an operand.
func (in scope) part(place operandPlace) scope {
	if in.operand != noOperand {
		in.operand = place
	}
	return in
}

// deeper is the scope inside of the filter, value or expression in this place.
func (in scope) deeper(limit int, at *tree.Place) (scope, error) {
	if in.nesting >= limit {
		return in, at.Fail(tree.KindLimit, "nested deeper than %d levels", limit)
	}
	in.nesting++
	return in, nil
}

// Lowered is a request in the form of the wire.
type Lowered struct {
	Tree any
	// Repos is the scope table that Tree has: the place of a repository is its slot.
	Repos []string
}

// Request lowers one request. repos and readsOnly come from Repositories and ReadsOnly.
func Request(root any, names Names, repos []string, readsOnly bool) (Lowered, error) {
	plan, err := load()
	if err != nil {
		return Lowered{}, internal(err)
	}
	w := &walk{plan: plan, names: names, repos: repos, targets: map[tree.Identity]*target{}}
	lowered, err := w.request(root, readsOnly)
	return Lowered{Tree: lowered, Repos: w.declared}, err
}

func internal(err error) error { return (*tree.Place)(nil).Fail(tree.KindInternal, "%v", err) }

func (w *walk) request(root any, readsOnly bool) (any, error) {
	var at *tree.Place
	m, err := membersOf(root, at)
	if err != nil {
		return nil, err
	}
	op, given := m.Get("op")
	if !given {
		return nil, at.Key("op").Refuse("a request names itself in this member")
	}
	name, ok := op.(string)
	if !ok {
		return nil, at.Key("op").Refuse("expected the name of a request, found %s", tree.KindOf(op))
	}
	variant := w.root.Variant(name)
	if variant == nil {
		return nil, at.Key("op").Refuse("there is no request %s; expected one of %s", tree.Quote(name), variantsOf(w.root))
	}
	// Another version may have another shape, so this is judged first.
	if isMember(variant.Members.All(), versionName) {
		if err := currentVersion(m, at.Key(versionName)); err != nil {
			return nil, err
		}
	}
	in := scope{repo: mainRepo, use: Write}
	if readsOnly {
		in.use = Read
	}
	var addressed tree.Members
	switch name {
	case "create_cursor":
		query, _ := m.Get("query")
		addressed, _ = tree.MembersOf(query)
	case "get_record":
		addressed = m
	}
	in = in.inRepo(repositoryOf(addressed))
	m = m.Without("op")
	var payload any
	switch variant.Shape {
	case schema.ShapeUnit:
		if err := unknown(nil, m, at); err != nil {
			return nil, err
		}
		return variant.Number, nil
	case schema.ShapeNewtype:
		payload, err = w.flat(variant.Members.All()[0].Type.Type, m, at, in)
	default:
		payload, err = w.members(variant.Members.All(), m, at, in)
	}
	if err != nil {
		return nil, err
	}
	return one(variant.Number, payload), nil
}

// currentVersion: the server takes its own version only, and one that is left out is 0.
func currentVersion(m tree.Members, at *tree.Place) error {
	node, given := m.Get(versionName)
	if !given {
		return at.Refuse("the member is missing; expected %d", queryVersion)
	}
	view, err := tree.Look(node, at)
	if err != nil {
		return err
	}
	version, err := unsigned(view, math.MaxUint32, node, at)
	if err == nil && version != uint64(queryVersion) {
		err = at.Refuse("expected version %d, found %d", queryVersion, version)
	}
	return err
}

// inRepo changes the repository when the place names one.
func (in scope) inRepo(repo string, ok bool) scope {
	if ok {
		in.repo = repo
	}
	return in
}

func one(number uint64, payload any) msgpack.Map {
	return msgpack.Map{{Key: number, Value: payload}}
}

func membersOf(node any, at *tree.Place) (tree.Members, error) {
	members, ok := tree.MembersOf(node)
	if !ok {
		return members, at.Refuse("expected an object, found %s", tree.KindOf(node))
	}
	return members, nil
}

func textOf(node any, at *tree.Place) (string, error) {
	text, ok := tree.TextOf(node)
	if !ok {
		return "", at.Refuse("expected a string, found %s", tree.KindOf(node))
	}
	return text, nil
}

func variantsOf(typ *schema.Type) string {
	names := make([]string, 0, len(typ.Variants()))
	for _, variant := range typ.Variants() {
		names = append(names, variant.Name)
	}
	return strings.Join(names, ", ")
}

// members lowers a struct: its members in the order of their numbers.
func (w *walk) members(members []*schema.Member, m tree.Members, at *tree.Place, in scope) (msgpack.Map, error) {
	if err := unknown(members, m, at); err != nil {
		return nil, err
	}
	entries := make(msgpack.Map, 0, len(members))
	for _, member := range members {
		var err error
		if entries, err = w.member(entries, member, m, at, in); err != nil {
			return nil, err
		}
	}
	return entries, nil
}

// unknown refuses a name that is no member.
func unknown(members []*schema.Member, m tree.Members, at *tree.Place) error {
	for name := range m.All() {
		if isMember(members, name) {
			continue
		}
		if len(members) == 0 {
			return at.Key(name).Refuse("no member is expected here")
		}
		names := make([]string, 0, len(members))
		for _, member := range members {
			names = append(names, member.Name)
		}
		return at.Key(name).Refuse("there is no member %s; expected one of %s", tree.Quote(name), strings.Join(names, ", "))
	}
	return nil
}

func isMember(members []*schema.Member, name string) bool {
	for _, member := range members {
		if member.Name == name {
			return true
		}
	}
	return false
}

// member lowers one member and appends it, unless the wire leaves its value out.
func (w *walk) member(entries msgpack.Map, member *schema.Member, m tree.Members, at *tree.Place, in scope) (msgpack.Map, error) {
	node, given := m.Get(member.Name)
	ref := member.Type
	at = at.Key(member.Name)
	if given && node == nil && ref.Op == schema.OpOption && ref.Item().Op == schema.OpOption {
		// An option of an option: `null` is written, a left-out member is not.
		return append(entries, msgpack.Entry{Key: member.Number, Value: nil}), nil
	}
	var lowered any
	var err error
	switch {
	case ref.Is("OutputSlot"):
		if _, isText := node.(string); node != nil && !isText {
			return nil, at.Refuse("expected the label of the column, found %s", tree.KindOf(node))
		}
		lowered = in.slot
	case ref.Is("OutputSlots"), ref.Is("Scopes"):
		if given {
			return nil, at.Refuse("a named request does not carry this member")
		}
		if ref.Is("Scopes") {
			lowered, err = w.scopes(member.AlwaysWritten(), at, in)
		} else {
			lowered = in.read.groupSlots()
		}
	case given:
		lowered, err = w.value(ref, node, at, in)
	case member.Default != nil:
		lowered = member.Default.Value
	case ref.Op != schema.OpOption:
		err = at.Refuse("the member is missing")
	case !member.Optional:
		// Left out it would do more than its author may have meant.
		err = at.Refuse("the member is missing; write null if it is meant")
	}
	if err != nil {
		return nil, err
	}
	if member.Skipped(lowered) {
		return entries, nil
	}
	return append(entries, msgpack.Entry{Key: member.Number, Value: lowered}), nil
}

// scopes is the table of the dictionaries whose ids the request uses.
func (w *walk) scopes(required bool, at *tree.Place, in scope) ([]any, error) {
	table := []any{}
	if in.bodies > 0 {
		return table, nil
	}
	for _, repo := range w.repos {
		incarnation, ok := w.names.Incarnation(repo)
		switch {
		case ok:
			table = append(table, []any{repo, incarnation[:]})
			w.declared = append(w.declared, repo)
		case required:
			return nil, at.Fail(tree.KindName, "repository %s has no dictionary to declare", tree.Quote(repo))
		}
	}
	return table, nil
}

// value lowers one value by its type.
func (w *walk) value(ref *schema.Ref, node any, at *tree.Place, in scope) (any, error) {
	switch ref.Op {
	case schema.OpNamed:
		return w.named(ref.Type, node, at, in)
	case schema.OpOption:
		// An operand that is `null` is the value null: only the member that is left out says
		// that there is none.
		if node == nil && !ref.Item().Is("FilterValue") {
			return nil, nil
		}
		return w.value(ref.Item(), node, at, in)
	case schema.OpList:
		return w.list(ref.Item(), node, at, in)
	case schema.OpFixed:
		if items, _ := tree.ItemsOf(node); len(items) != ref.Len {
			return nil, at.Refuse("expected %d elements, found %d", ref.Len, len(items))
		}
		return w.list(ref.Args[0], node, at, in)
	default:
		return scalar(ref, node, at)
	}
}

func (w *walk) list(item *schema.Ref, node any, at *tree.Place, in scope) (any, error) {
	items, ok := tree.ItemsOf(node)
	if !ok {
		return nil, at.Refuse("expected an array, found %s", tree.KindOf(node))
	}
	lowered := make([]any, len(items))
	for i, node := range items {
		in.slot = uint64(i)
		inner, err := w.value(item, node, at.Index(i), in)
		if err != nil {
			return nil, err
		}
		lowered[i] = inner
	}
	return lowered, nil
}

// named lowers a type of the tables, by its own function when it has one.
func (w *walk) named(typ *schema.Type, node any, at *tree.Place, in scope) (any, error) {
	if own := w.values[typ.Index]; own != nil {
		return own(w, node, at, in)
	}
	switch typ.Kind {
	case schema.KindStruct:
		m, err := membersOf(node, at)
		if err != nil {
			return nil, err
		}
		return w.record(typ, m, at, in)
	case schema.KindEnum:
		return w.enum(typ, node, at, in)
	case schema.KindNewtype:
		return w.value(typ.Members.All()[0].Type, node, at, in)
	}
	return nil, internal(fmt.Errorf("the type %s has no named form", typ.Name))
}

func (w *walk) record(typ *schema.Type, m tree.Members, at *tree.Place, in scope) (any, error) {
	var entries msgpack.Map
	var err error
	if own := w.records[typ.Index]; own != nil {
		entries, err = own(w, typ.Members.All(), m, at, in)
	} else {
		entries, err = w.members(typ.Members.All(), m, at, in)
	}
	if err != nil {
		return nil, err
	}
	return entries, nil
}
