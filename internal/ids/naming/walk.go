package naming

import (
	"math"
	"strconv"

	"github.com/shamir-db/shamir-db-go/internal/msgpack"
	"github.com/shamir-db/shamir-db-go/internal/named"
	"github.com/shamir-db/shamir-db-go/internal/named/tree"
	"github.com/shamir-db/shamir-db-go/internal/schema"
	"github.com/shamir-db/shamir-db-go/internal/wire"
	"github.com/shamir-db/shamir-db-go/value"
)

// walk is one pass over a reply. The tables have accepted the reply before, so a type that
// is not the expected one is not looked for here again.
type walk struct {
	*tables
	plan   *Plan
	reader *wire.Reader
	names  Names
	// text: the result is a tree for a text, else values for Go.
	text bool
	// found are the names that were asked for, by repository and id.
	found map[string]map[uint64]string
	// missing are the ids without a name.
	missing, missingInFaults idSet
	// stack holds the members of the objects that are not finished.
	stack value.Object
	// granted are the subscriptions the server has granted.
	granted []uint64
}

// scope is what a value belongs to.
type scope struct {
	// op is the operation that is answered, body the operations around it.
	op   *named.Operation
	body []named.Operation
	// repo is the repository of the field ids.
	repo string
}

// of is the scope of an operation of a body.
func of(op *named.Operation, body []named.Operation) scope {
	return scope{op: op, body: body, repo: op.Repo}
}

func (w *walk) open() int { return len(w.stack) }

func (w *walk) push(name string, v any) {
	w.stack = append(w.stack, value.Member{Name: name, Value: v})
}

// close makes an object of the members since start.
func (w *walk) close(start int) any { return w.finish(start, false) }

// closeUser is close for an object whose names the user has chosen: in a text it is marked
// when it would read as something else.
func (w *walk) closeUser(start int) any { return w.finish(start, true) }

func (w *walk) finish(start int, ofUser bool) any {
	members := w.stack[start:]
	var object any
	if w.text {
		own := append(make(value.Object, 0, len(members)), members...)
		if ofUser {
			own = tree.UserMap(own)
		}
		object = own
	} else {
		entries := make(map[string]any, len(members))
		for _, member := range members {
			entries[member.Name] = member.Value
		}
		object = entries
	}
	clear(members)
	w.stack = w.stack[:start]
	return object
}

// reply names the root.
func (w *walk) reply(o *Opened) (*Reply, error) {
	var at *tree.Place
	number, payload := variantOf(o.tree)
	variant := w.root.VariantAt(number)
	if variant == nil {
		return nil, at.Refuse("the reply could not be read")
	}
	in := scope{body: w.plan.operations, repo: mainRepo}
	if (variant.Name == "cursor_page" || variant.Name == "record") && len(w.plan.operations) > 0 {
		in = of(&w.plan.operations[0], nil)
	}
	reply := &Reply{Kind: variant.Name}
	isTimeout := variant.Name == "as_of_visibility_timeout"
	if o.refused != nil {
		var err error
		if reply.Refusal, err = w.refusal(o.refused, at, in); err != nil {
			return nil, err
		}
		if !isTimeout {
			reply.Kind = "error"
		}
	}
	if variant.Name == "as_of_visibility_timeout" && reply.Refusal != nil {
		reply.Refusal.Requested = o.refused.requested
		reply.Refusal.VisibleThrough = o.refused.visibleThrough
		reply.Refusal.BlockingVersion = o.refused.blockingVersion
	}
	start := w.open()
	if w.text {
		w.push("kind", reply.Kind)
	}
	switch {
	case o.refused == nil || isTimeout:
		if err := w.beside(w.root, variant, payload, at, in); err != nil {
			return nil, err
		}
		if isTimeout && w.text {
			w.pushMeaning(reply.Refusal)
		}
	case w.text:
		w.pushMeaning(reply.Refusal)
		w.push("fault", w.faultObject(reply.Refusal.Fault))
		if reply.Refusal.Transaction != nil {
			w.push("transaction", reply.Refusal.Transaction)
		}
	}
	object := w.close(start)
	if members, ok := object.(map[string]any); ok {
		reply.Members = members
	} else if object, ok := object.(value.Object); ok {
		reply.tree = object
	}
	return reply, nil
}

