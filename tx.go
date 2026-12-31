package shamir

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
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

// TxOption changes a transaction of Begin or Client.Transact.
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

// TxRepeats lets Client.Transact do the whole transaction again after a conflict with another one,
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
// nothing of it until Commit, and then all of it. Its batches and the commit run one after
// another, so several goroutines may use it.
//
// It lives on the connection it was opened on. When that breaks, every call says that the
// transaction is gone. The server ends it too when it gets no request for 30 seconds or when it
// is 5 minutes old, and after a batch that is cancelled or goes beyond a limit.
//
// Administrative operations of its batches, such as ddl.CreateTable, take effect at once and
// are not undone. Where it says here that nothing is in effect, they are left out.
type Tx struct {
	client *Client
	db     string
	wait   value.Object

	id, snapshot uint64
	link         *link.Link
	session      uint64
	// at is its place among the transactions of the session.
	at *place

	// turn has room for one: whoever has a batch or the commit at work.
	turn chan struct{}

	mu sync.Mutex
	// state says what is still possible, and why the reason for less than all.
	state txState
	why   string
	// left is what is in effect once the transaction is over.
	left Outcome
	// administers: an administrative operation of it may be in effect.
	administers bool
	// outcome is the state shared with results and rows that came from this transaction.
	outcome *transactionOutcome
	// conflict is the error after which all of it can be done again.
	conflict *Error
	// unwanted: Rollback was called while the commit was at work.
	unwanted bool
	// commits counts the calls of Commit that have not returned.
	commits int
	// begun is zero until the server has opened it, used is when the last request was over, and
	// working counts those that are not.
	begun, used time.Time
	working     int
}

type txState uint8

const (
	txOpen txState = iota
	// txBroken: only a rollback is left.
	txBroken
	// txCommitting: the commit decides, whatever else is asked for.
	txCommitting
	txOver
)

// Reasons why a transaction is over or broken. What is left of it stands behind them, see
// Tx.reason.
const (
	whyGone  = "the connection is lost on which the transaction was opened, and the transaction with it"
	whyEnded = "the server has ended the transaction before its commit: it had no request for too long, was too old, " +
		"or an earlier batch was cancelled or went beyond a limit"
	whyForgotten = "the transaction had no request for 30 seconds or was 5 minutes old, which is when the server ends it, " +
		"and another one of this client has taken its place"
	whyElsewhere = "a batch has used another repository than that of the transaction, which TxRepo chooses, " +
		"so the server has ended it"
	whyRolledBack = "the transaction was rolled back before"
	whyAborted    = "the transaction was not committed, and it is over"
	whyUnanswered = "a batch of the transaction has no answer, so nobody knows what the transaction has written: " +
		"only a rollback is left"
	whyUnreadable = "a batch of the transaction has failed in a way that leaves unknown what it has written: " +
		"only a rollback is left"
	whyUnknown   = "the commit of the transaction has no answer: nobody knows whether it is in effect"
	whyCommitted = "the transaction was committed before"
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
// until the one before has ended, at most as long as ctx or Limits.Request allows. One that
// nobody has used for 30 seconds, or that is 5 minutes old, is given up for it: the server ends
// those. For transactions at the same time open several clients, and never begin one inside
// another.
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
	tx := &Tx{client: c, db: db, wait: settings.wait, turn: make(chan struct{}, 1), outcome: &transactionOutcome{}}
	o := &opening{tx: tx}
	for try := 0; ; {
		o.missed, o.underWay = false, false
		got, err := c.runBy(ctx, lowered, naming.Values, o.send)
		if err == nil && got.reply.Kind != "tx_opened" {
			err = &Error{Code: ErrProtocol, Message: "the server has answered with a " + got.reply.Kind + " and no transaction", Outcome: NotApplied}
		}
		if err == nil {
			tx.opened(unsigned(got.reply.Get("tx_handle")), unsigned(got.reply.Get("snapshot_version")))
			return tx, nil
		}
		if o.missed {
			// The link has ended while the transaction of somebody else was on it.
			continue
		}
		if errors.Is(err, codeAlreadyOpen) && c.transactions.isLeft(tx.session) {
			// The session has one that nobody works with: mostly nobody has heard of it. The server
			// ends it by itself, or the next try does.
			ended := pauseForLeft(ctx, try)
			if ended == nil {
				try++
				continue
			}
			err = &Error{Code: ErrCanceled, Outcome: NotApplied, Err: ended, Message: "the server still has a transaction of this session " +
				"whose opening had no answer: it ends it after 30 seconds"}
		}
		if !o.underWay {
			tx.at.give(tx)
		}
		return nil, changesNothing(err)
	}
}

