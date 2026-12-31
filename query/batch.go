package query

import (
	"fmt"
	"slices"
	"time"

	"github.com/shamir-db/shamir-db-go/internal/named/form"
	"github.com/shamir-db/shamir-db-go/internal/named/tree"
	"github.com/shamir-db/shamir-db-go/value"
)

// Operation is one operation of a batch: Query, InsertOp, UpdateOp, UpsertOp, DeleteOp,
// CallOp, SubBatchOp, ForEachOp, SubscribeOp or UnsubscribeOp. The other packages of this
// module have more of them.
type Operation interface {
	Operation() form.Part
}

// Batch is a list of operations that are sent together. Each has an alias, under which
// its result comes back and by which others refer to it; a leading `@` is no part of it.
//
// Operations run one after the other, in an order that their references need, see Result and
// DependsOn; no other order is promised. Without Transactional each of them commits by itself.
type Batch struct {
	first form.First
	// id is 1 when it is not given.
	id            form.Hidden[any]
	name          string
	entries       []form.Entry
	transactional bool
	isolation     Isolation
	durability    Durability
	indexes       IndexVisibility
	wait          value.Object
	returnAll     *bool
	returnOnly    []any
	limits        *limits
}

// NewBatch is a batch without operations.
func NewBatch() Batch { return Batch{} }

// Format shows how many operations there are, and none of their values.
func (b Batch) Format(state fmt.State, _ rune) {
	form.Show(state, "query.Batch", fmt.Sprintf("%d operations", len(b.entries)))
}

// AddOption says when an operation runs and what becomes of its result.
type AddOption func(*settings)

type settings struct {
	first         form.First
	silent, abort bool
	after         []any
	when          *Filter
}

// DependsOn lets the operation run after these others. It is not needed beside a Result,
// which orders the two already, and carries no value.
func DependsOn(aliases ...string) AddOption {
	aliases = slices.Clone(aliases)
	return func(s *settings) {
		for _, alias := range aliases {
			s.first.Note(form.Name(form.AliasOf(alias), "an operation"), "DependsOn")
			s.after = append(s.after, alias)
		}
	}
}

// When lets the operation run only if the filter holds; otherwise its result says that it
// was skipped, and what reads that result is skipped too. There is no record to look at,
// so the filter compares values, never fields:
// Result("account").First().Field(Field("balance")).Gte(40).
func When(filter Filter) AddOption {
	return func(s *settings) { s.when = joined("and", s.when, filter) }
}

// AbortOnSkip lets a transactional batch abort when the operation would be skipped.
func AbortOnSkip() AddOption { return func(s *settings) { s.abort = true } }

// NoResult leaves the result out of the reply.
func NoResult() AddOption { return func(s *settings) { s.silent = true } }

// Add adds an operation under an alias.
func (b Batch) Add(alias string, op Operation, options ...AddOption) Batch {
	step := form.Quote("operation", alias)
	b.first.Note(form.Name(form.AliasOf(alias), "an operation"), step)
	isSame := func(entry form.Entry) bool { return form.AliasOf(entry.Alias) == form.AliasOf(alias) }
	if slices.ContainsFunc(b.entries, isSame) {
		b.first.Note(form.Refuse("the alias is given twice; a leading `@` is no part of it"), step)
	}
	var members value.Object
	if form.IsNil(op) {
		b.first.Note(form.Refuse("the operation is nil"), step)
	} else {
		part := op.Operation()
		b.first.Note(part.Err, step)
		members, _ = part.Tree.(value.Object)
	}
	var s settings
	form.Apply(&s, options)
	b.first.Note(s.first.Err, step)
	if call, allowsOptions := standaloneOperation(members); call != "" && !allowsOptions && (len(s.after) > 0 || s.when != nil) {
		b.first.Note(form.Refuse("%s does not support execution conditions or dependencies", call), step)
	}
	members = slices.Clip(members)
	add := func(name string, tree any) { members = append(members, value.Member{Name: name, Value: tree}) }
	if s.silent {
		add("return_result", false)
	}
	if len(s.after) > 0 {
		add("after", s.after)
	}
	if s.when != nil {
		part := s.when.Condition()
		b.first.Note(part.Err, step, "When")
		add("when", part.Tree)
	}
	if s.abort {
		add("abort_on_skip", true)
	}
	b.entries = append(slices.Clip(b.entries), form.Entry{Alias: alias, Members: form.Hide(members)})
	return b
}

