package shamir

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/shamir-db/shamir-db-go/internal/ids/naming"
	"github.com/shamir-db/shamir-db-go/internal/ids/outcome"
	"github.com/shamir-db/shamir-db-go/internal/named"
	"github.com/shamir-db/shamir-db-go/internal/named/form"
	"github.com/shamir-db/shamir-db-go/internal/named/tree"
	"github.com/shamir-db/shamir-db-go/internal/transport/link"
	"github.com/shamir-db/shamir-db-go/query"
	"github.com/shamir-db/shamir-db-go/value"
)

// TxOption changes a transaction of Begin or Transact.
type TxOption func(*txSettings)

type txSettings struct {
	repo      string
	isolation query.Isolation
	wait      value.Object
	repeats   int
	err       error
}

// TxRepo takes the tables of another repository than `main`. A transaction has one: the
// server ends it when a batch uses another.
func TxRepo(name string) TxOption { return func(s *txSettings) { s.repo = name } }

// TxIsolation says what the transaction sees of others, query.Snapshot by default.
func TxIsolation(level query.Isolation) TxOption {
	return func(s *txSettings) { s.isolation = level }
}

// TxWaitVisible lets Commit return only when every new reader sees the transaction.
func TxWaitVisible() TxOption {
	return func(s *txSettings) { s.wait = value.Object{{Name: "mode", Value: "strict"}} }
}

// TxWaitVisibleFor waits at most so long for the same, in whole milliseconds. After that
// Commit succeeds with Transaction.Pending.
func TxWaitVisibleFor(limit time.Duration) TxOption {
	return func(s *txSettings) {
		if limit < 0 || limit%time.Millisecond != 0 {
			s.err = invalid(fmt.Sprintf("TxWaitVisibleFor: %s is not a number of whole milliseconds", limit), nil)
		}
		s.wait = value.Object{{Name: "mode", Value: "bounded"}, {Name: "timeout_ms", Value: uint64(limit / time.Millisecond)}}
	}
}

// TxRepeats lets Transact do the whole transaction again after a conflict with another one,
// so many times at most. The pauses between begin with a tenth of a second and grow.
func TxRepeats(times int) TxOption {
	return func(s *txSettings) {
		if times < 0 {
			s.err = invalid("TxRepeats: the number is negative", nil)
		}
		s.repeats = times
	}
}

func txSettingsOf(options []TxOption) (txSettings, error) {
	s := txSettings{repo: "main"}
	for _, option := range options {
		if option != nil {
			option(&s)
		}
	}
	return s, s.err
}

// Tx is an open transaction: its batches see what the ones before have written, others see
// nothing of it until Commit, and then all of it. Its requests run one after another, so
// several goroutines may use it.
//
// It lives on the connection it was opened on. When that breaks, every call says that the
// transaction is gone, and nothing of it is in effect. The server ends it too when it gets no
// request for 30 seconds or when it is 5 minutes old, and after a batch that takes too long.
//
// Administrative operations of its batches, such as ddl.CreateTable, take effect at once and
// are not undone.
type Tx struct {
	client *Client
	db     string
	wait   value.Object

	id, snapshot uint64
	link         *link.Link
	session      uint64
	// release lets the next transaction of the session begin.
	release func()

	// turn has room for one, who works with the transaction and may use the rest.
	turn chan struct{}
	// state says what is still possible, and why the reason for less than all.
	state txState
	why   string
	// left is what is in effect once the transaction is over.
	left Outcome
	// administers: an administrative operation of it may be in effect.
	administers bool
	// conflict is the error after which all of it can be done again.
	conflict *Error
	// unanswered: the server may still open the transaction, although nobody waits for it.
	// missed: the link has ended before it was asked.
	unanswered, missed bool
}

type txState uint8

const (
	txOpen txState = iota
	// txBroken: only a rollback is left.
	txBroken
	txOver
)

