package naming

import (
	"fmt"

	"github.com/shamir-db/shamir-db-go/internal/ids/outcome"
	"github.com/shamir-db/shamir-db-go/internal/named"
	"github.com/shamir-db/shamir-db-go/internal/named/tree"
	"github.com/shamir-db/shamir-db-go/internal/wire"
)

// Refusal is what the server says of a request that was refused or not committed.
type Refusal struct {
	Fault *Fault
	// Message is what the code means.
	Message   string
	Outcome   outcome.Outcome
	Retryable bool
	// Transaction, if there is one, was not committed: a map[string]any in the form for Go.
	Transaction any
	// Requested, VisibleThrough and BlockingVersion are the exact positions reported by an
	// as_of_visibility_timeout reply; they are zero for other refusals.
	Requested, VisibleThrough, BlockingVersion uint64
}

// Fault is a fault with its names. What cannot be named keeps its number.
type Fault struct {
	// Code is the word of the code; Known says that this module knows it.
	Code  string
	Known bool
	// Repo is the repository of Path, empty when RepoSlot is not in the scope table.
	Repo     string
	RepoSlot *uint64
	// Path is the refused field; a part without a name is empty, and then PathIDs has the
	// ids of the whole path.
	Path    []string
	PathIDs []uint64
	// Operations are the aliases from the outer body inwards, OperationSlots their numbers
	// when the request does not have them all.
	Operations     []string
	OperationSlots []uint64
	// Column is a label of the last operation, ColumnSlot its number without one.
	Column     string
	ColumnSlot *uint64

	Row, Turn, GrammarMember, Limit *uint64
	// Faults are the refusals behind this one.
	Faults []*Fault
}

// fields are the refused fields: the faults inside, or the fault itself when it names one.
func (f *Fault) fields() []*Fault {
	if len(f.Faults) == 0 && (f.Path != nil || f.PathIDs != nil) {
		return []*Fault{f}
	}
	return f.Faults
}

func (w *walk) refusal(r *refused, at *tree.Place, in scope) (*Refusal, error) {
	refusal := &Refusal{Fault: w.fault(r.fault), Outcome: r.outcome, Retryable: r.retryable}
	refusal.Message = messageOf(refusal.Fault)
	if r.transaction != nil {
		transaction, err := w.transactionMembers(r.transaction, at.Key("transaction"), in, true)
		if err != nil {
			return nil, err
		}
		refusal.Transaction = transaction
	}
	return refusal, nil
}

func messageOf(f *Fault) string {
	text, known := words[f.Code]
	if !known {
		text = f.Code
	}
	if f.Limit != nil {
		text += fmt.Sprintf(" (limit %d)", *f.Limit)
	}
	return text
}

// fault names a fault. A field without a name does not stop it.
func (w *walk) fault(raw *wire.FaultError) *Fault {
	f := &Fault{
		Code: raw.Label, Known: !raw.Unknown,
		Row: raw.RowIndex, Turn: raw.IterationIndex, GrammarMember: raw.GrammarMember, Limit: raw.NumericLimit,
	}
	if raw.Repo != nil {
		if *raw.Repo < uint64(len(w.plan.repos)) {
			f.Repo = w.plan.repos[*raw.Repo]
		} else {
			f.RepoSlot = raw.Repo
		}
	}
	if raw.Path != nil {
		complete := f.Repo != ""
		if complete {
			f.Path = make([]string, len(raw.Path))
			for i, id := range raw.Path {
				name, known := w.lookup(f.Repo, id)
				if !known {
					note(&w.missingInFaults, f.Repo, id)
					complete = false
				}
				f.Path[i] = name
			}
		}
		if !complete {
			f.PathIDs = raw.Path
		}
	}
	ops, all := traced(w.plan.operations, raw.OpTrace)
	switch {
	case raw.OpTrace == nil:
	case !all:
		f.OperationSlots = raw.OpTrace
	default:
		f.Operations = make([]string, len(ops))
		for i, op := range ops {
			f.Operations[i] = op.Alias
		}
	}
	if raw.Column != nil {
		if last := len(ops) - 1; last >= 0 && *raw.Column < uint64(len(ops[last].Columns)) {
			f.Column = ops[last].Columns[*raw.Column]
		} else {
			f.ColumnSlot = raw.Column
		}
	}
	for _, leaf := range raw.Faults {
		f.Faults = append(f.Faults, w.fault(leaf))
	}
	return f
}