// standaloneOperations are the operations that stand alone in a batch, by their wire member.
// Only the two listing operations accept When and DependsOn.
var standaloneOperations = map[string]struct {
	call          string
	allowsOptions bool
}{
	"list_activity":       {call: "ListActivity", allowsOptions: true},
	"cancel_request":      {call: "CancelRequest"},
	"cancel_tx":           {call: "CancelTx"},
	"cancel_cursor_admin": {call: "CancelCursor"},
	"list_shape_stats":    {call: "ListShapeStats", allowsOptions: true},
	"reset_shape_stats":   {call: "ResetShapeStats"},
	"read_log":            {call: "ReadLog"},
	"read_audit":          {call: "ReadAudit"},
	"server_metrics":      {call: "ServerMetrics"},
}

// standaloneOperation is the call and whether it takes DependsOn and When, if any.
func standaloneOperation(members value.Object) (string, bool) {
	if len(members) == 0 {
		return "", false
	}
	operation, ok := standaloneOperations[members[0].Name]
	return operation.call, operation.allowsOptions && ok
}

func (b Batch) checkStandaloneOps() error {
	for _, entry := range b.entries {
		call, _ := standaloneOperation(entry.Members.Get())
		switch step := form.Quote("operation", entry.Alias); {
		case call == "":
		case len(b.entries) > 1:
			return form.In(form.Refuse("%s has to be the only operation of its batch", call), step)
		case b.transactional:
			return form.In(form.Refuse("%s is no part of a transaction", call), step)
		}
	}
	return nil
}

// inside is the batch as a part of another operation, or of a transaction that is open.
func (b Batch) inside() form.Part {
	for _, entry := range b.entries {
		if call, _ := standaloneOperation(entry.Members.Get()); call != "" {
			reason := form.Refuse("%s stands in a batch of its own, not in a nested one, a loop, a subscription or a transaction", call)
			b.first.Note(reason, form.Quote("operation", entry.Alias))
		}
	}
	return b.body()
}

// Branch is one case of Batch.Switch: an operation and the condition for it.
type Branch struct {
	Alias string
	If    Filter
	Op    Operation
}

// Switch adds operations of which exactly one runs: the first whose condition holds, or
// the last one, which has none. The conditions compare values, see When.
func (b Batch) Switch(branches []Branch, otherwise Branch) Batch {
	if len(branches) == 0 {
		b.first.Note(form.Refuse("there are no branches"), "Switch")
		return b
	}
	conditions := make([]Filter, 0, len(branches))
	for _, branch := range branches {
		guard := branch.If
		if guard.Condition().Err == nil {
			for _, earlier := range slices.Backward(conditions) {
				guard = And(Not(earlier), guard)
			}
		}
		b = b.Add(branch.Alias, branch.Op, When(guard))
		conditions = append(conditions, branch.If)
	}
	if otherwise.If.members != nil || otherwise.If.err != nil {
		b.first.Note(form.Refuse("the last branch has no condition"), "Switch", form.Quote("operation", otherwise.Alias))
	}
	return b.Add(otherwise.Alias, otherwise.Op, When(Not(Or(conditions...))))
}

// ID is a number of the caller that the reply repeats; it is 1 when it is not given.
func (b Batch) ID(id uint64) Batch {
	b.id = form.Hide[any](id)
	return b
}

// TextID is an id that is no number. It stays with the caller: the server gets 0.
func (b Batch) TextID(id string) Batch {
	b.first.Note(form.Text(id), "TextID")
	b.id = form.Hide[any](id)
	return b
}

// Name is a label for the logs of the caller. It is not sent.
func (b Batch) Name(name string) Batch {
	b.first.Note(form.Name(name, "the batch"), "Name")
	b.name = name
	return b
}

// Transactional makes one transaction of the batch, which stores everything or nothing. All of
// its tables are in one repository.
func (b Batch) Transactional() Batch {
	b.transactional = true
	return b
}

// Isolation says what a transaction sees of others.
type Isolation string

// The levels of isolation.
const (
	// Snapshot reads one moment; it is what Transactional does by itself.
	Snapshot Isolation = "snapshot"
	// Serializable also fails when another transaction has changed what this one read.
	Serializable Isolation = "serializable"
	// Pessimistic locks the rows that it touches for others of its kind.
	Pessimistic Isolation = "pessimistic"
)

// Isolation makes the batch transactional with this level.
func (b Batch) Isolation(level Isolation) Batch {
	if level == "" {
		b.first.Note(form.Refuse("the level is empty"), "Isolation")
	}
	b.transactional, b.isolation = true, level
	return b
}

