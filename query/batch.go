package query

import (
	"errors"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/shamir-db/shamir-db-go/internal/named"
	"github.com/shamir-db/shamir-db-go/internal/named/form"
	"github.com/shamir-db/shamir-db-go/internal/named/tree"
	"github.com/shamir-db/shamir-db-go/value"
)

// Operation is one operation of a batch: Query, InsertOp, UpdateOp, SetOp, DeleteOp,
// CallOp, SubBatchOp, ForEachOp, SubscribeOp or UnsubscribeOp. The other packages of this
// module have more of them.
type Operation interface {
	Operation() form.Part
}

// Batch is a list of operations that are sent together. Each has an alias, under which
// its result comes back and by which others refer to it; a leading `@` is no part of it.
//
// Operations run in the order that their references need, see Result and DependsOn, and
// otherwise at the same time. Without Transactional each of them commits by itself.
type Batch struct {
	mistake
	// id is 1 when it is not given.
	id            any
	name          string
	entries       []entry
	transactional bool
	isolation     Isolation
	durability    Durability
	indexes       IndexVisibility
	wait          value.Object
	returnAll     *bool
	returnOnly    []any
	limits        *limits
}

type entry struct {
	alias   string
	members value.Object
}

// NewBatch is a batch without operations.
func NewBatch() Batch { return Batch{} }

// aliasOf leaves the `@` of a reference out.
func aliasOf(name string) string { return strings.TrimPrefix(name, "@") }

// AddOption says when an operation runs and what becomes of its result.
type AddOption func(*settings)

type settings struct {
	mistake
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
			s.note(form.Name(aliasOf(alias), "an operation"), "after")
			s.after = append(s.after, alias)
		}
	}
}

// When lets the operation run only if the filter holds; otherwise its result says that it
// was skipped, and what reads that result is skipped too. There is no record to look at,
// so the filter compares values: Result("account").First().Field("balance").Gte(40).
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
	b.note(form.Name(aliasOf(alias), "an operation"), step)
	if slices.ContainsFunc(b.entries, func(e entry) bool { return aliasOf(e.alias) == aliasOf(alias) }) {
		b.note(form.Refuse("the alias is given twice; a leading `@` is no part of it"), step)
	}
	var members value.Object
	if op == nil {
		b.note(form.Refuse("the operation is nil"), step)
	} else {
		part := op.Operation()
		b.note(part.Err, step)
		members, _ = part.Tree.(value.Object)
	}
	var s settings
	apply(&s, options)
	b.note(s.err, step)
	members = slices.Clip(members)
	add := func(name string, tree any) { members = append(members, value.Member{Name: name, Value: tree}) }
	if s.silent {
		add("return_result", false)
	}
	if len(s.after) > 0 {
		add("after", s.after)
	}
	if s.when != nil {
		part := s.when.part()
		b.note(part.Err, step, "when")
		add("when", part.Tree)
	}
	if s.abort {
		add("abort_on_skip", true)
	}
	b.entries = append(slices.Clip(b.entries), entry{alias: alias, members: members})
	return b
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
		b.note(form.Refuse("Switch has no branches"))
		return b
	}
	conditions := make([]Filter, 0, len(branches))
	for _, branch := range branches {
		guard := branch.If
		if guard.part().Err == nil {
			for _, earlier := range slices.Backward(conditions) {
				guard = And(Not(earlier), guard)
			}
		}
		b = b.Add(branch.Alias, branch.Op, When(guard))
		conditions = append(conditions, branch.If)
	}
	if otherwise.If.members != nil || otherwise.If.err != nil {
		b.note(form.Refuse("the last branch of Switch has no condition"), form.Quote("operation", otherwise.Alias))
	}
	return b.Add(otherwise.Alias, otherwise.Op, When(Not(Or(conditions...))))
}

// ID is a number of the caller that the reply repeats; it is 1 when it is not given.
func (b Batch) ID(id uint64) Batch {
	b.id = id
	return b
}

// TextID is an id that is no number. It stays with the caller: the server gets 0.
func (b Batch) TextID(id string) Batch {
	text, err := form.Text(id)
	b.note(err, "id")
	b.id = text
	return b
}

// Name is a label for the logs of the caller. It is not sent.
func (b Batch) Name(name string) Batch {
	b.note(form.Name(name, "the batch"), "name")
	b.name = name
	return b
}

// Transactional stores everything or nothing.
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
		b.note(form.Refuse("the level is empty"), "isolation")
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
		b.note(form.Refuse("the level is empty"), "durability")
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

// IndexVisibility chooses how a transactional batch updates indexes.
func (b Batch) IndexVisibility(kind IndexVisibility) Batch {
	if kind == "" {
		b.note(form.Refuse("the kind is empty"), "index_visibility")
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
	b.note(err, "visibility_wait")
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
		b.note(form.Name(aliasOf(alias), "an operation"), "return_only")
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
	mistake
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
		l.note(err, "max_execution_time_secs")
		l.given[maxExecutionTime] = &seconds
	}
}

