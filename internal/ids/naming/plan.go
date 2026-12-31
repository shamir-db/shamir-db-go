// Package naming gives a reply its names back: field names for ids, aliases and labels for
// slots. It is the reply half of the named form (NAMED_FORM.md of the server, sections 11
// to 16) and a port of the crate shamir-query-named (src/reply).
//
//	NewPlan(request, repos)      what the reply is named by
//	Plan.Open(body)              the reply is decoded, and its outcome is known
//	Opened.Named(names, ...)     Go values, or the tree that Text writes as JSON
//
// The package has no dictionary and does no I/O. When names are missing, Named says which
// ids lack one, and is asked again when the caller has read them.
package naming

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/shamir-db/shamir-db-go/internal/ids/outcome"
	"github.com/shamir-db/shamir-db-go/internal/msgpack"
	"github.com/shamir-db/shamir-db-go/internal/named"
	"github.com/shamir-db/shamir-db-go/internal/named/tree"
	"github.com/shamir-db/shamir-db-go/internal/wire"
	"github.com/shamir-db/shamir-db-go/value"
)

// Plan is what a request keeps for its reply.
type Plan struct {
	effects outcome.Effects
	// operations are those of the batch, or the one read of a cursor or of a record.
	operations []named.Operation
	// id is the id of a batch as the caller wrote it, or nil: the reply only repeats it, and
	// has no place for a text.
	id any
	// repos is the scope table of the request.
	repos []string
}

// NewPlan makes the plan of a request; repos is the scope table of its body.
func NewPlan(request *named.Request, repos []string) *Plan {
	return &Plan{
		effects: outcome.Of(request), operations: request.Operations(), id: idOf(request.Get("batch", "id")), repos: repos,
	}
}

// PlanOf makes the plan of a request that is no batch and names no field. The session layer
// writes such requests itself, so there is only the name of the request, `add_auth_key`.
func PlanOf(op string) *Plan { return &Plan{effects: outcome.OfOp(op)} }

func idOf(node any) any {
	view, err := tree.Look(node, nil)
	switch {
	case err != nil:
		return nil
	case view.Kind == tree.Text:
		return view.Text
	case view.Kind == tree.Int:
		return view.Int
	case view.Kind == tree.Uint:
		return view.Uint
	}
	return nil
}

// Effects are what the request may leave behind.
func (p *Plan) Effects() outcome.Effects { return p.effects }

// Next is the plan of a request for the next page of a cursor that a request of the plan p
// has opened: only that one knows the names of its rows.
func (p *Plan) Next(request *named.Request) *Plan {
	return &Plan{effects: outcome.Of(request), operations: p.operations, repos: p.repos}
}

// Names answers for the dictionaries that the request has declared.
type Names interface {
	// Name gives the name of a field id of a repository.
	Name(repo string, id uint64) (name string, known bool)
}

// Reply is a reply with its names.
type Reply struct {
	// Kind names it: `batch`, `pong`. A transaction that was not committed is an `error`.
	Kind string
	// Refusal is set when the request was refused or not committed.
	Refusal *Refusal
	// Members are the other members by their names. In the form for Go they are a
	// map[string]any, objects inside are too, and the rows are []Record.
	Members map[string]any
	// tree is the whole reply in the form for a text.
	tree value.Object
	// Granted are the subscriptions that the server has granted.
	Granted []uint64
	// Passed are the members of a newer server that this module does not know.
	Passed []string
}

// Get gives a member of the reply in either form, or nil.
func (r *Reply) Get(name string) any {
	if v, ok := r.Members[name]; ok {
		return v
	}
	v, _ := tree.Get(r.tree, name)
	return v
}

// Record is one record of a result, in the form for Go.
type Record struct {
	// ID is the text of the record id, empty when the record has none.
	ID string
	// Fields are those of an object, else Value is the record.
	Fields map[string]any
	Value  any
}

// Text gives the named JSON of a reply that was named for it, of at most limit bytes.
func (r *Reply) Text(limit int) ([]byte, error) { return tree.WriteWithin(r.tree, limit) }

// Unnamed says that ids of the reply have no name in what was given.
type Unnamed struct {
	// IDs are the ids of each repository.
	IDs map[string][]uint64
}