const mainRepo = "main"

// value names a value by its type.
func (w *walk) value(ref *schema.Ref, v any, at *tree.Place, in scope) (any, error) {
	switch ref.Op {
	case schema.OpOption:
		if v == nil {
			return nil, nil
		}
		return w.value(ref.Item(), v, at, in)
	case schema.OpNamed:
		return w.named(ref.Type, v, at, in)
	case schema.OpList:
		if ref.Item().Is(w.recordType.Name) && !w.text {
			return w.records(v, at, in)
		}
		return w.list(ref.Item(), v, at, in)
	case schema.OpFixed:
		return w.list(ref.Args[0], v, at, in)
	case schema.OpMap:
		return w.byAlias(ref.Args[1], v, at, in)
	case schema.OpByteArray, schema.OpByteSeq:
		return bytesOf(v), nil
	case schema.OpNonZeroText:
		if text, ok := v.(string); ok {
			number, err := strconv.ParseUint(text, 10, 64)
			if err != nil {
				return nil, at.Refuse("the reply has a text that is no positive integer of 64 bits")
			}
			v = number
		}
	}
	return w.plain(v, at, in)
}

// plain gives a value that has no names, and arrays of such: an integer is an int64 when it
// fits into one.
func (w *walk) plain(v any, at *tree.Place, in scope) (any, error) {
	switch v := v.(type) {
	case nil, bool, string, []byte, int64, float64:
		return v, nil
	case uint64:
		return integer(v), nil
	case float32:
		return float64(v), nil
	case []any:
		out := make([]any, len(v))
		for i, item := range v {
			inner, err := w.plain(item, at, in)
			if err != nil {
				return nil, err
			}
			out[i] = inner
		}
		return out, nil
	}
	return nil, at.Refuse("the reply has a %T where a plain value belongs", v)
}

func integer(number uint64) any {
	if number <= math.MaxInt64 {
		return int64(number)
	}
	return number
}

// bytesOf reads bytes that the wire has as BIN or as an array of numbers.
func bytesOf(v any) []byte {
	if data, ok := v.([]byte); ok {
		return data
	}
	items, _ := v.([]any)
	data := make([]byte, len(items))
	for i, item := range items {
		number, _ := item.(uint64)
		data[i] = byte(number)
	}
	return data
}

func (w *walk) list(item *schema.Ref, v any, at *tree.Place, in scope) (any, error) {
	items, _ := v.([]any)
	out := make([]any, len(items))
	for i, inner := range items {
		named, err := w.value(item, inner, at.Index(i), in)
		if err != nil {
			return nil, err
		}
		out[i] = named
	}
	return out, nil
}

// byAlias names a map that is keyed by the slots of operations.
func (w *walk) byAlias(item *schema.Ref, v any, at *tree.Place, in scope) (any, error) {
	entries, _ := v.(msgpack.Map)
	start := w.open()
	for _, entry := range entries {
		op, err := operationAt(in.body, entry.Key, at)
		if err != nil {
			return nil, err
		}
		named, err := w.value(item, entry.Value, at.Key(op.Alias), of(op, in.body))
		if err != nil {
			return nil, err
		}
		w.push(op.Alias, named)
	}
	return w.closeUser(start), nil
}

func operationAt(body []named.Operation, slot any, at *tree.Place) (*named.Operation, error) {
	number, _ := slot.(uint64)
	if number >= uint64(len(body)) {
		return nil, at.Refuse("the reply speaks of the operation number %d, counted from 0, and the request has only %d", number, len(body))
	}
	return &body[number], nil
}