const (
	whyGone = "the connection is lost on which the transaction was opened, and the transaction with it: " +
		"nothing of it is in effect, begin again"
	whyEnded = "the server has ended the transaction before its commit: it had no request for too long, was too old, " +
		"or an earlier batch was cancelled or went beyond a limit; nothing of it is in effect, begin again"
	whyElsewhere = "a batch has used another repository than that of the transaction, so the server has ended it: " +
		"nothing of it is in effect, and TxRepo chooses the repository"
	whyUnanswered = "a batch of the transaction has no answer, so nobody knows what the transaction has written: " +
		"only a rollback is left"
	whyUnknown   = "the commit of the transaction has no answer: nobody knows whether it is in effect"
	whyCommitted = "the transaction was committed before"
	whyAborted   = "the transaction was not committed, and it is over"
)

// Begin opens a transaction. Every one ends with Commit or Rollback:
//
//	tx, err := client.Begin(ctx, "app")
//	if err != nil {
//		return err
//	}
//	defer tx.Rollback(ctx) // does nothing after Commit
//
// The server allows one open transaction for each session, which is one Client. Begin waits
// until the one before has ended, at most as long as ctx or Limits.Request allows. For
// transactions at the same time open several clients, and never begin one inside another.
func (c *Client) Begin(ctx context.Context, db string, options ...TxOption) (*Tx, error) {
	settings, err := txSettingsOf(options)
	if err != nil {
		return nil, err
	}
	if settings.repeats > 0 {
		return nil, invalid("TxRepeats is for Transact, which can do the whole transaction again", nil)
	}
	return c.begin(ctx, db, settings)
}

func (c *Client) begin(ctx context.Context, db string, settings txSettings) (*Tx, error) {
	lowered, err := built("tx_begin", func(o *form.Object) {
		o.Version()
		o.Database(db)
		o.Put("repo", form.Part{Tree: settings.repo, Err: form.Name(settings.repo, "a repository")}, "TxRepo")
		if settings.isolation != "" {
			o.Set("isolation", string(settings.isolation))
		}
	})
	if err != nil {
		return nil, err
	}
	ctx, cancel := c.bounded(ctx, lowered)
	defer cancel()
	for {
		tx := &Tx{client: c, db: db, wait: settings.wait, turn: make(chan struct{}, 1), release: func() {}}
		got, err := c.runBy(ctx, lowered, naming.Values, tx.open)
		if tx.missed {
			// The link has ended while the transaction of somebody else was on it.
			continue
		}
		if err == nil && got.reply.Kind != "tx_opened" {
			err = &Error{Code: ErrProtocol, Message: "the server has answered with a " + got.reply.Kind + " and no transaction", Outcome: NotApplied}
		}
		if err != nil {
			if !tx.unanswered {
				tx.release()
			}
			return nil, storesNothing(err)
		}
		tx.id, tx.snapshot = unsigned(got.reply.Get("tx_handle")), unsigned(got.reply.Get("snapshot_version"))
		c.transactions.begun(tx)
		return tx, nil
	}
}

// open asks for the transaction as soon as the session has no other one.
func (tx *Tx) open(ctx context.Context, s sent, body []byte) ([]byte, error) {
	c := tx.client
	// After another try.
	tx.release()
	tx.missed = false
	place := c.transactions.place(s.link)
	select {
	case place <- struct{}{}:
	case <-s.link.Over():
		clear(body)
		tx.missed = true
		return nil, &link.RequestError{Outcome: link.NotApplied, Err: s.link.Err()}
	case <-ctx.Done():
		clear(body)
		return nil, &Error{Code: ErrCanceled, Message: "another transaction of this client is still open, and the server allows one at a time: " +
			"end it with Commit or Rollback, or open a second client", Outcome: NotApplied, Err: ctx.Err()}
	}
	release := sync.OnceFunc(func() { <-place })
	tx.link, tx.session, tx.release = s.link, s.session, release
	if lost := c.transactions.lost(s); lost != nil {
		// An earlier one is still open there, and nobody has it any more.
		var failure *Error
		if err := c.undo(ctx, s.link, lost.rollback(), nil); errors.As(err, &failure) && failure.Fault == nil {
			clear(body)
			return nil, err
		}
		c.transactions.ended(lost)
	}
	reply, err := c.exchange.DoLate(ctx, s.link, body, func(reply []byte) {
		// Nobody waits for the transaction any more.
		defer release()
		if opened, err := c.name(context.Background(), reply, s, naming.Values); err == nil && opened.Refusal == nil {
			late := &Tx{db: tx.db, id: unsigned(opened.Get("tx_handle"))}
			_ = c.undo(context.Background(), s.link, late.rollback(), nil)
		}
	})
	tx.unanswered = isUnanswered(err)
	return reply, err
}