func (e *Unnamed) Error() string {
	repos := make([]string, 0, len(e.IDs))
	for repo, ids := range e.IDs {
		repos = append(repos, fmt.Sprintf("%s: %d", tree.Quote(repo), ids))
	}
	slices.Sort(repos)
	return "the reply has field ids without a name, by repository: " + strings.Join(repos, "; ")
}

func unnamed(sets ...idSet) *Unnamed {
	missing := map[string][]uint64{}
	for _, set := range sets {
		for repo, ids := range set {
			missing[repo] = slices.AppendSeq(missing[repo], maps.Keys(ids))
		}
	}
	for _, ids := range missing {
		slices.Sort(ids)
	}
	return &Unnamed{IDs: missing}
}

// Opened is a decoded reply.
type Opened struct {
	plan   *Plan
	reader wire.Reader
	// tree is nil when the reply could not be read.
	tree any
	// Outcome is what the request did.
	Outcome outcome.Outcome
	refused *refused
}

// Open decodes the body of a reply. The result is never nil and has the outcome also when
// the reply cannot be read, which is the error: by then the request has run.
func (p *Plan) Open(body []byte) (*Opened, error) {
	o := &Opened{plan: p, Outcome: p.effects.WithoutReply()}
	t, err := load()
	if err != nil {
		return o, err
	}
	raw, err := msgpack.Decode(body)
	if err != nil {
		return o, fmt.Errorf("the reply is no MessagePack: %w", err)
	}
	return o, o.read(t, raw)
}

// read takes a reply that is no longer bytes.
func (o *Opened) read(t *tables, raw any) (err error) {
	o.Outcome, o.refused = o.plan.verdict(t, raw)
	o.tree, err = o.reader.Read("DbResponse", raw)
	return err
}

// Tree is the decoded reply with the numbers of the wire, nil when it could not be read.
// The caller must not change it.
func (o *Opened) Tree() any { return o.tree }

// Refusal is what the server says when it has refused a request that names nothing, such as
// those of a dictionary. It is nil otherwise.
func (o *Opened) Refusal() *Refusal {
	if o.refused == nil {
		return nil
	}
	fault := &Fault{Code: o.refused.fault.Label, Known: !o.refused.fault.Unknown, Limit: o.refused.fault.NumericLimit}
	return &Refusal{Fault: fault, Message: messageOf(fault), Outcome: o.refused.outcome, Retryable: o.refused.retryable, Requested: o.refused.requested, VisibleThrough: o.refused.visibleThrough, BlockingVersion: o.refused.blockingVersion}
}

// Page tells the number of the cursor of a page, and whether the server has more pages. It needs
// no names, and is false for every other reply.
func (o *Opened) Page() (cursor uint64, more bool) {
	t, err := load()
	if err != nil {
		return 0, false
	}
	number, payload := variantOf(o.tree)
	if number != t.num.cursorPage {
		return 0, false
	}
	cursor, _ = memberOf(payload, t.num.pageCursor).(uint64)
	more, _ = memberOf(payload, t.num.pageMore).(bool)
	return cursor, more
}

// CursorClosed is the body of the reply to `cancel_cursor`. The server gives it also for a
// cursor that it does not know.
func CursorClosed(id uint64) ([]byte, error) {
	t, err := load()
	if err != nil {
		return nil, err
	}
	return msgpack.Encode(msgpack.Map{{Key: t.num.cursorClosed, Value: msgpack.Map{{Key: t.num.closedID, Value: id}}}})
}

// refused is a refusal with the numbers of the wire.
type refused struct {
	fault   *wire.FaultError
	outcome outcome.Outcome
	// transaction, if there is one, is the TransactionInfo of what was not committed.
	transaction any
	// retryable: the same request can succeed later.
	retryable                                  bool
	requested, visibleThrough, blockingVersion uint64
}

func (p *Plan) refusedBy(fault *wire.FaultError, o outcome.Outcome, transaction any) *refused {
	return &refused{fault: fault, outcome: o, transaction: transaction, retryable: p.effects.Retryable(fault.Label, o)}
}