// traced are the operations of a trace, if the request has them all.
func traced(body []named.Operation, slots []uint64) (ops []named.Operation, all bool) {
	for _, slot := range slots {
		if slot >= uint64(len(body)) {
			return nil, false
		}
		ops = append(ops, body[slot])
		body = body[slot].Operations
	}
	return ops, true
}

// pushMeaning puts what a refusal means beside the other members of a text.
func (w *walk) pushMeaning(r *Refusal) {
	w.push("code", r.Fault.Code)
	w.push("message", r.Message)
	w.push("outcome", r.Outcome.String())
	w.push("retryable", r.Retryable)
	if fields := r.Fault.fields(); len(fields) > 0 {
		details := make([]any, len(fields))
		for i, field := range fields {
			start := w.open()
			w.pushField(field)
			details[i] = w.close(start)
		}
		w.push("details", details)
	}
}

// pushField puts the code, the repository and the path of a fault.
func (w *walk) pushField(f *Fault) {
	w.push("code", f.Code)
	if f.Repo != "" {
		w.push("repo", f.Repo)
	}
	w.pushNumber("repo_slot", f.RepoSlot)
	if f.Path != nil {
		names := make([]any, len(f.Path))
		for i, name := range f.Path {
			if name != "" {
				names[i] = name
			}
		}
		w.push("path", names)
	}
	w.pushNumbers("path_ids", f.PathIDs)
}

func (w *walk) pushNumber(name string, number *uint64) {
	if number != nil {
		w.push(name, integer(*number))
	}
}

func (w *walk) pushNumbers(name string, numbers []uint64) {
	if numbers == nil {
		return
	}
	list := make([]any, len(numbers))
	for i, number := range numbers {
		list[i] = integer(number)
	}
	w.push(name, list)
}

func (w *walk) faultObject(f *Fault) any {
	start := w.open()
	w.pushField(f)
	if f.Operations != nil {
		aliases := make([]any, len(f.Operations))
		for i, alias := range f.Operations {
			aliases[i] = alias
		}
		w.push("op_trace", aliases)
	}
	w.pushNumbers("op_slots", f.OperationSlots)
	if f.Column != "" {
		w.push("column", f.Column)
	}
	w.pushNumber("column_slot", f.ColumnSlot)
	w.pushNumber("row_index", f.Row)
	w.pushNumber("iteration_index", f.Turn)
	w.pushNumber("grammar_member", f.GrammarMember)
	w.pushNumber("numeric_limit", f.Limit)
	if len(f.Faults) > 0 {
		faults := make([]any, len(f.Faults))
		for i, leaf := range f.Faults {
			faults[i] = w.faultObject(leaf)
		}
		w.push("faults", faults)
	}
	return w.close(start)
}

// faultValue names a fault inside of a reply that is no refusal itself.
func (w *walk) faultValue(v any, at *tree.Place, _ scope) (any, error) {
	fault := interpret(v)
	if fault == nil {
		return nil, at.Refuse("the reply has a fault that cannot be read")
	}
	return w.faultObject(w.fault(fault)), nil
}

func (w *walk) transaction(v any, at *tree.Place, in scope) (any, error) {
	return w.transactionMembers(v, at, in, false)
}

// transactionMembers names what became of a transaction. Beside the code in `reason` or
// `error` stands the whole fault, unless it stands in the refusal around already.
func (w *walk) transactionMembers(v any, at *tree.Place, in scope, refused bool) (any, error) {
	start := w.open()
	if err := w.members(w.transactionType, w.transactionType.Members, v, at, in); err != nil {
		return nil, err
	}
	if refused {
		// They mean nothing for a transaction that was not committed.
		kept := w.stack[:start]
		for _, member := range w.stack[start:] {
			if member.Name != "materialized" && member.Name != "visibility" {
				kept = append(kept, member)
			}
		}
		w.stack = kept
		return w.close(start), nil
	}
	fault := memberOf(v, w.num.txReason)
	if fault == nil {
		fault = memberOf(v, w.num.txError)
	}
	if fault != nil {
		named, err := w.faultValue(fault, at.Key("fault"), in)
		if err != nil {
			return nil, err
		}
		w.push("fault", named)
	}
	return w.close(start), nil
}