// ID is the number that the server has given the transaction. Commit.Transaction of the
// journal has it too, see Client.ChangesSince.
func (tx *Tx) ID() uint64 { return tx.id }

// SnapshotVersion is the version of the repository that the transaction reads.
func (tx *Tx) SnapshotVersion() uint64 { return tx.snapshot }

// Execute runs a batch in the transaction and gives the results by their aliases. The batch
// is not Transactional by itself; what is said for the whole is an option of Begin.
//
// A batch that the server refuses leaves the transaction open when it had written nothing
// yet; else every later call is ErrTransactionRollbackOnly. The same holds for a batch without
// an answer, because its ctx has ended. Its outcome is NotApplied all the same: the client
// does not commit such a transaction.
func (tx *Tx) Execute(ctx context.Context, batch query.Batch) (*Results, error) {
	lowered, err := tx.batch(batch)
	if err != nil {
		return nil, err
	}
	if err := tx.enter(ctx); err != nil {
		return nil, err
	}
	defer tx.leave()
	if failure := tx.refusal(); failure != nil {
		return nil, failure
	}
	effects := outcome.Of(lowered)
	got, err := tx.client.runBy(ctx, lowered, naming.Values, func(ctx context.Context, s sent, body []byte) ([]byte, error) {
		if failure := tx.elsewhere(s); failure != nil {
			clear(body)
			return nil, failure
		}
		return tx.client.exchange.Do(ctx, s.link, body)
	})
	if err != nil {
		return nil, tx.failed(err, effects)
	}
	tx.administers = tx.administers || effects.Administers()
	reply := replyOf(got.reply, lowered, got.scope)
	if reply.Results == nil {
		return nil, &Error{Code: ErrProtocol, Message: "the reply is a " + reply.Kind + " and no batch", Outcome: Applied}
	}
	return reply.Results, nil
}

// Run runs one operation in the transaction. Decode makes Go values of the result.
func (tx *Tx) Run(ctx context.Context, op query.Operation) (*Result, error) {
	results, err := tx.Execute(ctx, query.NewBatch().Add(alone, op))
	if err != nil {
		return nil, err
	}
	result := results.Get(alone)
	if result == nil {
		return nil, &Error{Code: ErrProtocol, Message: "the server has left out the result of the operation", Outcome: Applied}
	}
	return result, nil
}

// ofTheWhole are members of a batch that the server refuses or ignores in an open transaction,
// and what stands in their place.
var ofTheWhole = []struct{ member, call, instead string }{
	{"isolation", "Isolation", "give TxIsolation to Begin"},
	{"visibility_wait", "WaitVisible", "give TxWaitVisible or TxWaitVisibleFor to Begin"},
	{"durability", "Durability", "the server uses that of the repository"},
	{"index_visibility", "IndexVisibility", "the server uses its own"},
}

func (tx *Tx) batch(batch query.Batch) (*named.Request, error) {
	part := query.SubBatch(batch).Operation()
	body, _ := tree.Get(part.Tree, "batch")
	for _, option := range ofTheWhole {
		if _, given := tree.Get(body, option.member); given {
			return nil, invalid(fmt.Sprintf("%s has no meaning for a batch of an open transaction: %s", option.call, option.instead), nil)
		}
	}
	lowered, err := built("tx_execute", func(o *form.Object) {
		o.Version()
		o.Database(tx.db)
		o.Set("tx_handle", tx.id)
		o.Put("batch", form.Part{Tree: body, Err: part.Err})
	})
	if err != nil {
		return nil, err
	}
	return lowered, sendable(lowered)
}

