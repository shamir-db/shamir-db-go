package naming

import (
	"errors"
	"fmt"

	"github.com/shamir-db/shamir-db-go/internal/ids"
	"github.com/shamir-db/shamir-db-go/internal/msgpack"
	"github.com/shamir-db/shamir-db-go/internal/named"
	"github.com/shamir-db/shamir-db-go/internal/named/tree"
	"github.com/shamir-db/shamir-db-go/internal/schema"
	"github.com/shamir-db/shamir-db-go/internal/wire"
	"github.com/shamir-db/shamir-db-go/value"
)

// recordID is the member of a row that holds its id in a text.
const recordID = "_id"

// records names the records of a result for Go.
func (w *walk) records(v any, at *tree.Place, in scope) (any, error) {
	items, _ := v.([]any)
	out := make([]Record, len(items))
	for i, item := range items {
		named, id, err := w.one(item, at.Index(i), in)
		if err != nil {
			return nil, err
		}
		out[i].ID = id
		if fields, ok := named.(map[string]any); ok {
			out[i].Fields = fields
		} else {
			out[i].Value = named
		}
	}
	return out, nil
}

// record names one record: a row of data or a typed reply. In a text the record id stands
// among the fields.
func (w *walk) record(v any, at *tree.Place, in scope) (any, error) {
	named, id, err := w.one(v, at, in)
	if err != nil || w.text {
		return named, err
	}
	fields, isObject := named.(map[string]any)
	if !isObject {
		return Record{ID: id, Value: named}, nil
	}
	return Record{ID: id, Fields: fields}, nil
}

func (w *walk) one(v any, at *tree.Place, in scope) (named any, id string, err error) {
	if err := answered(in, at); err != nil {
		return nil, "", err
	}
	number, payload := variantOf(v)
	variant := w.recordType.VariantAt(number)
	if variant == nil {
		return nil, "", at.Refuse("the reply has a record of the unknown kind %d", number)
	}
	if number != w.num.full && number != w.num.projection && number != w.num.result {
		named, err = w.typed(variant, payload, at, in)
		return named, "", err
	}
	row := memberOf(payload, w.num.rowValue)
	id, _ = memberOf(payload, w.num.rowID).(string)
	switch number {
	case w.num.full:
		packed, _ := row.(msgpack.Packed)
		entries, _ := packed.Value.(msgpack.Map)
		named, err = w.fields(id, entries, in.repo, at)
	case w.num.projection:
		named, err = w.columns(id, row, at, in)
	default:
		named, err = w.answer(row, at, in)
	}
	return named, id, err
}

// columns names the output columns of a query.
func (w *walk) columns(id string, v any, at *tree.Place, in scope) (any, error) {
	entries, _ := v.(msgpack.Map)
	labels := in.op.Columns
	if in.op.Name != "from" || labels == nil {
		return nil, at.Refuse("the reply has output columns, and the request names none")
	}
	start := w.open()
	first := w.openRow(id)
	for _, entry := range entries {
		slot, _ := entry.Key.(uint64)
		if slot >= uint64(len(labels)) {
			return nil, at.Refuse("the reply has the unknown output column %d", slot)
		}
		named, err := w.data(entry.Value, in.repo)
		if err != nil {
			return nil, at.Key(labels[slot]).Refuse("%v", err)
		}
		w.push(labels[slot], named)
	}
	return w.closeRow(start, first), nil
}

// fields names the fields of a stored record.
func (w *walk) fields(id string, entries msgpack.Map, repo string, at *tree.Place) (any, error) {
	start := w.open()
	first := w.openRow(id)
	if err := w.pushFields(entries, repo); err != nil {
		return nil, at.Refuse("%v", err)
	}
	return w.closeRow(start, first), nil
}

// openRow puts the record id in front of the fields of a text, and says where they begin.
func (w *walk) openRow(id string) (first int) {
	if w.text && id != "" {
		w.push(recordID, id)
	}
	return w.open()
}

// closeRow makes the row. A field of the name of the record id takes its place.
func (w *walk) closeRow(start, first int) any {
	if start != first {
		for _, member := range w.stack[first:] {
			if member.Name == recordID {
				w.stack = append(w.stack[:start], w.stack[first:]...)
				break
			}
		}
	}
	return w.closeUser(start)
}

// answer names a record that is no map: the values of an administrative reply, which
// travel without their names, or a value as it is.
func (w *walk) answer(v any, at *tree.Place, in scope) (any, error) {
	values, isList := v.([]any)
	key := in.op.Name
	if key == "list" {
		key += "_" + in.op.Detail
	}
	lists, known := adminReplies[key]
	if !isList || !known {
		named, err := w.data(v, in.repo)
		if err != nil {
			return nil, at.Refuse("%v", err)
		}
		return named, nil
	}
	for _, members := range lists {
		if len(members) == len(values) {
			return w.positional(members, values, at, in)
		}
	}
	return nil, at.Refuse("a reply of %q with %d values is not known", key, len(values))
}