// Durability says what a write outlives once it is acknowledged.
type Durability string

// The levels of durability.
const (
	// Buffered outlives the end of the process.
	Buffered Durability = "buffered"
	// Synced outlives the loss of power.
	Synced Durability = "synced"
)

// Durability asks for a level; without it the server uses its own.
func (b Batch) Durability(level Durability) Batch {
	if level == "" {
		b.first.Note(form.Refuse("the level is empty"), "Durability")
	}
	b.durability = level
	return b
}

// IndexVisibility says when the indexes show what a transaction has written.
type IndexVisibility string

// The kinds of index visibility.
const (
	// IndexSync updates the indexes before the commit is acknowledged.
	IndexSync IndexVisibility = "sync"
	// IndexAsync may update them a little later.
	IndexAsync IndexVisibility = "async"
)

// IndexVisibility chooses how a transactional batch updates indexes. Without a
// transaction the choice would have no effect, so it is refused.
func (b Batch) IndexVisibility(kind IndexVisibility) Batch {
	if kind == "" {
		b.first.Note(form.Refuse("the kind is empty"), "IndexVisibility")
	}
	b.indexes = kind
	return b
}

// WaitVisible acknowledges a commit only when every new reader sees it.
func (b Batch) WaitVisible() Batch {
	b.wait = value.Object{{Name: "mode", Value: "strict"}}
	return b
}

// WaitVisibleFor waits at most so long for the same, in whole milliseconds. After that
// the commit is acknowledged as pending, and it is committed all the same.
func (b Batch) WaitVisibleFor(limit time.Duration) Batch {
	wait, err := whole(limit, time.Millisecond, "milliseconds")
	b.first.Note(err, "WaitVisibleFor")
	b.wait = value.Object{{Name: "mode", Value: "bounded"}, {Name: "timeout_ms", Value: wait}}
	return b
}

// whole counts a time in the unit of a member. What the unit cannot hold is refused.
func whole(length, unit time.Duration, units string) (uint64, error) {
	if length < 0 || length%unit != 0 {
		return 0, form.Refuse("%s is not a number of whole %s", length, units)
	}
	return uint64(length / unit), nil
}

// ReturnAll says whether every result comes back, NoResult or not. Left out it is false:
// then NoResult decides for each operation.
func (b Batch) ReturnAll(all bool) Batch {
	b.returnAll = &all
	return b
}

// ReturnOnly gives back the results of these operations and no others.
func (b Batch) ReturnOnly(aliases ...string) Batch {
	b.returnOnly = make([]any, len(aliases))
	for i, alias := range aliases {
		b.first.Note(form.Name(form.AliasOf(alias), "an operation"), "ReturnOnly")
		b.returnOnly[i] = alias
	}
	return b
}

// limitNames are the limits of a batch, in the order of the wire.
var limitNames = [...]string{
	"max_queries", "max_dependency_depth", "max_execution_time_secs", "max_result_size", "max_nesting_depth",
	"max_iterations", "max_total_queries", "max_total_work", "max_page_size", "max_offset",
}

const (
	maxQueries = iota
	maxDependencyDepth
	maxExecutionTime
	maxResultSize
	maxNestingDepth
	maxIterations
	maxTotalQueries
	maxTotalWork
	maxPageSize
	maxOffset
)

// limitDefaults are written with every limit that is given, as the other clients do. They
// are those of the server; the rest is left out.
var limitDefaults = [...]uint64{50, 10, 30, 10 << 20, 4, 1000}

type limits struct {
	first form.First
	given [len(limitNames)]*uint64
}

func (l *limits) part() value.Object {
	var members value.Object
	for i, name := range limitNames {
		limit := l.given[i]
		if limit == nil && i < len(limitDefaults) {
			limit = &limitDefaults[i]
		}
		if limit != nil {
			members = append(members, value.Member{Name: name, Value: *limit})
		}
	}
	return members
}

// LimitOption is one limit of a batch.
type LimitOption func(*limits)

func limit(which int, most uint64) LimitOption {
	return func(l *limits) { l.given[which] = &most }
}

// MaxQueries limits the operations of one body, 50 by default.
func MaxQueries(operations uint64) LimitOption { return limit(maxQueries, operations) }

// MaxDependencyDepth limits a chain of operations that wait for each other, 10 by default.
func MaxDependencyDepth(operations uint64) LimitOption { return limit(maxDependencyDepth, operations) }

