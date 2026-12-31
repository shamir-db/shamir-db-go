package shamir

import (
	"iter"
	"math"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/shamir-db/shamir-db-go/internal/ids/dictionary"
	"github.com/shamir-db/shamir-db-go/internal/ids/naming"
	"github.com/shamir-db/shamir-db-go/internal/ids/outcome"
	"github.com/shamir-db/shamir-db-go/internal/named"
	"github.com/shamir-db/shamir-db-go/value"
)

// Reply is the answer to a request.
//
// The values in it are nil, bool, int64, uint64 for what is above that, float64, string,
// []byte, []any, and map[string]any for everything that has names. They are exact: an integer
// is never a float, and bytes are never a text. The wire has no decimals and no sets, so a
// value.Decimal comes back as its text; Decode makes one of it again.
type Reply struct {
	// Kind names the reply: "batch", "pong", "cursor_page", "status".
	Kind string
	// Results are those of a batch.
	Results *Results
	// Page is the page of a cursor or the one record of a point read.
	Page *Result
	// Cursor is the number of the cursor of a page, More says that there are more pages.
	Cursor uint64
	More   bool
	// Members are the other members of the reply by the names of NAMED_FORM.md.
	Members map[string]any
	// Unread are the members that this version of the client does not know, because the
	// server is newer: their type and number in its wire dictionary.
	Unread []string
}

type transactionOutcome struct {
	state atomic.Uint32
}

// The zero value is OutcomeUnknown, and only a Tx sets another: nobody follows a
// transaction that Client.Do has sent.
func (state *transactionOutcome) store(result Outcome) { state.state.Store(uint32(result)) }

func (state *transactionOutcome) load() Outcome { return Outcome(state.state.Load()) }

// Results are those of a batch, by the aliases of its operations.
type Results struct {
	// ID is the id of the batch as the caller wrote it. It may be text or a number.
	ID any
	// Plan is the server execution plan, by the aliases of the operations.
	Plan [][]string
	// EdgeProvenance maps each dependent alias to the aliases it depends on and why.
	// The inner keys and values are aliases and edge-kind names, never wire slots.
	EdgeProvenance map[string]map[string]string
	// Duration is how long the server took.
	Duration time.Duration
	// Transaction is what became of a transactional batch.
	Transaction *Transaction
	// Unread is that of the Reply.
	Unread    []string
	order     []*Result
	txOutcome *transactionOutcome
	effects   outcome.Effects
}

// Get gives the result of an operation, or nil when there is none: the operation has left it
// out (query.NoResult, Batch.ReturnOnly), or no operation has the alias. Decode of a nil
// result is an error, so it need not be asked for first. A leading `@` is no part of an
// alias.
func (r *Results) Get(alias string) *Result {
	if r == nil {
		return nil
	}
	alias = strings.TrimPrefix(alias, "@")
	for _, result := range r.order {
		if result.Alias == alias {
			return result
		}
	}
	return nil
}

// All are the results in the order of the operations.
func (r *Results) All() iter.Seq[*Result] {
	if r == nil {
		return slices.Values([]*Result(nil))
	}
	return slices.Values(r.order)
}

// Result is what one operation has given.
type Result struct {
	Alias string
	// Rows are the records that a query has found or a write has given back.
	Rows []Row
	// Receipt is the answer of an administrative operation, by the names of NAMED_FORM.md.
	// Package receipt has a type for each, for Decode.
	Receipt map[string]any
	// Value is what a function has returned, or the answer to a subscription.
	Value any
	// Results are those of a query.SubBatch, Turns those of a query.ForEach by its turns.
	// Each is nil for every other operation.
	Results *Results
	Turns   []*Results
	// Skipped: the condition of the operation did not hold, or that of one it depends on.
	Skipped bool
	// Page says where the rows stand in all that the query finds.
	Page *PageInfo
	// Versions are those of the rows, one for each, where the query asks for them.
	Versions []uint64
	// Corrupt are records that the server could not read and has left out of Rows. Decode
	// refuses such a result; each of the Rows can still be decoded.
	Corrupt []CorruptRecord
	// Unnumbered: the rows are the versions of a full history, and they lack `_version` and
	// `_ts`, their number and their time. The user may not register these two field names in
	// the repository, or its server only reads: let somebody who may write read a full
	// history once. After a refusal the client asks for them again in its next session.
	Unnumbered bool
	// Transaction is the commit of a write that belongs to no transaction.
	Transaction *Transaction
	inTx        bool
	txOutcome   *transactionOutcome
	effects     outcome.Effects
	// Stats says what the operation has cost, Explain how the query was run, where it asks
	// for that.
	Stats   *Stats
	Explain *Explain
	// OperationID names a change of an index, for query of its state later; State is that
	// state: "succeeded", "in_progress", "failed".
	OperationID string
	State       string
	// StateFault is why it has failed.
	StateFault map[string]any
	// CompletedAt is when an index change completed, including after restart.
	CompletedAt *time.Time
	// Unread is that of the Reply.
	Unread []string

	// returned: the operation is a call, whose result is Value also when it is nil.
	returned bool
}