// verdict says what the root of a reply means for the request. The server answers a commit
// that failed with the reply of a commit, and a transactional batch that was rolled back
// with an empty batch: only the status of the transaction tells it.
func (p *Plan) verdict(t *tables, raw any) (outcome.Outcome, *refused) {
	number, payload := variantOf(raw)
	variant := t.root.VariantAt(number)
	if variant == nil {
		return p.effects.WithoutReply(), nil
	}
	num := &t.num
	var transaction any
	switch variant.Name {
	case "error", "as_of_visibility_timeout":
		var timeoutPayload any
		if variant.Name != "error" {
			timeoutPayload = payload
			payload = memberOf(payload, num.timeoutFault)
		}
		fault := interpret(payload)
		if fault == nil {
			return p.effects.WithoutReply(), nil
		}
		o := p.effects.Refused(fault.Label, !fault.Unknown, fault.OpTrace != nil)
		r := p.refusedBy(fault, o, nil)
		if variant.Name == "as_of_visibility_timeout" {
			r.requested, _ = memberOf(timeoutPayload, 1).(uint64)
			r.visibleThrough, _ = memberOf(timeoutPayload, 2).(uint64)
			r.blockingVersion, _ = memberOf(timeoutPayload, 3).(uint64)
		}
		return o, r
	case "repl":
		// A follower gets the refusal of its leader in a form of its own.
		if kind, payload := variantOf(payload); kind == num.replError {
			code, _ := memberOf(payload, num.replCode).(uint64)
			fault := faultOfCode(t, code)
			return p.effects.Refused(fault.Label, !fault.Unknown, false), nil
		}
	case "tx_committed":
		transaction = memberOf(payload, num.committedInfo)
	case "batch", "tx_batch":
		transaction = memberOf(memberOf(payload, num.batchResponse), num.responseInfo)
	}
	if transaction == nil || memberOf(transaction, num.txStatus) == any(num.txCommitted) {
		return outcome.Applied, nil
	}
	// Why it was rolled back, or what went wrong with it otherwise.
	fault := interpret(memberOf(transaction, num.txReason))
	if fault == nil {
		fault = interpret(memberOf(transaction, num.txError))
	}
	if memberOf(transaction, num.txStatus) != any(num.txAborted) {
		if fault == nil {
			fault = faultOfCode(t, num.walUnknown)
		}
		return outcome.Unknown, p.refusedBy(fault, outcome.Unknown, transaction)
	}
	if fault == nil {
		code, told := memberOf(transaction, num.txAbortCode).(uint64)
		if !told {
			code = num.aborted
		}
		fault = faultOfCode(t, code)
	}
	o := p.effects.Aborted(fault.Label)
	return o, p.refusedBy(fault, o, transaction)
}

func interpret(payload any) *wire.FaultError {
	if payload == nil {
		return nil
	}
	var fault *wire.FaultError
	if errors.As(wire.InterpretFault(payload), &fault) {
		return fault
	}
	return nil
}

func faultOfCode(t *tables, code uint64) *wire.FaultError {
	if fault := interpret(msgpack.Map{{Key: t.num.faultCode, Value: code}}); fault != nil {
		return fault
	}
	return &wire.FaultError{Code: code, Label: "unknown_fault", Unknown: true, WriteOutcomeUnknown: true}
}

// Form says what Named makes.
type Form uint8

const (
	// Values are for a Go program.
	Values Form = iota
	// Tree is for Reply.Text.
	Tree
)

// Named gives the reply its names. An *Unnamed says which ids lack one. With last that is
// no answer any more: an id in a row is refused, and one in a fault keeps its number,
// because the refusal matters more.
func (o *Opened) Named(names Names, form Form, last bool) (*Reply, error) {
	t, err := load()
	if err != nil {
		return nil, err
	}
	w := &walk{tables: t, plan: o.plan, reader: &o.reader, names: names, text: form == Tree, found: map[string]map[uint64]string{}}
	reply, err := w.reply(o)
	if err != nil {
		return nil, err
	}
	if len(w.missing) > 0 || !last && len(w.missingInFaults) > 0 {
		return nil, unnamed(w.missing, w.missingInFaults)
	}
	reply.Granted, reply.Passed = w.granted, o.reader.Passed()
	return reply, nil
}