func (w *walk) positional(members []string, values []any, at *tree.Place, in scope) (any, error) {
	start := w.open()
	for i, member := range members {
		if member == "journal_holds" {
			holds, err := w.holds(values[i], at.Key(member), in)
			if err != nil {
				return nil, err
			}
			w.push(member, holds)
			continue
		}
		named, err := w.data(values[i], in.repo)
		if err != nil {
			return nil, at.Key(member).Refuse("%v", err)
		}
		w.push(member, named)
	}
	return w.close(start), nil
}

func (w *walk) holds(v any, at *tree.Place, in scope) (any, error) {
	rows, _ := v.([]any)
	out := make([]any, len(rows))
	for i, row := range rows {
		values, _ := row.([]any)
		if len(values) != len(journalHold) {
			return nil, at.Index(i).Refuse("a hold of the journal has another number of values")
		}
		hold, err := w.positional(journalHold, values, at.Index(i), in)
		if err != nil {
			return nil, err
		}
		out[i] = hold
	}
	return out, nil
}

// pairOf reads an enum of the form `pair`.
func pairOf(typ *schema.Type, v any) (variant *schema.Variant, payload any, err error) {
	number, _ := memberOf(v, memberKind).(uint64)
	if variant = typ.VariantAt(number); variant == nil || !typ.Form.Pair {
		return nil, nil, contradiction(typ.Name)
	}
	return variant, memberOf(v, memberPayload), nil
}

// typed names the reply of an administrative operation that has a type of its own.
func (w *walk) typed(variant *schema.Variant, payload any, at *tree.Place, in scope) (any, error) {
	ref := variant.Members.All()[0].Type
	switch variant.Name {
	case "list_subscriptions", "list_publications", "buffer_config", "describe_table":
		return w.value(ref, payload, at, in)
	case "dictionary":
		return w.receiptOfNames(payload, at, in)
	case "repo", "function_validator", "schema", "access", "list_directory", "backup":
		kind, inner, err := pairOf(ref.Type, payload)
		if err != nil {
			return nil, err
		}
		named, err := w.value(kind.Members.All()[0].Type, inner, at, in)
		if err != nil {
			return nil, err
		}
		start := w.open()
		switch {
		case variant.Name == "backup":
			w.push("op_kind", kind.Name)
			w.push("payload", named)
		case variant.Name == "list_directory", kind.Name == "access_tree":
			w.push(kind.Name, named)
		default:
			// The request knows the kind, so the reply is what the kind holds.
			return named, nil
		}
		return w.close(start), nil
	}
	start := w.open()
	if variant.Name != "list_indexes" && w.text {
		// These have a reader of their own, which tells them by their number.
		w.push("typedReply", integer(variant.Number))
	}
	if err := w.members(ref.Type, ref.Type.Members, payload, at, in); err != nil {
		return nil, err
	}
	if variant.Name == "list_indexes" {
		w.push("table", in.op.Subject)
		w.push("repo", in.op.Repo)
	}
	return w.close(start), nil
}

// receiptOfNames names the answer of `interner_dump` and `interner_touch`.
func (w *walk) receiptOfNames(v any, at *tree.Place, in scope) (any, error) {
	names, _ := memberOf(v, w.num.receiptNames).([]any)
	entries := make([]any, len(names))
	member := "entries"
	switch in.op.Name {
	case "interner_dump":
		for i, item := range names {
			entry, _ := item.([]any)
			if len(entry) != 2 {
				return nil, at.Key(member).Index(i).Refuse("an entry of a dictionary is an id and a name")
			}
			id, _ := entry[0].(uint64)
			entries[i] = []any{integer(id), entry[1]}
		}
	case "interner_touch":
		member = "mappings"
		if len(names) != len(in.op.Registers) {
			return nil, at.Key(member).Refuse("the reply has another number of ids than the request has names")
		}
		for i, name := range in.op.Registers {
			id, _ := names[i].(uint64)
			entries[i] = []any{name, integer(id)}
		}
	default:
		return nil, at.Refuse("the request asks for no dictionary")
	}
	start := w.open()
	w.push(in.op.Name, in.op.Subject)
	w.push("incarnation", memberOf(v, w.num.receiptIncarnation))
	mark, _ := memberOf(v, w.num.receiptMark).(uint64)
	w.push("epoch", integer(mark))
	w.push(member, entries)
	return w.close(start), nil
}