// Row is one record, or one row of what Select asks for. Decode makes a value of a type of it.
type Row struct {
	txOutcome *transactionOutcome
	// ID is the id of the record. It is zero for a row that is no stored record, such as a
	// group. It is no field, and no filter finds a record by it: query.GetRecordRequest reads
	// one, and to change or delete one ask for a field of its own.
	ID value.RecordID
	// Fields are the values by the names of the fields, or of the output columns.
	Fields map[string]any
}

// PageInfo says where a page stands. What the server does not say is nil.
type PageInfo struct {
	Total, Pages, Page, Size *uint64
	HasNext, HasPrevious     bool
}

// CorruptRecord is a record that the server could not read.
type CorruptRecord struct {
	Table string
	ID    value.RecordID
}

// Stats is the cost of an operation.
type Stats struct {
	// Index is the index that was used, empty for none. It is a word of the server such as
	// `idx_3`, not the name that ddl.CreateIndex has given.
	Index             string
	Scanned, Returned uint64
	Duration          time.Duration
}

// Explain is how the server would run a query, see query.Query.Explain.
type Explain struct {
	// Plan is the kind of the plan: "FullScan" reads the whole table, "IndexScan" and
	// "SortedIndexScan" ask an index, "Index2" one for texts, vectors or a function.
	Plan string
	// Index is the one that would be used, in the words of Stats.Index.
	Index string
	// Rows is how many records the server expected, nil when it does not say.
	Rows *uint64
}

// Transaction is what became of a transaction.
type Transaction struct {
	ID uint64
	// Status is "committed", "aborted" or "indeterminate": nobody knows, and the repository
	// has to be opened again before anybody can.
	Status string
	// SnapshotVersion is what the transaction has read, CommitVersion what it has written.
	SnapshotVersion, CommitVersion uint64
	// Materialized reports the inline projection outcome, not whether the committed version is visible
	// to new readers; it is independent of visibility and WAL durability. It defaults
	// to true when an older server omits this optional compatibility member.
	Materialized bool
	// Pending: it is committed, and new readers do not see it yet. PendingReason is
	// "timeout" or "reopen_required". VisibleThrough is the highest version new readers see;
	// BlockingVersion is the first version beyond it that remains invisible.
	Pending         bool
	PendingReason   string
	VisibleThrough  uint64
	BlockingVersion uint64
	// Warning is what went wrong after the commit, for example "wal_durability".
	Warning Code
}

func unsigned(v any) uint64 {
	switch v := v.(type) {
	case int64:
		return uint64(max(v, 0))
	case uint64:
		return v
	}
	return 0
}

func optional(v any) *uint64 {
	if v == nil {
		return nil
	}
	number := unsigned(v)
	return &number
}

func text(v any) string {
	text, _ := v.(string)
	return text
}