// MaxResultSize limits the bytes of the results, 10 MiB by default.
func MaxResultSize(bytes uint64) LimitOption { return limit(maxResultSize, bytes) }

// MaxNestingDepth limits batches inside of batches, 4 by default; 0 allows none.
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

// Limits changes limits of the batch. The server refuses more than it is configured for.
func (b Batch) Limits(options ...LimitOption) Batch {
	var changed limits
	if b.limits != nil {
		changed = *b.limits
	}
	apply(&changed, options)
	b.note(changed.err, "limits")
	b.limits = &changed
	return b
}

// body is the batch as a part of a request or of another operation.
func (b Batch) body() form.Part {
	var o form.Object
	o.Fail(b.err)
	o.Fail(b.checkOrder())
	if b.id == nil {
		b.id = uint64(1)
	}
	o.Set("id", b.id)
	queries := make(value.Object, len(b.entries))
	for i, entry := range b.entries {
		queries[i] = value.Member{Name: entry.alias, Value: entry.members}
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

// checkOrder refuses operations that wait for each other: none of them could begin. An
// alias that does not exist is found later, with its place.
func (b Batch) checkOrder() error {
	index := make(map[string]int, len(b.entries))
	for i, entry := range b.entries {
		index[aliasOf(entry.alias)] = i
	}
	waits := make([][]int, len(b.entries))
	for i, entry := range b.entries {
		entry.references(func(alias string) {
			if other, known := index[aliasOf(alias)]; known {
				waits[i] = append(waits[i], other)
			}
		})
	}
	const (
		open = iota + 1
		done
	)
	states := make([]int, len(b.entries))
	var path []int
	var visit func(i int) error
	visit = func(i int) error {
		states[i] = open
		path = append(path, i)
		for _, other := range waits[i] {
			if states[other] == open {
				return b.refuseCircle(path[slices.Index(path, other):])
			}
			if states[other] == done {
				continue
			}
			if err := visit(other); err != nil {
				return err
			}
		}
		path = path[:len(path)-1]
		states[i] = done
		return nil
	}
	for i := range b.entries {
		if states[i] == 0 {
			if err := visit(i); err != nil {
				return err
			}
		}
	}
	return nil
}

func (b Batch) refuseCircle(circle []int) error {
	first := form.Quote("operation", b.entries[circle[0]].alias)
	if len(circle) == 1 {
		return form.In(form.Refuse("it waits for itself"), first)
	}
	names := make([]string, 0, len(circle))
	for _, i := range circle[1:] {
		names = append(names, tree.Quote(b.entries[i].alias))
	}
	return form.In(form.Refuse("it waits for %s, which waits for it", strings.Join(names, ", which waits for ")), first)
}

// references finds the operations that an entry waits for. What stands in a body inside
// refers to that body, and a subscription waits for nothing.
func (e entry) references(found func(alias string)) {
	for _, member := range e.members {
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

// maxDepth ends a walk into a tree that is refused for its depth anyway.
const maxDepth = 256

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
		if data, isMarked := memberOf(node, "$map"); isMarked {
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

// SubBatchOp is a batch inside of another one. It has aliases of its own and sees nothing
// of those around it but what Bind gives it.
type SubBatchOp struct {
	mistake
	body  form.Part
	binds value.Object
}

// SubBatch runs a batch as one operation of another one.
func SubBatch(body Batch) SubBatchOp { return SubBatchOp{body: body.body()} }

// Bind gives a value to the batch inside, where Param(name) is that value.
func (op SubBatchOp) Bind(name string, bound any) SubBatchOp {
	step := form.Quote("bind", name)
	op.note(form.Name(aliasOf(name), "a binding"), step)
	part := form.Value(bound, form.Operand)
	op.note(part.Err, step)
	op.binds = append(slices.Clip(op.binds), value.Member{Name: name, Value: part.Tree})
	return op
}

// Operation is for the packages of this module.
func (op SubBatchOp) Operation() form.Part {
	var o form.Object
	o.Fail(op.err)
	o.Fail(op.body.Err)
	o.Set("batch", op.body.Tree)
	if len(op.binds) > 0 {
		o.Set("bind", op.binds)
	}
	return o.Part()
}

// ForEachOp runs a batch for each item of a list.
type ForEachOp struct {
	mistake
	over any
	row  string
	body form.Part
}

// ForEach runs the batch once for each item of a list, which is worked out once before
// the first turn: a Go list, or an expression such as Result("open").Column("number").
// In the batch the item is Param(row).
func ForEach(list any, row string, body Batch) ForEachOp {
	op := ForEachOp{row: row, body: body.body()}
	part := form.Value(list, form.Operand)
	op.note(part.Err, "over")
	op.over = part.Tree
	op.note(form.Name(aliasOf(row), "the item"), "bind_row")
	return op
}

// Operation is for the packages of this module.
func (op ForEachOp) Operation() form.Part {
	var o form.Object
	o.Fail(op.err)
	o.Fail(op.body.Err)
	o.Set("over", op.over)
	o.Set("bind_row", op.row)
	o.Set("for_each", op.body.Tree)
	return o.Part()
}

// Error is a mistake in a request that was not sent.
type Error struct {
	// Place leads to the mistake from the outermost call, in aliases and names of the
	// caller: `operation "adults": where: field "age": gte`.
	Place string
	// Reason says what is wrong there.
	Reason string
}

func (e *Error) Error() string {
	if e.Place == "" {
		return "query: " + e.Reason
	}
	return "query: " + e.Place + ": " + e.Reason
}

// errorOf gives the mistake of a builder, or a refusal of the whole form, to the caller.
func errorOf(err error) error {
	var mistake *form.Mistake
	var refused *named.Error
	switch {
	case err == nil:
		return nil
	case errors.As(err, &mistake):
		return &Error{Place: strings.Join(mistake.Steps, ": "), Reason: mistake.Reason}
	case errors.As(err, &refused):
		return &Error{Place: placeOf(refused.Path), Reason: refused.Message}
	}
	return &Error{Reason: err.Error()}
}

// inBody is the step from a body to one of its operations: `.batch.queries.adults`,
// `.for_each.queries["two words"]`.
var inBody = regexp.MustCompile(`\.?(?:batch|for_each)\.queries(?:\.([A-Za-z0-9_$@-]+(?:\.\.\.)?)|\[("(?:[^"\\]|\\.)*")\])`)

// placeOf gives a place of the named form in the words of the builders:
// `$.batch.queries.adults.where.value` is `operation "adults": where.value`.
func placeOf(path string) string {
	var steps []string
	rest := strings.TrimPrefix(path, "$")
	for {
		found := inBody.FindStringSubmatchIndex(rest)
		if found == nil {
			break
		}
		if before := strings.TrimPrefix(rest[:found[0]], "."); before != "" {
			steps = append(steps, before)
		}
		var alias string
		if found[2] >= 0 {
			alias = strconv.Quote(rest[found[2]:found[3]])
		} else {
			alias = rest[found[4]:found[5]]
		}
		steps = append(steps, "operation "+alias)
		rest = rest[found[1]:]
	}
	if last := strings.TrimPrefix(rest, "."); last != "" {
		steps = append(steps, last)
	}
	return strings.Join(steps, ": ")
}

// languageVersion is the version of the query language that this package speaks.
const languageVersion = 5

// Request is a whole request to a database. It does not change, so it may be sent several
// times and by many goroutines.
type Request struct {
	part form.Part
}

func newRequest(op string, fill func(o *form.Object)) Request {
	var o form.Object
	o.Set("op", op)
	fill(&o)
	return Request{part: o.Part()}
}

// Execute runs a batch in a database.
func Execute(db string, batch Batch) Request {
	return newRequest("execute", func(o *form.Object) {
		o.Fail(form.Name(db, "a database"))
		o.Set("query_version", int64(languageVersion))
		o.Set("db", db)
		part := batch.body()
		o.Fail(part.Err)
		o.Set("batch", part.Tree)
	})
}

// CreateCursor opens a cursor, which keeps one view of the table on the server and hands
// it out page by page. Its reply is the first page, of at most pageSize records.
func CreateCursor(db string, query Query, pageSize uint32) Request {
	return newRequest("create_cursor", func(o *form.Object) {
		o.Fail(form.Name(db, "a database"))
		o.Set("query_version", int64(languageVersion))
		o.Set("db", db)
		o.Put("query", query.Operation())
		if pageSize == 0 {
			o.Fail(form.In(form.Refuse("a page has at least one record"), "page_size"))
		}
		o.Set("page_size", uint64(pageSize))
	})
}

// FetchNext asks a cursor for its next page. A pageSize of 0 keeps that of CreateCursor.
func FetchNext(cursor uint64, pageSize uint32) Request {
	return newRequest("fetch_next", func(o *form.Object) {
		o.Set("cursor_id", cursor)
		if pageSize > 0 {
			o.Set("page_size", uint64(pageSize))
		}
	})
}

// CancelCursor closes a cursor. One that is closed already is no error.
func CancelCursor(cursor uint64) Request {
	return newRequest("cancel_cursor", func(o *form.Object) { o.Set("cursor_id", cursor) })
}

// Named gives the request as JSON text with names, the form that the other clients and
// tools of ShamirDB read too. An error is an *Error: the first mistake of the builders,
// or a reference that leads nowhere.
func (r Request) Named() ([]byte, error) {
	if _, err := r.Lower(); err != nil {
		return nil, err
	}
	text, err := tree.Write(r.part.Tree)
	return text, errorOf(err)
}

// Lower is for the client of this module: the request without its way through text.
func (r Request) Lower() (*named.Request, error) {
	if r.part.Err != nil {
		return nil, errorOf(r.part.Err)
	}
	root, _ := r.part.Tree.(value.Object)
	request, err := named.New(root)
	return request, errorOf(err)
}