// codeAlreadyOpen: the session has an open transaction.
const codeAlreadyOpen Code = "tx_already_open"

// opening asks the server for a transaction.
type opening struct {
	tx *Tx
	// missed: the link has ended before the server was asked.
	missed bool
	// underWay: the server may still open it, although nobody waits for it. Until its answer the
	// place is taken.
	underWay bool
}

// send asks as soon as the session has no other transaction.
func (o *opening) send(ctx context.Context, s sent, body []byte) ([]byte, error) {
	tx, c := o.tx, o.tx.client
	o.missed = false
	if tx.link != s.link {
		tx.at.give(tx)
		tx.at, tx.link, tx.session = c.transactions.place(s.link), s.link, s.session
	}
	forgotten, err := tx.at.take(ctx, s.link.Over(), tx)
	switch {
	case errors.Is(err, errOver):
		clear(body)
		o.missed = true
		return nil, &link.RequestError{Outcome: link.NotApplied, Err: s.link.Err()}
	case err != nil:
		clear(body)
		return nil, &Error{Code: ErrCanceled, Message: "another transaction of this client is still open, and the server allows one at a time: " +
			"end it with Commit or Rollback, or open a second client", Outcome: NotApplied, Err: err}
	}
	if forgotten != nil {
		c.transactions.abandon(forgotten)
	}
	if lost := c.transactions.lost(s); lost != nil {
		// An earlier one may still be open there, and nobody has it any more.
		var failure *Error
		if err := c.undo(ctx, s.link, lost.rollback(), nil); errors.As(err, &failure) && failure.Fault == nil {
			clear(body)
			return nil, err
		}
		c.transactions.ended(lost)
	}
	left := c.transactions.isLeft(s.session)
	var answered atomic.Bool
	reply, err := c.exchange.DoLate(ctx, s.link, body, func(reply []byte, err error) {
		// Nobody waits for the transaction any more.
		defer tx.at.give(tx)
		if isUnclear(err) {
			// The server has failed over it, and may have opened one whose number nobody knows.
			return
		}
		opened := err == nil && c.dropLate(s, tx.db, reply)
		if opened || !left {
			answered.Store(true)
			c.transactions.heard(s.session)
		}
	})
	o.underWay = isUnderWay(err)
	if isUnclear(err) {
		c.transactions.unheardIn(s.session)
		if answered.Load() {
			// The answer was faster.
			c.transactions.heard(s.session)
		}
	}
	return reply, err
}

// dropLate rolls back a transaction that the server has opened when nobody waited for it any more.
// It says whether the reply has opened one.
func (c *Client) dropLate(s sent, db string, reply []byte) bool {
	opened, err := s.late(reply)
	if err != nil || opened.Refusal != nil || opened.Kind != "tx_opened" {
		return false
	}
	unwanted := &Tx{db: db, id: unsigned(opened.Get("tx_handle")), link: s.link, session: s.session}
	var failure *Error
	if err := c.undo(context.Background(), s.link, unwanted.rollback(), nil); errors.As(err, &failure) && failure.Fault == nil {
		// The session may have it still, and the next one begins with its end.
		c.transactions.abandon(unwanted)
	}
	return true
}