// Commit puts everything into effect, or nothing. A commit that new readers do not see yet is
// a success with Transaction.Pending.
//
// An error says with its Outcome what is in effect. After a conflict with another transaction
// it has Restart. A commit without an answer is OutcomeUnknown, and the client never sends it
// again. The server cannot be asked for it directly, but its journal helps: when a Commit of
// Client.ChangesSince from SnapshotVersion on has the ID of this transaction, it is in effect.
// That it is missing there proves nothing yet, and after a restart of the server the numbers
// may begin anew.
func (tx *Tx) Commit(ctx context.Context) (*Transaction, error) {
	lowered, err := built("tx_commit", func(o *form.Object) {
		o.Version()
		if tx.wait != nil {
			o.Set("visibility_wait", tx.wait)
		}
		o.Database(tx.db)
		o.Set("tx_handle", tx.id)
	})
	if err != nil {
		return nil, err
	}
	if err := tx.enter(ctx); err != nil {
		return nil, err
	}
	defer tx.leave()
	if failure := tx.refusal(); failure != nil {
		if tx.state == txOver {
			failure.Outcome = tx.left
		}
		return nil, failure
	}
	got, err := tx.client.runBy(ctx, lowered, naming.Values, func(ctx context.Context, s sent, body []byte) ([]byte, error) {
		if failure := tx.elsewhere(s); failure != nil {
			clear(body)
			return nil, failure
		}
		return tx.client.exchange.DoLate(ctx, s.link, body, func([]byte) { tx.confirmed() })
	})
	if err != nil {
		return tx.uncommitted(err)
	}
	members, isCommit := got.reply.Get("transaction").(map[string]any)
	if !isCommit {
		tx.finish(OutcomeUnknown, whyUnknown)
		return nil, &Error{Code: ErrProtocol, Message: "the server has answered the commit with a " + got.reply.Kind, Outcome: OutcomeUnknown}
	}
	tx.finish(Applied, whyCommitted)
	tx.confirmed()
	return transactionOf(members), nil
}

// codePending is what the server says of a write that is committed and not visible yet, where
// it has no other place for that.
const codePending Code = "write_committed_visibility_pending"

// uncommitted reads the error of a commit.
func (tx *Tx) uncommitted(err error) (*Transaction, error) {
	var failure *Error
	if !errors.As(err, &failure) {
		return nil, err
	}
	switch isRefusal := failure.Fault != nil; {
	case isRefusal && failure.Code == codePending && failure.Outcome == Applied:
		tx.finish(Applied, whyCommitted)
		tx.confirmed()
		return &Transaction{ID: tx.id, Status: "committed", SnapshotVersion: tx.snapshot, Pending: true, PendingReason: "reopen_required"}, nil
	case isRefusal && failure.Transaction == nil && slices.Contains(neverCommitted, failure.Code):
		// Each of these may be the answer to a second commit too, but this one was the first.
		failure.Outcome = NotApplied
		if slices.Contains(endings, failure.Code) {
			failure.Message = whyEnded
		}
		tx.finish(NotApplied, whyAborted)
		tx.confirmed()
	case isRefusal && failure.Transaction == nil && failure.Outcome == NotApplied:
		// The server has refused it before it took the transaction.
		tx.state, tx.why = txBroken, "the server has refused to commit the transaction ("+string(failure.Code)+"): only a rollback is left"
	case isRefusal, failure.Outcome == Applied:
		tx.finish(failure.Outcome, map[Outcome]string{NotApplied: whyAborted, Applied: whyCommitted, OutcomeUnknown: whyUnknown}[failure.Outcome])
		tx.confirmed()
	case failure.Outcome == OutcomeUnknown:
		tx.finish(OutcomeUnknown, whyUnknown)
		failure.Message = whyUnknown + "; " + failure.Message
		if failure.Code == ErrProtocol {
			tx.confirmed()
		}
	}
	tx.judge(failure)
	return nil, err
}