func (w *walk) alias(v any, at *tree.Place, in scope) (any, error) {
	op, err := operationAt(in.body, v, at)
	if err != nil {
		return nil, err
	}
	return op.Alias, nil
}

// callerID is the id of the batch as the request has it.
func (w *walk) callerID(v any, at *tree.Place, in scope) (any, error) {
	if w.plan.id != nil {
		return w.plan.id, nil
	}
	return w.plain(v, at, in)
}

func (w *walk) named(typ *schema.Type, v any, at *tree.Place, in scope) (any, error) {
	if own := w.own[typ.Index]; own != nil {
		return own(w, v, at, in)
	}
	switch typ.Kind {
	case schema.KindStruct:
		start := w.open()
		if err := w.members(typ, typ.Members, v, at, in); err != nil {
			return nil, err
		}
		return w.close(start), nil
	case schema.KindEnum:
		return w.enum(typ, v, at, in)
	case schema.KindNewtype:
		return w.value(typ.Members.All()[0].Type, v, at, in)
	}
	return nil, contradiction(typ.Name)
}

func contradiction(name string) error {
	return (*tree.Place)(nil).Fail(tree.KindInternal, "the type %s has no named form in a reply", name)
}

// members names the members of a struct or of a variant of owner, into the object that is
// open. They keep the order of the wire; those it has left out come last.
func (w *walk) members(owner *schema.Type, members schema.Members, v any, at *tree.Place, in scope) error {
	entries, _ := v.(msgpack.Map)
	own := w.special[owner.Index]
	for _, entry := range entries {
		number, _ := entry.Key.(uint64)
		member := members.At(number)
		if member == nil {
			// The kind of an enum that has it among its members.
			continue
		}
		if err := w.member(owner, member, own[member.Name], entry.Value, at, in); err != nil {
			return err
		}
	}
	for _, member := range members.All() {
		if !hasMember(entries, member.Number) {
			if err := w.absent(owner, member, own[member.Name], at, in); err != nil {
				return err
			}
		}
	}
	return nil
}

func hasMember(entries msgpack.Map, number uint64) bool {
	for _, entry := range entries {
		if entry.Key == any(number) {
			return true
		}
	}
	return false
}

func (w *walk) member(owner *schema.Type, member *schema.Member, own special, v any, at *tree.Place, in scope) error {
	switch {
	case own.unsaid:
		return nil
	case own.table:
		return w.tableOf(member, v, at, in)
	case w.absenceOf(owner, member) == leftOut && (v == nil && member.Type.Op == schema.OpOption || member.Skipped(v)):
		return nil
	case own.label:
		if fault := interpret(v); fault != nil {
			w.push(member.Name, fault.Label)
		}
		return nil
	}
	name := member.Name
	if own.name != "" {
		name = own.name
	}
	named, err := w.value(member.Type, v, at.Key(name), in)
	if err != nil {
		return err
	}
	w.push(name, named)
	return nil
}

// absent tells a member that the wire has left out.
func (w *walk) absent(owner *schema.Type, member *schema.Member, own special, at *tree.Place, in scope) error {
	how := w.absenceOf(owner, member)
	switch {
	case own.unsaid, how == leftOut && !member.AlwaysWritten():
		return nil
	case own.table:
		return w.tableOf(member, nil, at, in)
	case member.Type.Op == schema.OpOption || member.Default == nil:
		if how == asNull && member.Type.Op == schema.OpOption {
			w.push(member.Name, nil)
		}
		return nil
	}
	named, err := w.value(member.Type, member.Default.Value, at.Key(member.Name), in)
	if err != nil {
		return err
	}
	w.push(member.Name, named)
	return nil
}