// opened: the server has opened the transaction.
func (tx *Tx) opened(id, snapshot uint64) {
	tx.id, tx.snapshot = id, snapshot
	tx.mu.Lock()
	tx.begun = time.Now()
	tx.used = tx.begun
	tx.mu.Unlock()
	tx.client.transactions.begun(tx)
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
// yet; else every later call is ErrTransactionRollbackOnly, and ErrTransactionNotFound when the
// server has ended the transaction for it: after a timeout, a cancelled batch, or a limit that
// was passed.
//
// A batch without an answer, because its ctx has ended, leaves ErrTransactionRollbackOnly too,
// unless it only reads. Its outcome is NotApplied all the same: the client does not commit such
// a transaction.
//
// Results are no promise that the transaction is still open. The server does not stop a batch
// that it has begun, so one beside a Rollback may succeed; only Commit says that nothing of it is
// in effect.
func (tx *Tx) Execute(ctx context.Context, batch query.Batch) (*Results, error) {
	return tx.execute(ctx, batch, false)
}

func (tx *Tx) execute(ctx context.Context, batch query.Batch, requireResult bool) (*Results, error) {
	lowered, err := tx.batch(batch)
	if err != nil {
		return nil, err
	}
	if err := tx.enter(ctx); err != nil {
		return nil, err
	}
	defer tx.leave()
	if failure := tx.start(txOpen); failure != nil {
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
	tx.succeeded(effects)
	reply := replyOf(got.reply, lowered, got.scope)
	if reply.Results == nil {
		return nil, tx.protocolFailure("the reply is a "+reply.Kind+" and no batch", effects)
	}
	reply.Results.setTransactionOutcome(tx.outcome, effects)
	if requireResult && reply.Results.Get(alone) == nil {
		return nil, tx.protocolFailure("the server has left out the result of the operation", effects)
	}
	return reply.Results, nil
}

// Run runs one operation in the transaction. Decode makes Go values of the result.
func (tx *Tx) Run(ctx context.Context, op query.Operation) (*Result, error) {
	results, err := tx.execute(ctx, query.NewBatch().Add(alone, op), true)
	if err != nil {
		return nil, err
	}
	return results.Get(alone), nil
}

func (tx *Tx) protocolFailure(message string, effects outcome.Effects) *Error {
	failure := &Error{Code: ErrProtocol, Message: message, Outcome: OutcomeUnknown}
	tx.protocolAfterExecution(failure, effects)
	return failure
}

func (tx *Tx) protocolAfterExecution(failure *Error, effects outcome.Effects) {
	tx.mu.Lock()
	defer tx.mu.Unlock()
	switch {
	case effects.Writes() && effects.Administers():
		failure.Outcome = OutcomeUnknown
	case effects.Administers():
		failure.Outcome = Applied
	default:
		failure.Outcome = NotApplied
	}
	if effects.Administers() {
		tx.administers = true
		tx.conflict = nil
	}
	if tx.state != txOver && !effects.ReadsOnly() {
		tx.state, tx.why = txBroken, whyUnreadable
		tx.publish(NotApplied)
	}
}

// FetchTx runs one operation in a transaction and decodes its result, see Decode.
func FetchTx[T any](ctx context.Context, tx *Tx, op query.Operation) (T, error) {
	result, err := tx.Run(ctx, op)
	if err != nil {
		var none T
		return none, err
	}
	return Decode[T](result)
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
// again. The server cannot be asked for it directly. A record that only this transaction writes
// tells it when it is there, and so does the journal, to a superuser: a Commit of
// Client.ChangesSince from SnapshotVersion on that has the ID of this transaction. That it is
// missing proves nothing yet, because the server may still be at work, and after a restart of the
// server the numbers may begin anew.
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
	tx.mu.Lock()
	tx.commits++
	tx.mu.Unlock()
	defer func() {
		tx.mu.Lock()
		tx.commits--
		tx.mu.Unlock()
	}()
	if err := tx.enter(ctx); err != nil {
		var failure *Error
		if errors.As(err, &failure) {
			tx.mu.Lock()
			tx.look()
			switch tx.state {
			case txOpen:
				// Another Commit is waiting, and may still put it into effect.
				if tx.commits > 1 {
					failure.Outcome = OutcomeUnknown
				}
			case txCommitting:
				failure.Outcome = OutcomeUnknown
			case txOver:
				failure.Outcome = tx.left
			}
			tx.mu.Unlock()
		}
		return nil, err
	}
	defer tx.leave()
	if failure := tx.start(txCommitting); failure != nil {
		return nil, failure
	}
	got, err := tx.client.runBy(ctx, lowered, naming.Values, func(ctx context.Context, s sent, body []byte) ([]byte, error) {
		if failure := tx.elsewhere(s); failure != nil {
			clear(body)
			return nil, failure
		}
		return tx.client.exchange.DoLate(ctx, s.link, body, func(reply []byte, err error) { tx.endedLate(s, reply, err) })
	})
	if err != nil {
		return tx.uncommitted(ctx, err)
	}
	members, isCommit := got.reply.Get("transaction").(map[string]any)
	if !isCommit {
		err = &Error{Code: ErrProtocol, Message: "the server has answered the commit with a " + got.reply.Kind, Outcome: OutcomeUnknown}
		return tx.uncommitted(ctx, err)
	}
	tx.mu.Lock()
	tx.done()
	tx.finish(Applied, whyCommitted)
	tx.mu.Unlock()
	tx.confirmed()
	return transactionOf(members), nil
}

// endedLate hears the answer to a commit that nobody waits for any more: whether the server still
// has the transaction.
func (tx *Tx) endedLate(s sent, reply []byte, err error) {
	if err == nil {
		answer, unreadable := s.late(reply)
		if unreadable != nil || answer.Refusal == nil || !isStillOpen(refusalOf(answer.Refusal)) {
			tx.confirmed()
			return
		}
	}
	tx.passOn()
}

// codePending is what the server says of a write that is committed and not visible yet, where
// it has no other place for that.
const codePending Code = "write_committed_visibility_pending"

// uncommitted reads the error of a commit.
func (tx *Tx) uncommitted(ctx context.Context, err error) (*Transaction, error) {
	var failure *Error
	if !errors.As(err, &failure) {
		return nil, err
	}
	done, confirmed := tx.judgeCommit(failure)
	switch {
	case confirmed:
		tx.confirmed()
	case isUnclear(err) && !isUnderWay(err):
		tx.passOn()
	}
	if done != nil {
		return done, nil
	}
	tx.mu.Lock()
	unwanted := tx.unwanted
	tx.mu.Unlock()
	if unwanted {
		// It does nothing when the commit has ended the transaction.
		_ = tx.Rollback(ctx)
		failure.Retryable = false
	}
	return nil, err
}

// judgeCommit says what became of the transaction: it is committed all the same, or confirmed
// tells whether the server has it no more.
func (tx *Tx) judgeCommit(failure *Error) (done *Transaction, confirmed bool) {
	tx.mu.Lock()
	defer tx.mu.Unlock()
	tx.done()
	switch isRefusal := failure.Fault != nil; {
	case isRefusal && failure.Code == codePending && failure.Outcome == Applied:
		tx.finish(Applied, whyCommitted)
		return &Transaction{ID: tx.id, Status: "committed", SnapshotVersion: tx.snapshot, Pending: true, PendingReason: "reopen_required", Materialized: false}, true
	case isRefusal && failure.Transaction == nil && slices.Contains(neverCommitted, failure.Code):
		// Each of these may be the answer to a second commit too, but this one was the first.
		failure.Outcome = NotApplied
		tx.finish(NotApplied, whyAborted)
		if slices.Contains(endings, failure.Code) {
			tx.why = whyEnded
			failure.Message = tx.reason()
		}
		confirmed = true
	case isRefusal && isStillOpen(failure):
		if tx.state != txOver {
			tx.state, tx.why = txBroken, "the server has refused to commit the transaction ("+string(failure.Code)+"): only a rollback is left"
			tx.publish(NotApplied)
		}
	case isRefusal, failure.Outcome == Applied:
		tx.finish(failure.Outcome, map[Outcome]string{NotApplied: whyAborted, Applied: whyCommitted, OutcomeUnknown: whyUnknown}[failure.Outcome])
		confirmed = true
	case failure.Outcome == OutcomeUnknown:
		tx.finish(OutcomeUnknown, whyUnknown)
		failure.Message = whyUnknown + "; " + failure.Message
		confirmed = failure.Code == ErrProtocol
	default:
		// It was not sent.
		tx.state = txOpen
		tx.publish(NotApplied)
		tx.lookAfter(failure)
	}
	tx.judge(failure)
	return nil, confirmed
}

// Rollback undoes everything, also beside a batch that is at work, although that may still
// succeed, see Execute. After a Commit, a Rollback or the loss of the connection it does nothing
// and gives no error, so that `defer tx.Rollback(ctx)` is always right. It has 2 seconds of its
// own when ctx has ended.
//
// Beside a Commit that is at work it does nothing at once: the server decides, and Commit says
// how. When Commit fails and the transaction is still open, it is rolled back then.
//
// An error says that the server did not confirm the end. Nothing of the transaction is in
// effect all the same, and it is over for this client.
func (tx *Tx) Rollback(ctx context.Context) error {
	tx.mu.Lock()
	tx.look()
	if tx.state == txCommitting || tx.state == txOver {
		tx.unwanted = tx.state == txCommitting
		tx.mu.Unlock()
		return nil
	}
	tx.finish(NotApplied, whyRolledBack)
	tx.used = time.Now()
	tx.mu.Unlock()

	ctx, cancel := forEnding(ctx)
	defer cancel()
	err := tx.client.undo(ctx, tx.link, tx.rollback(), func(err error) {
		if err == nil {
			tx.confirmed()
		} else {
			tx.passOn()
		}
	})
	var failure *Error
	switch {
	case !errors.As(err, &failure), failure.Code == ErrTransactionNotFound:
		tx.confirmed()
		return nil
	case failure.Fault != nil:
		tx.confirmed()
	case !isUnderWay(err):
		tx.passOn()
	}
	failure.Retryable = false
	return changesNothing(err)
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

// enter waits until no batch of the transaction is at work. leave ends that.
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

// start begins a request, or says why the transaction takes no more. During it the transaction
// is in this state.
func (tx *Tx) start(state txState) *Error {
	tx.mu.Lock()
	defer tx.mu.Unlock()
	tx.look()
	switch {
	case tx.state == txBroken:
		return &Error{Code: ErrTransactionRollbackOnly, Message: tx.why, Outcome: NotApplied}
	case tx.state == txOver:
		failure := &Error{Code: ErrTransactionNotFound, Message: tx.reason(), Outcome: NotApplied}
		if state == txCommitting {
			failure.Outcome = tx.left
		}
		return failure
	}
	tx.state = state
	if state == txCommitting {
		tx.publish(OutcomeUnknown)
	} else {
		tx.publish(NotApplied)
	}
	tx.working++
	return nil
}

// The methods from here to judge need the mutex.

// done ends what start has begun.
func (tx *Tx) done() { tx.working, tx.used = tx.working-1, time.Now() }

// look notes that the connection of the transaction is lost.
func (tx *Tx) look() {
	if (tx.state == txOpen || tx.state == txBroken) && isOver(tx.link) {
		tx.finish(NotApplied, whyGone)
	}
}

// lookAfter is look after a request that may have met the end of the connection.
func (tx *Tx) lookAfter(failure *Error) {
	if tx.look(); tx.state == txOver && failure.Code == ErrTransactionNotFound {
		failure.Message = tx.reason()
	}
}

func (tx *Tx) finish(left Outcome, why string) {
	tx.state, tx.left, tx.why = txOver, left, why
	if left == Applied || left == OutcomeUnknown {
		tx.conflict = nil
	}
	tx.publish(left)
}

func (tx *Tx) publish(left Outcome) {
	if tx.outcome != nil {
		tx.outcome.store(left)
	}
}

// reason is why the transaction is over, and what is left of it.
func (tx *Tx) reason() string {
	switch {
	case tx.left != NotApplied:
		return tx.why
	case tx.administers:
		return tx.why + "; only its administrative operations are in effect"
	}
	return tx.why + "; nothing of it is in effect"
}

// judge says of a proven conflict that all may be done again, and never that the same request
// of a transaction may be that is not open any more.
func (tx *Tx) judge(failure *Error) {
	if tx.state != txOpen {
		failure.Retryable = false
	}
	if failure.Fault == nil || failure.Outcome != NotApplied || !slices.Contains(conflicts, failure.Code) {
		return
	}
	if tx.administers {
		failure.Message += "; the administrative operations of the transaction are in effect all the same"
		return
	}
	tx.conflict, failure.Restart, failure.restartTx = failure, true, tx
}

// expires is how long the transaction can live on the server when nobody uses it any more. When
// that time is over, it is over here too, but for a commit at work.
func (tx *Tx) expires() time.Duration {
	tx.mu.Lock()
	defer tx.mu.Unlock()
	if tx.begun.IsZero() {
		// Its opening has no answer yet, or that is on its way.
		return longestLife
	}
	left := longestLife - time.Since(tx.begun)
	if tx.working == 0 {
		left = min(left, longestIdle-time.Since(tx.used))
	}
	if left <= 0 && (tx.state == txOpen || tx.state == txBroken) {
		tx.finish(NotApplied, whyForgotten)
	}
	return left
}

// elsewhere refuses a request that would go over another link than that of the transaction.
func (tx *Tx) elsewhere(s sent) *Error {
	if s.link == tx.link {
		return nil
	}
	return &Error{Code: ErrTransactionNotFound, Message: whyGone, Outcome: NotApplied}
}

// confirmed: the server has said that the transaction is over, so the next one can begin.
func (tx *Tx) confirmed() {
	tx.client.transactions.ended(tx)
	tx.at.give(tx)
}

// passOn: the server may have the transaction still, and nobody ends it any more but the next one,
// which begins with that.
func (tx *Tx) passOn() {
	tx.client.transactions.abandon(tx)
	tx.at.give(tx)
}

// isStillOpen reports whether the server has refused a commit before it took the transaction.
func isStillOpen(failure *Error) bool {
	return failure.Transaction == nil && failure.Outcome == NotApplied && !slices.Contains(neverCommitted, failure.Code)
}

// endings are the refusals after which the server has the transaction no more, and
// neverCommitted those after which the first commit of a transaction did nothing.
var (
	endings        = []Code{ErrTransactionNotFound, "tx_expired"}
	neverCommitted = append(slices.Clip(endings), ErrAccessDenied, "tx_wrong_db")
)

// conflicts are the refusals because of another transaction.
var conflicts = []Code{ErrTransactionConflict, ErrVersionConflict, ErrLockTimeout}

func (tx *Tx) succeeded(effects outcome.Effects) {
	tx.mu.Lock()
	defer tx.mu.Unlock()
	tx.done()
	if effects.Administers() {
		tx.administers = true
		tx.conflict = nil
	}
}

// failed reads the error of a batch.
func (tx *Tx) failed(err error, effects outcome.Effects) error {
	var failure *Error
	if !errors.As(err, &failure) {
		return err
	}
	if tx.judgeBatch(failure, effects) {
		tx.confirmed()
	}
	return err
}

// judgeBatch says what the error of a batch leaves of the transaction. confirmed: the server has
// it no more.
func (tx *Tx) judgeBatch(failure *Error, effects outcome.Effects) (confirmed bool) {
	tx.mu.Lock()
	defer tx.mu.Unlock()
	tx.done()
	requestAdministers := effects.Administers() && failure.Outcome != NotApplied
	wasNotApplied := failure.Outcome == NotApplied
	isApplied := failure.Outcome == Applied
	if requestAdministers {
		tx.administers = true
		tx.conflict = nil
	}
	isRefusal := failure.Fault != nil
	isUnknown := !isRefusal && failure.Outcome == OutcomeUnknown
	if effects.Administers() && effects.Writes() && failure.Outcome != NotApplied {
		failure.Outcome = OutcomeUnknown
		isUnknown = true
	}
	isProtocol := failure.Code == ErrProtocol
	if !effects.Administers() && failure.Outcome == Applied {
		failure.Outcome = NotApplied
	}
	if isUnknown && !effects.Administers() {
		// The transaction is never committed then.
		failure.Outcome = NotApplied
	}
	switch isEnding := isRefusal && slices.Contains(endings, failure.Code); {
	case tx.state == txOver:
		// It was rolled back meanwhile, or given up.
		if isEnding {
			failure.Message = tx.reason()
		}
	case isEnding:
		tx.finish(NotApplied, whyEnded)
		failure.Message, confirmed = tx.reason(), true
	case isRefusal && failure.Code == "tx_wrong_repo":
		tx.finish(NotApplied, whyElsewhere)
		failure.Message, confirmed = tx.reason(), true
	case isOver(tx.link):
		tx.lookAfter(failure)
	case isUnknown || isApplied && !effects.ReadsOnly() || isProtocol && !wasNotApplied && !effects.ReadsOnly():
		tx.state, tx.why = txBroken, whyUnreadable
		if !isRefusal && !isProtocol {
			tx.why = whyUnanswered
		}
		tx.publish(NotApplied)
	}
	tx.judge(failure)
	return confirmed
}

// Transact runs fn in a transaction, and commits when fn gives no error; else it rolls back
// and gives the error of fn. fn does not end the transaction itself.
//
//	_, err := client.Transact(ctx, "app", func(ctx context.Context, tx *shamir.Tx) error {
//		account, err := shamir.FetchTx[Account](ctx, tx, query.From("accounts").Where(query.Field("name").Eq("Ada")))
//		...
//	}, shamir.TxIsolation(query.Serializable), shamir.TxRepeats(5))
//
// With TxRepeats it runs fn again in a new transaction when this one has met a proven conflict
// with another one, see Error.Restart, and never otherwise. So what fn does beside the
// transaction may happen several times.
func (c *Client) Transact(ctx context.Context, db string, fn func(ctx context.Context, tx *Tx) error, options ...TxOption) (*Transaction, error) {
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

func (tx *Tx) restartResult(err error) (again bool, result error) {
	var failure *Error
	if !errors.As(err, &failure) {
		return false, err
	}
	tx.mu.Lock()
	// Any conflict that still counts allows it: the batches of a transaction can meet several.
	again = failure.restartTx == tx && tx.conflict != nil && failure.Restart
	tx.mu.Unlock()
	if failure.Restart && failure.restartTx == tx && !again {
		stale := *failure
		stale.Restart, stale.restartTx = false, nil
		if err == error(failure) {
			return false, &stale
		}
		return false, &withoutRestart{err, &stale}
	}
	return again, err
}

// withoutRestart is an error around a conflict that no longer allows a repetition. errors.Is
// sees all that was wrapped around it, and errors.As the conflict without Restart.
type withoutRestart struct {
	error
	failure *Error
}

func (e *withoutRestart) Unwrap() error { return e.error }

// As gives the copy of the conflict.
func (e *withoutRestart) As(target any) bool {
	failure, ok := target.(**Error)
	if ok {
		*failure = e.failure
	}
	return ok
}

func (c *Client) transact(ctx context.Context, db string, fn func(ctx context.Context, tx *Tx) error, settings txSettings) (done *Transaction, again bool, err error) {
	tx, err := c.begin(ctx, db, settings)
	if err != nil {
		return nil, false, err
	}
	// Also when fn panics. After a commit it does nothing.
	defer func() {
		_ = tx.Rollback(ctx)
	}()
	if err = fn(ctx, tx); err == nil {
		done, err = tx.Commit(ctx)
	}
	again, err = tx.restartResult(err)
	return done, again, err
}