// resultValue names the value of a result: what it is, the operation says and the bytes do
// not.
func (w *walk) resultValue(v any, at *tree.Place, in scope) (any, error) {
	if err := answered(in, at); err != nil {
		return nil, err
	}
	switch in.op.Name {
	case "batch":
		return w.results(in.op.Operations, v, at)
	case "for_each":
		turns, isList := v.([]any)
		if !isList {
			return nil, at.Refuse("the reply has no list of turns for a loop")
		}
		out := make([]any, len(turns))
		for i, turn := range turns {
			results, err := w.results(in.op.Operations, turn, at.Index(i))
			if err != nil {
				return nil, err
			}
			out[i] = results
		}
		return out, nil
	case "subscribe", "unsubscribe":
		read, err := w.reader.Read("SubscriptionResultValue", v)
		if err != nil {
			return nil, at.Refuse("%v", err)
		}
		return w.grant(read, at, in)
	}
	// What a function returned.
	read, err := w.reader.Read("RowDVal", v)
	if err == nil {
		read, err = w.data(read, in.repo)
	}
	if err != nil {
		return nil, at.Refuse("%v", err)
	}
	return read, nil
}

// results names the results of a nested body.
func (w *walk) results(body []named.Operation, v any, at *tree.Place) (any, error) {
	const results = "TMap<OpSlot,QueryResult>"
	read, err := w.reader.Read(results, v)
	if err != nil {
		return nil, at.Refuse("%v", err)
	}
	return w.byAlias(w.resultType, read, at, scope{body: body, repo: mainRepo})
}

// grant names the answer to a `subscribe` or an `unsubscribe`. The wire marks it as a grant
// also when the subscription is refused; here the mark says what is the case.
func (w *walk) grant(v any, at *tree.Place, in scope) (any, error) {
	number, payload := variantOf(v)
	variant := w.grants.VariantAt(number)
	if variant == nil {
		return nil, at.Refuse("the reply has no answer to a subscription here")
	}
	typ := variant.Members.All()[0].Type.Type
	start := w.open()
	if number == w.num.subscribed {
		w.push("subscriptionGrant", memberOf(payload, w.num.grantError) == nil)
		if granted, ok := memberOf(payload, w.num.grantSub).(uint64); ok {
			w.granted = append(w.granted, granted)
		}
	}
	if err := w.members(typ, typ.Members, payload, at, in); err != nil {
		return nil, err
	}
	return w.close(start), nil
}

// recordChange names a change of `changes_since`: its key is the text that rows have as
// `_id`, its value the record. What is no record stays bytes.
func (w *walk) recordChange(v any, at *tree.Place, in scope) (any, error) {
	entries, _ := v.(msgpack.Map)
	named := make(msgpack.Map, 0, len(entries))
	var record any
	for _, entry := range entries {
		switch entry.Key {
		case any(w.num.changeKey):
			if key := bytesOf(entry.Value); len(key) == len(value.RecordID{}) {
				named = append(named, msgpack.Entry{Key: entry.Key, Value: ids.FormatRecord([16]byte(key))})
				continue
			}
		case any(w.num.changeValue):
			if entry.Value == nil {
				break
			}
			stored, err := wire.DecodeRecord(bytesOf(entry.Value))
			if fields, isRecord := stored.(msgpack.Map); err == nil && isRecord {
				if record, err = w.fields("", fields, in.repo, at.Key("value")); err != nil {
					return nil, err
				}
				continue
			}
		}
		named = append(named, entry)
	}
	start := w.open()
	for _, entry := range named {
		number, _ := entry.Key.(uint64)
		member := w.change.Members.At(number)
		if text, ok := entry.Value.(string); ok && number == w.num.changeKey {
			w.push(member.Name, text)
			continue
		}
		if err := w.member(w.change, member, special{}, entry.Value, at, in); err != nil {
			return nil, err
		}
	}
	if record != nil {
		w.push("value", record)
	}
	return w.close(start), nil
}

// Pushes is what the events of a subscription are named by.
type Pushes struct {
	// sources are the repositories of the watched tables, by their place.
	sources []string
	// inside is the plan of what runs for each event, a batch or a call. It is nil when the
	// changes themselves are delivered.
	inside *Plan
	repos  []string
}

// CallAlias is the alias of the one result of a call that a subscription delivers.
const CallAlias = "call"

// Pushes is the plan for the events of a request whose first operation is a `subscribe`.
func (p *Plan) Pushes(request *named.Request) *Pushes {
	op := &p.operations[0]
	pushes := &Pushes{sources: op.Sources, repos: p.repos}
	deliver := request.Get("batch", "queries", op.Alias, "deliver")
	call, isCall := tree.Get(deliver, "call")
	_, isBatch := tree.Get(deliver, "batch")
	switch {
	case isCall:
		repo := mainRepo
		if given, isNamed := tree.Get(call, "repo"); isNamed {
			repo, _ = tree.TextOf(given)
		}
		pushes.inside = &Plan{operations: []named.Operation{{Alias: CallAlias, Name: "call", Repo: repo}}, repos: p.repos}
	case isBatch:
		pushes.inside = &Plan{operations: op.Operations, repos: p.repos}
	}
	return pushes
}