// replyOf makes the public reply of one that was named for Go. scope is what its request was
// written with.
func replyOf(named *naming.Reply, request *named.Request, scope *dictionary.Scope) *Reply {
	reply := &Reply{Kind: named.Kind, Members: named.Members, Unread: named.Passed}
	r := reading{scope: scope, unread: named.Passed, inTx: request != nil && request.Op() == "tx_execute"}
	if r.inTx {
		r.txOutcome = &transactionOutcome{}
	}
	switch named.Kind {
	case "batch", "tx_batch":
		reply.Results = r.batch(named.Members["response"], request.Operations())
		delete(reply.Members, "response")
	case "cursor_page":
		page, _ := named.Members["page"].(map[string]any)
		reply.Page, reply.Cursor, reply.More = r.result("", page, nil), unsigned(named.Members["cursor_id"]), named.Members["has_more"] == true
		clear(reply.Members)
	case "record":
		if record, ok := named.Members["record"].(naming.Record); ok {
			reply.Page = &Result{Rows: []Row{rowOf(record)}, Unread: named.Passed}
		}
		clear(reply.Members)
	}
	return reply
}

func microseconds(v any) time.Duration {
	return time.Duration(min(unsigned(v), math.MaxInt64/1000)) * time.Microsecond
}

// reading is what the results of one reply have in common.
type reading struct {
	scope     *dictionary.Scope
	unread    []string
	inTx      bool
	txOutcome *transactionOutcome
}

// batch reads the results of a whole batch.
func (common reading) batch(v any, operations []named.Operation) *Results {
	response, _ := v.(map[string]any)
	results := common.results(response["results"], operations)
	results.ID = response["id"]
	results.Plan = planOf(response["execution_plan"])
	results.EdgeProvenance = edgeProvenanceOf(response["edge_provenance"])
	results.Duration = microseconds(response["execution_time_us"])
	if members, ok := response["transaction"].(map[string]any); ok {
		results.Transaction = transactionOf(members)
	}
	return results
}

// results orders results by the operations of their body.
func (common reading) results(v any, operations []named.Operation) *Results {
	named, _ := v.(map[string]any)
	if common.inTx && common.txOutcome == nil {
		common.txOutcome = &transactionOutcome{}
	}
	results := &Results{Unread: common.unread}
	for i := range operations {
		if members, ok := named[operations[i].Alias].(map[string]any); ok {
			results.order = append(results.order, common.result(operations[i].Alias, members, &operations[i]))
		}
	}
	return results
}

func (common reading) result(alias string, members map[string]any, op *named.Operation) *Result {
	r := &Result{Alias: alias, Skipped: members["skipped"] == true, OperationID: text(members["op_id"]), Unread: common.unread}
	if common.inTx {
		r.inTx = true
		if op != nil {
			r.effects = outcome.ForOperation(*op, true)
		}
		if common.txOutcome == nil {
			common.txOutcome = &transactionOutcome{}
		}
		r.txOutcome = common.txOutcome
	}
	r.Unnumbered = op != nil && op.History && common.scope.Lacks(op.Repo, named.HistoryNames...)
	records, _ := members["records"].([]naming.Record)
	r.returned = op != nil && op.Name == "call" && len(records) == 0
	r.take(records, op)
	switch v := members["value"].(type) {
	case nil:
	case map[string]any:
		if op != nil && op.Name == "batch" {
			r.Results = common.results(v, op.Operations)
		} else {
			r.Value = v
		}
	case []any:
		if op == nil || op.Name != "for_each" {
			r.Value = v
			break
		}
		r.Turns = make([]*Results, len(v))
		for i, turn := range v {
			r.Turns[i] = common.results(turn, op.Operations)
		}
	default:
		r.Value = v
	}
	if page, ok := members["pagination"].(map[string]any); ok {
		r.Page = &PageInfo{
			Total: optional(page["total_count"]), Pages: optional(page["total_pages"]),
			Page: optional(page["current_page"]), Size: optional(page["page_size"]),
			HasNext: page["has_next"] == true, HasPrevious: page["has_prev"] == true,
		}
	}
	if stats, ok := members["stats"].(map[string]any); ok {
		r.Stats = &Stats{
			Index: text(stats["index_used"]), Scanned: unsigned(stats["records_scanned"]),
			Returned: unsigned(stats["records_returned"]), Duration: microseconds(stats["execution_time_us"]),
		}
	}
	if explain, ok := members["explain"].(map[string]any); ok {
		r.Explain = &Explain{Plan: text(explain["plan_type"]), Index: text(explain["index_used"]), Rows: optional(explain["estimated_rows"])}
	}
	if receipt, ok := members["receipt"].(map[string]any); ok {
		r.Transaction = transactionOf(receipt)
	}
	versions, _ := members["versions"].([]any)
	for _, version := range versions {
		r.Versions = append(r.Versions, unsigned(version))
	}
	corrupt, _ := members["corrupt_records"].([]any)
	for _, item := range corrupt {
		record, _ := item.(map[string]any)
		r.Corrupt = append(r.Corrupt, CorruptRecord{Table: text(record["table"]), ID: recordID(text(record["id"]))})
	}
	r.State, r.StateFault, r.CompletedAt = indexState(members["ddl_status"])
	return r
}