// MaxExecutionTime limits the time, in whole seconds, 30 by default.
func MaxExecutionTime(most time.Duration) LimitOption {
	return func(l *limits) {
		seconds, err := whole(most, time.Second, "seconds")
		l.first.Note(err, "MaxExecutionTime")
		l.given[maxExecutionTime] = &seconds
	}
}

// MaxResultSize limits the bytes of the results, 10 MiB by default. An answer holds 16 MiB: when
// what comes back is larger, the server can not send it, and the connection breaks.
func MaxResultSize(bytes uint64) LimitOption { return limit(maxResultSize, bytes) }

// MaxNestingDepth limits batches inside of batches, 4 by default; 0 allows none, and the server
// reads no more than 9.
func MaxNestingDepth(levels uint64) LimitOption { return limit(maxNestingDepth, levels) }

// MaxIterations limits the turns of one ForEach, 1000 by default.
func MaxIterations(turns uint64) LimitOption { return limit(maxIterations, turns) }

// MaxTotalQueries limits the operations of all bodies together.
func MaxTotalQueries(operations uint64) LimitOption { return limit(maxTotalQueries, operations) }

// MaxTotalWork limits the operations of all bodies, each counted as often as it runs.
func MaxTotalWork(operations uint64) LimitOption { return limit(maxTotalWork, operations) }

// MaxPageSize limits the rows of one page.
func MaxPageSize(rows uint64) LimitOption { return limit(maxPageSize, rows) }

// MaxOffset limits how many rows an Offset leaves out.
func MaxOffset(rows uint64) LimitOption { return limit(maxOffset, rows) }

// Limits changes limits of the batch. The server lowers what is above its own limits
// without saying so, so a greater limit here is no promise.
func (b Batch) Limits(options ...LimitOption) Batch {
	var changed limits
	if b.limits != nil {
		changed = *b.limits
	}
	form.Apply(&changed, options)
	b.first.Note(changed.first.Err, "Limits")
	b.limits = &changed
	return b
}

// body is the batch as a part of a request or of another operation.
func (b Batch) body() form.Part {
	var o form.Object
	o.Fail(b.first.Err)
	o.Fail(form.CheckOrder(b.entries))
	o.Fail(form.CheckCompared(b.entries))
	o.Fail(b.checkStandaloneOps())
	if b.indexes != "" && !b.transactional {
		o.Fail(form.In(form.Refuse("only a transaction has it: add Transactional or Isolation"), "IndexVisibility"))
	}
	if b.id.IsEmpty() {
		b = b.ID(1)
	}
	o.Set("id", b.id.Get())
	queries := make(value.Object, len(b.entries))
	for i, entry := range b.entries {
		queries[i] = value.Member{Name: entry.Alias, Value: entry.Members.Get()}
	}
	o.Set("queries", queries)
	text := func(name, text string) {
		if text != "" {
			o.Set(name, text)
		}
	}
	text("name", b.name)
	if b.transactional {
		o.Set("transactional", true)
	}
	text("isolation", string(b.isolation))
	text("durability", string(b.durability))
	text("index_visibility", string(b.indexes))
	if b.wait != nil {
		o.Set("visibility_wait", b.wait)
	}
	if b.returnAll != nil {
		o.Set("return_all", *b.returnAll)
	}
	if b.returnOnly != nil {
		o.Set("return_only", b.returnOnly)
	}
	if b.limits != nil {
		o.Set("limits", b.limits.part())
	}
	return o.Part()
}

// SubBatchOp is a batch inside of another one. It has aliases of its own and sees nothing
// of those around it but what Bind gives it.
type SubBatchOp struct {
	first form.First
	body  form.Hidden[form.Part]
	binds form.Hidden[value.Object]
}

// SubBatch runs a batch as one operation of another one.
func SubBatch(body Batch) SubBatchOp { return SubBatchOp{body: form.Hide(body.inside())} }

// Bind gives a value to the batch inside, where Param(name) is that value.
func (op SubBatchOp) Bind(name string, bound any) SubBatchOp {
	step := form.Quote("Bind", name)
	op.first.Note(form.Name(form.AliasOf(name), "a binding"), step)
	part := form.Value(bound, form.Operand)
	op.first.Note(part.Err, step)
	op.binds = form.Hide(append(slices.Clip(op.binds.Get()), value.Member{Name: name, Value: part.Tree}))
	return op
}