// tableOf is the table that a reply is about: its own word, else that of the request.
func (w *walk) tableOf(member *schema.Member, v any, at *tree.Place, in scope) error {
	table, told := v.(string)
	name := member.Name
	if in.op != nil {
		if !told {
			table = in.op.Subject
		}
		if contains(tableOperations, in.op.Name) {
			name = in.op.Name
		}
	}
	if table == "" {
		return at.Key(name).Refuse("neither the reply nor the request names the table")
	}
	w.push(name, table)
	return nil
}

func contains(names []string, name string) bool {
	for _, known := range names {
		if known == name {
			return true
		}
	}
	return false
}

// enum names a value of an enum by the form that its type has in named data.
func (w *walk) enum(typ *schema.Type, v any, at *tree.Place, in scope) (any, error) {
	number, payload := variantOf(v)
	if typ.Form.Inline {
		payload = v
		number, _ = memberOf(v, memberKind).(uint64)
	}
	variant := typ.VariantAt(number)
	if variant == nil || typ.Form.Pair {
		return nil, contradiction(typ.Name)
	}
	name := w.nameOf(typ, variant)
	if tag := w.tag[typ.Index]; tag != "" {
		start := w.open()
		w.push(tag, name)
		if err := w.beside(typ, variant, payload, at, in); err != nil {
			return nil, err
		}
		return w.close(start), nil
	}
	if variant.Shape == schema.ShapeUnit {
		if typ.Form.Untagged {
			return nil, nil
		}
		return name, nil
	}
	var named any
	var err error
	if variant.Shape == schema.ShapeNewtype {
		named, err = w.value(variant.Members.All()[0].Type, payload, at, in)
	} else {
		start := w.open()
		err = w.members(typ, variant.Members, payload, at, in)
		if err == nil {
			named = w.close(start)
		}
	}
	if err != nil || typ.Form.Untagged {
		return named, err
	}
	start := w.open()
	w.push(name, named)
	return w.close(start), nil
}

// beside names the payload of a variant among the members of the object that is open.
func (w *walk) beside(typ *schema.Type, variant *schema.Variant, payload any, at *tree.Place, in scope) error {
	switch variant.Shape {
	case schema.ShapeUnit:
		return nil
	case schema.ShapeStruct:
		return w.members(typ, variant.Members, payload, at, in)
	}
	ref := variant.Members.All()[0].Type
	switch {
	case ref.Op != schema.OpNamed:
	case ref.Type.Kind == schema.KindStruct:
		return w.members(ref.Type, ref.Type.Members, payload, at, in)
	case ref.Type.Kind == schema.KindEnum && w.tag[ref.Type.Index] != "":
		number, inner := variantOf(payload)
		if found := ref.Type.VariantAt(number); found != nil {
			w.push(w.tag[ref.Type.Index], w.nameOf(ref.Type, found))
			return w.beside(ref.Type, found, inner, at, in)
		}
	}
	return contradiction(typ.Name + "::" + variant.Name)
}

// name gives the name of a field id. One that has none is remembered, and the pass is of
// no use then.
func (w *walk) name(repo string, id uint64) string {
	name, known := w.lookup(repo, id)
	if !known {
		note(&w.missing, repo, id)
	}
	return name
}

func (w *walk) lookup(repo string, id uint64) (name string, known bool) {
	found := w.found[repo]
	if name, known = found[id]; known {
		return name, true
	}
	if name, known = w.names.Name(repo, id); !known {
		return "", false
	}
	if found == nil {
		found = map[uint64]string{}
		w.found[repo] = found
	}
	found[id] = name
	return name, true
}

// idSet are field ids by repository.
type idSet map[string]map[uint64]struct{}

func note(set *idSet, repo string, id uint64) {
	if *set == nil {
		*set = idSet{}
	}
	if (*set)[repo] == nil {
		(*set)[repo] = map[uint64]struct{}{}
	}
	(*set)[repo][id] = struct{}{}
}

func answered(in scope, at *tree.Place) error {
	if in.op == nil {
		return at.Refuse("the request asks for no such result")
	}
	return nil
}