// dataOperations give records of tables; the others answer with one record of their own.
var dataOperations = []string{"from", "insert_into", "update", "set", "delete_from", "call"}

// take puts the records where they belong.
func (r *Result) take(records []naming.Record, op *named.Operation) {
	isData := op == nil || slices.Contains(dataOperations, op.Name)
	if isData {
		r.Rows = make([]Row, 0, len(records))
	}
	var plain []any
	for _, record := range records {
		switch {
		case record.Fields == nil:
			plain = append(plain, record.Value)
		case isData:
			row := rowOf(record)
			row.txOutcome = r.txOutcome
			r.Rows = append(r.Rows, row)
		case r.Receipt == nil:
			r.Receipt = record.Fields
		default:
			// No operation answers with a second one.
			plain = append(plain, record.Fields)
		}
	}
	switch len(plain) {
	case 0:
	case 1:
		r.Value = plain[0]
	default:
		r.Value = plain
	}
}

func rowOf(record naming.Record) Row { return Row{ID: recordID(record.ID), Fields: record.Fields} }

// setTransactionOutcome shares the transaction's live outcome with every result and row.
func (results *Results) setTransactionOutcome(state *transactionOutcome, effects outcome.Effects) {
	if results == nil {
		return
	}
	if state == nil {
		state = &transactionOutcome{}
	}
	results.txOutcome = state
	results.effects = effects
	for _, result := range results.order {
		result.txOutcome = state
		if result.Results != nil {
			result.Results.setTransactionOutcome(state, result.effects)
		}
		for _, turn := range result.Turns {
			turn.setTransactionOutcome(state, result.effects)
		}
		for i := range result.Rows {
			result.Rows[i].txOutcome = result.txOutcome
		}
	}
}

func recordID(text string) value.RecordID {
	id, err := value.ParseRecordID(text)
	if err != nil {
		return value.RecordID{}
	}
	return id
}

func transactionOf(members map[string]any) *Transaction {
	t := &Transaction{
		ID: unsigned(members["tx_id"]), Status: text(members["status"]), Warning: Code(text(members["error"])),
		SnapshotVersion: unsigned(members["snapshot_version"]), CommitVersion: unsigned(members["commit_version"]),
		Materialized: members["materialized"] != false,
	}
	if visibility, _ := members["visibility"].(map[string]any); visibility["state"] == "pending" {
		t.Pending, t.PendingReason = true, text(visibility["reason"])
		t.VisibleThrough, t.BlockingVersion = unsigned(visibility["visible_through"]), unsigned(visibility["blocking_version"])
	}
	return t
}

func planOf(v any) [][]string {
	waves, _ := v.([]any)
	plan := make([][]string, 0, len(waves))
	for _, wave := range waves {
		items, _ := wave.([]any)
		aliases := make([]string, 0, len(items))
		for _, item := range items {
			if alias, ok := item.(string); ok {
				aliases = append(aliases, alias)
			}
		}
		plan = append(plan, aliases)
	}
	return plan
}

func edgeProvenanceOf(v any) map[string]map[string]string {
	outer, _ := v.(map[string]any)
	if outer == nil {
		return nil
	}
	provenance := make(map[string]map[string]string, len(outer))
	for alias, value := range outer {
		inner, _ := value.(map[string]any)
		dependencies := make(map[string]string, len(inner))
		for dependency, kind := range inner {
			if name, ok := kind.(string); ok {
				dependencies[dependency] = name
			}
		}
		provenance[alias] = dependencies
	}
	return provenance
}