// Format shows how many values are bound, and none of them.
func (op SubBatchOp) Format(state fmt.State, _ rune) {
	form.Show(state, "query.SubBatchOp", fmt.Sprintf("%d bindings", len(op.binds.Get())))
}

// Operation is for the packages of this module.
func (op SubBatchOp) Operation() form.Part {
	if op.body.IsEmpty() {
		return form.Part{Err: form.Refuse("the batch inside is empty: a SubBatchOp is made by SubBatch")}
	}
	body, binds := op.body.Get(), op.binds.Get()
	var o form.Object
	o.Fail(body.Err)
	o.Fail(op.first.Err)
	o.Set("batch", body.Tree)
	if len(binds) > 0 {
		o.Set("bind", binds)
	}
	return o.Part()
}

// ForEachOp runs a batch for each item of a list.
type ForEachOp struct {
	first form.First
	list  form.Hidden[any]
	row   string
	body  form.Hidden[any]
}

// ForEach runs the batch once for each item of a list, which is worked out once before
// the first turn: a Go list, or an expression such as
// Result("open").Column(Field("number")).
// In the batch the item is Param(row).
func ForEach(list any, row string, body Batch) ForEachOp {
	part, inside := form.Value(list, form.Operand), body.inside()
	op := ForEachOp{list: form.Hide(part.Tree), row: row, body: form.Hide(inside.Tree)}
	op.first.Note(part.Err, "list")
	op.first.Note(form.Name(form.AliasOf(row), "the item"), "row")
	op.first.Note(inside.Err)
	return op
}

// Format shows the name of the item, and none of the values.
func (op ForEachOp) Format(state fmt.State, _ rune) {
	form.Show(state, "query.ForEachOp", tree.Quote(op.row))
}

// Operation is for the packages of this module.
func (op ForEachOp) Operation() form.Part {
	if op.row == "" && op.first.Err == nil {
		return form.Part{Err: form.Refuse("the loop is empty: a ForEachOp is made by ForEach")}
	}
	var o form.Object
	o.Fail(op.first.Err)
	o.Set("over", op.list.Get())
	o.Set("bind_row", op.row)
	o.Set("for_each", op.body.Get())
	return o.Part()
}

// EventMask says which changes of a table are watched.
type EventMask string

// The changes of a table.
const (
	// AllChanges are what a Source watches when On says nothing.
	AllChanges EventMask = "all"
	// Puts are new and changed records.
	Puts EventMask = "put"
	// Deletes are removed records.
	Deletes EventMask = "delete"
)

// Source is a table whose changes are watched.
type Source struct {
	first  form.First
	table  form.Table
	where  *Filter
	events EventMask
}

// Watch watches a table of the repository `main`, for Subscribe.
func Watch(name string) Source {
	s := Source{table: form.Table{Name: name}, events: AllChanges}
	s.first.Note(form.Name(name, "a table"))
	return s
}

// Repo watches the table of this name in another repository. All sources of one
// subscription are in the same one.
func (s Source) Repo(name string) Source {
	s.table = s.first.InRepo(s.table, name)
	return s
}

// On watches only this kind of change.
func (s Source) On(events EventMask) Source {
	if events == "" {
		s.first.Note(form.Refuse("the kind of change is empty"), "On")
	}
	s.events = events
	return s
}

// Where adds conditions on the new state of a record; a removed record has none and is
// not asked. The server takes comparisons, In, NotIn, the questions for null and existence,
// and And, Or and Not of these. Without a filter the call is refused, because the
// subscription would be to every change.
func (s Source) Where(filters ...Filter) Source {
	if len(filters) == 0 {
		s.first.Note(form.Refuse("there is no filter: leave the call out to watch every change"), "Where")
	}
	s.where = joinedAll(&s.first, s.where, filters, "Where")
	return s
}

// Format shows the table, and none of the values.
func (s Source) Format(state fmt.State, _ rune) {
	form.Show(state, "query.Source", s.table.String())
}

func (s Source) part() form.Part {
	var o form.Object
	o.Fail(s.first.Err)
	o.Put("table", s.table.Part())
	if s.where != nil {
		o.Put("filter", s.where.Condition())
	}
	o.Set("events", string(s.events))
	return o.Part()
}

// SubscribeOp asks for the changes of tables from now on. The reply names the
// subscription, and the changes follow it one by one.
type SubscribeOp struct {
	first   form.First
	sources form.Hidden[[]any]
	// deliver may be a whole batch.
	deliver form.Hidden[any]
	from    *uint64

	initial, incarnations bool
}