// Rollback undoes everything. After a Commit, a Rollback or the loss of the connection it does
// nothing and gives no error, so that `defer tx.Rollback(ctx)` is always right. It has 2
// seconds of its own when ctx has ended.
//
// An error says that the server did not confirm the end. Nothing of the transaction is in
// effect all the same, but the server may keep it for half a minute.
func (tx *Tx) Rollback(ctx context.Context) error {
	ctx, cancel := forEnding(ctx)
	defer cancel()
	if err := tx.enter(ctx); err != nil {
		return err
	}
	defer tx.leave()
	if _ = tx.refusal(); tx.state == txOver {
		return nil
	}
	tx.finish(NotApplied, "the transaction was rolled back before")
	err := tx.client.undo(ctx, tx.link, tx.rollback(), tx.confirmed)
	var failure *Error
	switch {
	case !errors.As(err, &failure), failure.Code == ErrTransactionNotFound:
		tx.confirmed()
		return nil
	case failure.Fault != nil:
		tx.confirmed()
	case !isUnanswered(err):
		// It was not sent, and the next transaction has to begin with it.
		tx.client.transactions.abandon(tx)
		tx.release()
	}
	return storesNothing(err)
}

// rollback is the request that ends the transaction. Its members were checked by the one that
// has opened it.
func (tx *Tx) rollback() *named.Request {
	request, _ := built("tx_rollback", func(o *form.Object) {
		o.Database(tx.db)
		o.Set("tx_handle", tx.id)
	})
	return request
}

// enter waits until nobody works with the transaction. leave ends that.
func (tx *Tx) enter(ctx context.Context) error {
	select {
	case tx.turn <- struct{}{}:
		return nil
	default:
	}
	select {
	case tx.turn <- struct{}{}:
		return nil
	case <-ctx.Done():
		return &Error{Code: ErrCanceled, Message: "another request of the transaction is still at work", Outcome: NotApplied, Err: ctx.Err()}
	}
}

func (tx *Tx) leave() { <-tx.turn }

// refusal is why the transaction takes no more requests, or nil.
func (tx *Tx) refusal() *Error {
	if tx.state != txOver && isOver(tx.link) {
		tx.finish(NotApplied, whyGone)
	}
	switch tx.state {
	case txBroken:
		return &Error{Code: ErrTransactionRollbackOnly, Message: tx.why, Outcome: NotApplied}
	case txOver:
		return &Error{Code: ErrTransactionNotFound, Message: tx.why, Outcome: NotApplied}
	}
	return nil
}

// elsewhere refuses a request that would go over another link than that of the transaction.
func (tx *Tx) elsewhere(s sent) *Error {
	if s.link == tx.link {
		return nil
	}
	tx.finish(NotApplied, whyGone)
	return tx.refusal()
}

func (tx *Tx) finish(left Outcome, why string) { tx.state, tx.left, tx.why = txOver, left, why }

// confirmed: the server has said that the transaction is over, so the next one can begin.
func (tx *Tx) confirmed() {
	tx.client.transactions.ended(tx)
	tx.release()
}

// endings are the refusals after which the server has the transaction no more, and
// neverCommitted those after which the first commit of a transaction did nothing.
var (
	endings        = []Code{ErrTransactionNotFound, "tx_expired"}
	neverCommitted = append(slices.Clip(endings), ErrAccessDenied, "tx_wrong_db")
)

// failed reads the error of a batch.
func (tx *Tx) failed(err error, effects outcome.Effects) error {
	var failure *Error
	if !errors.As(err, &failure) {
		return err
	}
	if effects.Administers() && failure.Outcome != NotApplied {
		tx.administers = true
	}
	switch isRefusal := failure.Fault != nil; {
	case isRefusal && slices.Contains(endings, failure.Code):
		tx.finish(NotApplied, whyEnded)
		tx.confirmed()
		failure.Message = whyEnded
	case isRefusal && failure.Code == "tx_wrong_repo":
		tx.finish(NotApplied, whyElsewhere)
		tx.confirmed()
		failure.Message = whyElsewhere
	case !isRefusal && failure.Outcome == OutcomeUnknown:
		tx.state, tx.why = txBroken, whyUnanswered
		if !effects.Administers() {
			failure.Outcome = NotApplied
		}
	}
	tx.judge(failure)
	return err
}