// Operations are those that run for each event, nil when the changes themselves are delivered.
func (p *Pushes) Operations() []named.Operation {
	if p.inside == nil {
		return nil
	}
	return p.inside.operations
}

// Push is the decoded data of one event.
type Push struct {
	pushes *Pushes
	reader wire.Reader
	tree   any
	// reply is what the batch or the call has given.
	reply *Opened
}

// Open decodes the data of an event.
func (p *Pushes) Open(data []byte) (*Push, error) {
	t, err := load()
	if err != nil {
		return nil, err
	}
	raw, err := msgpack.Decode(data)
	if err != nil {
		return nil, fmt.Errorf("the event is no MessagePack: %w", err)
	}
	push := &Push{pushes: p}
	number, payload := variantOf(raw)
	if number != t.num.delivered {
		push.tree, err = push.reader.Read(t.events.Name, raw)
		return push, err
	}
	if p.inside == nil {
		return nil, errors.New("the event has the results of a batch, and the subscription asks for none")
	}
	// It is a reply without its root.
	push.reply = &Opened{plan: p.inside}
	return push, push.reply.read(t, msgpack.Map{{Key: t.num.batch, Value: msgpack.Map{{Key: t.num.batchResponse, Value: payload}}}})
}

// Pushed is an event with its names; exactly one of its members is set.
type Pushed struct {
	Change *Change
	// Reply is what the batch or the call has given.
	Reply *Reply
	// Refusal is why the batch or the call has failed, or why the subscription ends.
	Refusal *Refusal
}

// Change is a record that was written or removed.
type Change struct {
	Table   string
	Deleted bool
	// Key is the key of the record, []byte for a record id.
	Key any
	// Value is the record. Told is false when the event has none.
	Value any
	Told  bool
	// Version is that of the commit, 0 for a record that was there before the subscription.
	Version uint64
	// SourceOrdinal identifies the zero-based source index in the subscription for this change.
	SourceOrdinal uint64
	// Incarnation is empty when the event does not tell it.
	Incarnation []byte
}

// Named gives the event its names. An *Unnamed says which ids lack one, see Opened.Named.
func (p *Push) Named(names Names, last bool) (*Pushed, error) {
	if p.reply != nil {
		reply, err := p.reply.Named(names, Values, last)
		if err != nil {
			return nil, err
		}
		return &Pushed{Reply: reply}, nil
	}
	t, err := load()
	if err != nil {
		return nil, err
	}
	w := &walk{tables: t, plan: &Plan{repos: p.pushes.repos}, reader: &p.reader, names: names, found: map[string]map[uint64]string{}}
	number, payload := variantOf(p.tree)
	pushed := &Pushed{}
	if number == t.num.notDelivered {
		fault := interpret(memberOf(payload, t.num.whyNot))
		if fault == nil {
			return nil, errors.New("the event has a fault that cannot be read")
		}
		named := w.fault(fault)
		pushed.Refusal = &Refusal{Fault: named, Message: messageOf(named)}
	} else if pushed.Change, err = w.pushedChange(t.events.VariantAt(number).Members.All()[0].Type.Type, payload, p.pushes.sources); err != nil {
		return nil, err
	}
	if len(w.missing) > 0 || !last && len(w.missingInFaults) > 0 {
		return nil, unnamed(w.missing, w.missingInFaults)
	}
	return pushed, nil
}

func (w *walk) pushedChange(typ *schema.Type, payload any, sources []string) (*Change, error) {
	members := map[string]any{}
	entries, _ := payload.(msgpack.Map)
	for _, entry := range entries {
		number, _ := entry.Key.(uint64)
		if member := typ.Members.At(number); member != nil {
			members[member.Name] = entry.Value
		}
	}
	source, ok := members["source_ordinal"].(uint64)
	if !ok {
		return nil, errors.New("the event has no source_ordinal")
	}
	if source >= uint64(len(sources)) {
		return nil, fmt.Errorf("the event is of the source number %d, counted from 0, and the subscription has only %d", source, len(sources))
	}
	c := &Change{Deleted: members["op"] == any(w.num.deleted), SourceOrdinal: source}
	c.Table, _ = members["table"].(string)
	c.Version, _ = members["commit_version"].(uint64)
	if incarnation := members["incarnation"]; incarnation != nil {
		c.Incarnation = bytesOf(incarnation)
	}
	var err error
	if c.Key, err = w.data(members["key"], sources[source]); err != nil {
		return nil, err
	}
	value, told := members["value"]
	c.Told = told
	c.Value, err = w.data(value, sources[source])
	return c, err
}