// Subscribe watches one or more tables. A change is delivered once, when any of the
// sources takes it.
func Subscribe(sources ...Source) SubscribeOp {
	var op SubscribeOp
	parts := make([]any, len(sources))
	if len(sources) == 0 {
		op.first.Note(form.Refuse("there is no table to watch"), "Subscribe")
	}
	for i, source := range sources {
		part := source.part()
		op.first.Note(part.Err, form.Quote("Watch", source.table.Name))
		parts[i] = part.Tree
	}
	op.sources = form.Hide(parts)
	return op
}

// DeliverRecords delivers each change with the record. It is what a subscription does by
// itself; this step undoes another one of these.
func (op SubscribeOp) DeliverRecords() SubscribeOp {
	op.deliver = form.Hide[any]("records")
	return op
}

// DeliverKeys delivers the keys of the changed records only.
func (op SubscribeOp) DeliverKeys() SubscribeOp {
	op.deliver = form.Hide[any]("keys")
	return op
}

// DeliverBatch runs a batch for each change, as the user of the subscription, and
// delivers its results. In the batch Event is a part of the change.
func (op SubscribeOp) DeliverBatch(batch SubBatchOp) SubscribeOp {
	return op.deliverBy("batch", "DeliverBatch", batch.Operation())
}

// DeliverCall calls a stored function for each change and delivers its result. Event is
// a part of the change.
func (op SubscribeOp) DeliverCall(call CallOp) SubscribeOp {
	return op.deliverBy("call", "DeliverCall", call.Operation())
}

func (op SubscribeOp) deliverBy(kind, step string, part form.Part) SubscribeOp {
	op.first.Note(part.Err, step)
	op.deliver = form.Hide[any](value.Object{{Name: kind, Value: part.Tree}})
	return op
}

// Initial delivers the records that match already before the changes, as they are, also when a
// batch or a call is delivered for each change. All of them have to fit into the memory that the
// client has for events, unless they are read faster than they come: for a large table read it
// with a cursor instead, after the subscription has begun.
func (op SubscribeOp) Initial() SubscribeOp {
	op.initial = true
	return op
}

// FromVersion delivers first what was committed in this version and after it, as far as the
// journal of the repository goes back.
func (op SubscribeOp) FromVersion(version uint64) SubscribeOp {
	op.from = &version
	return op
}

// Incarnations names with each change which table of that name it belongs to, so that one
// that was dropped and created again shows.
func (op SubscribeOp) Incarnations() SubscribeOp {
	op.incarnations = true
	return op
}

// Format shows how many tables are watched, and none of the values.
func (op SubscribeOp) Format(state fmt.State, _ rune) {
	form.Show(state, "query.SubscribeOp", fmt.Sprintf("%d sources", len(op.sources.Get())))
}

// Operation is for the packages of this module.
func (op SubscribeOp) Operation() form.Part {
	var o form.Object
	o.Fail(op.first.Err)
	if op.sources.IsEmpty() {
		o.Fail(form.Refuse("the subscription is empty: a SubscribeOp is made by Subscribe"))
	}
	o.Set("subscribe", op.sources.Get())
	if !op.deliver.IsEmpty() {
		o.Set("deliver", op.deliver.Get())
	}
	if op.initial {
		o.Set("initial", true)
	}
	if op.from != nil {
		o.Set("from_version", *op.from)
	}
	if op.incarnations {
		o.Set("incarnations", true)
	}
	return o.Part()
}

// UnsubscribeOp is the operation that Unsubscribe makes. Subscription.Close of the client sends
// it by itself.
type UnsubscribeOp struct {
	id    uint64
	given bool
}

// Unsubscribe ends the subscription of this number, which the reply to Subscribe has.
func Unsubscribe(id uint64) UnsubscribeOp { return UnsubscribeOp{id: id, given: true} }

// Format shows the number of the subscription.
func (op UnsubscribeOp) Format(state fmt.State, _ rune) {
	form.Show(state, "query.UnsubscribeOp", fmt.Sprint(op.id))
}

// Operation is for the packages of this module.
func (op UnsubscribeOp) Operation() form.Part {
	if !op.given {
		return form.Part{Err: form.Refuse("the operation is empty: an UnsubscribeOp is made by Unsubscribe")}
	}
	return form.Part{Tree: value.Object{{Name: "unsubscribe", Value: op.id}}}
}