// conflicts are the refusals because of another transaction.
var conflicts = []Code{ErrTransactionConflict, ErrVersionConflict, ErrLockTimeout}

// judge says of a proven conflict that all may be done again.
func (tx *Tx) judge(failure *Error) {
	if failure.Fault == nil || failure.Outcome != NotApplied || !slices.Contains(conflicts, failure.Code) {
		return
	}
	if tx.administers {
		failure.Message += "; the administrative operations of the transaction are in effect all the same"
		return
	}
	failure.Restart, tx.conflict = true, failure
}

// Transact runs fn in a transaction, and commits when fn gives no error; else it rolls back
// and gives the error of fn. fn does not end the transaction itself.
//
//	_, err := shamir.Transact(ctx, client, "app", func(ctx context.Context, tx *shamir.Tx) error {
//		account, err := tx.Run(ctx, query.From("accounts").Where(query.Field("name").Eq("Ada")))
//		...
//	}, shamir.TxIsolation(query.Serializable), shamir.TxRepeats(5))
//
// With TxRepeats it runs fn again in a new transaction when this one has met a proven conflict
// with another one, see Error.Restart, and never otherwise. So what fn does beside the
// transaction may happen several times.
func Transact(ctx context.Context, c *Client, db string, fn func(ctx context.Context, tx *Tx) error, options ...TxOption) (*Transaction, error) {
	settings, err := txSettingsOf(options)
	if err != nil {
		return nil, err
	}
	if fn == nil {
		return nil, invalid("the function of the transaction is nil", nil)
	}
	for try := 0; ; try++ {
		done, again, err := c.transact(ctx, db, fn, settings)
		if !again || try >= settings.repeats || pause(ctx, try) != nil {
			return done, err
		}
	}
}

func (c *Client) transact(ctx context.Context, db string, fn func(ctx context.Context, tx *Tx) error, settings txSettings) (done *Transaction, again bool, err error) {
	tx, err := c.begin(ctx, db, settings)
	if err != nil {
		return nil, false, err
	}
	// Also when fn panics. After a commit it does nothing.
	defer func() { _ = tx.Rollback(ctx) }()
	if err = fn(ctx, tx); err == nil {
		done, err = tx.Commit(ctx)
	}
	var failure *Error
	if errors.As(err, &failure) && tx.enter(ctx) == nil {
		again = failure == tx.conflict
		tx.leave()
	}
	return done, again, err
}

// transactions are those of a client.
type transactions struct {
	mu sync.Mutex
	// places has one for each link. Whoever has put something in may have the one open
	// transaction of its session.
	places map[*link.Link]chan struct{}
	// last is the newest transaction, until the server has said that it is over. abandoned:
	// nobody will ask the server for its end.
	last      *Tx
	abandoned bool
}

func (t *transactions) place(l *link.Link) chan struct{} {
	t.mu.Lock()
	defer t.mu.Unlock()
	place := t.places[l]
	if place != nil {
		return place
	}
	for old := range t.places {
		select {
		case <-old.Gone():
			delete(t.places, old)
		default:
		}
	}
	if t.places == nil {
		t.places = map[*link.Link]chan struct{}{}
	}
	place = make(chan struct{}, 1)
	t.places[l] = place
	return place
}

func (t *transactions) begun(tx *Tx) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.last, t.abandoned = tx, false
}

func (t *transactions) abandon(tx *Tx) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.abandoned = t.last == tx
}

func (t *transactions) ended(tx *Tx) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.last == tx {
		t.last = nil
	}
}

// lost is a transaction that the session of s may still have and nobody else, or nil: it was
// abandoned, or the session has gone on after the loss of its link. It is rolled back also when
// its commit has no answer: either the commit was carried out, or it never will be.
func (t *transactions) lost(s sent) *Tx {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.last != nil && s.session != 0 && t.last.session == s.session && (t.abandoned || t.last.link != s.link) {
		return t.last
	}
	return nil
}
