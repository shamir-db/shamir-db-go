package shamir

import (
	"context"
	"errors"
	"fmt"
	"iter"
	"sync"
	"sync/atomic"

	"github.com/shamir-db/shamir-db-go/internal/ids/naming"
	"github.com/shamir-db/shamir-db-go/internal/ids/outcome"
	"github.com/shamir-db/shamir-db-go/internal/named"
	"github.com/shamir-db/shamir-db-go/internal/session/frame"
	"github.com/shamir-db/shamir-db-go/internal/transport/exchange"
	"github.com/shamir-db/shamir-db-go/internal/transport/link"
	"github.com/shamir-db/shamir-db-go/query"
	"github.com/shamir-db/shamir-db-go/value"
)

// EventKind says what an Event is.
type EventKind uint8

const (
	// EventChange: a record was written or removed, or was there before, see Event.Change.
	EventChange EventKind = iota
	// EventReady: the records that were there before are through. It comes once, and only after
	// query.SubscribeOp.Initial.
	EventReady
	// EventDelivery: the batch or the call of the subscription has run for a change, see
	// Event.Results.
	EventDelivery
)

// Event is what a subscription gives.
type Event struct {
	Kind   EventKind
	Change Change
	// Version is that of the commit. It is 0 for a record that was there before the
	// subscription, and for EventDelivery: the batch can give back
	// query.Event(query.EventCommitVersion).
	Version uint64
	// Results are those of the batch. The one result of a call has the alias `call`.
	Results *Results
	// Err: this event is not what it should be, and the subscription goes on. Its batch has
	// failed, or the server could not read the record, whose ID is in Change.
	Err *Error
}

// Subscription gives the changes of tables while they happen.
//
// It lives on one connection and is never made anew by itself: whatever ends it is an error
// that says so, because changes may be missing after it. A program goes on with another
// subscription, from Position or with all records again.
type Subscription struct {
	client *Client
	db     string
	id     uint64
	sent   sent
	pushes *naming.Pushes
	queue  *exchange.Queue
	// keys: only the keys of the records are delivered.
	keys bool

	// reading: a loop is at work. The next ones are for it.
	reading atomic.Bool
	// sequence is the number of the next push, pending a push that no loop was told yet.
	sequence uint64
	pending  *frame.Push
	// failure is that of the last event, when it was one of a batch.
	failure *Error

	mu sync.Mutex
	// closed: by this program. over: the server has nothing to end any more.
	closed, over bool
	// end is why there are no more events.
	end error
	// position is what FromVersion takes, if it is known.
	position uint64
	known    bool
}

// errLeft ends a loop without an error: this program has closed the subscription.
var errLeft = errors.New("the subscription was closed")

// Subscribe watches tables of one repository:
//
//	users, err := client.Subscribe(ctx, "app", query.Subscribe(query.Watch("users")).Initial())
//	if err != nil {
//		return err
//	}
//	defer users.Close(ctx)
//	for event, err := range users.Events(ctx) {
//		if err != nil {
//			return err
//		}
//		switch {
//		case event.Err != nil:
//			log.Print(event.Err)
//		case event.Kind == shamir.EventChange:
//			fmt.Println(event.Change.Kind, event.Change.ID, event.Change.Fields)
//		}
//	}
//
// It begins with the next commit, or before it: Initial gives the records that are there, and
// FromVersion the changes from a version on. ctx is only for the request; the subscription
// lasts until Close. A connection has 256 of them at most, and what waits to be read counts
// together, 64 MiB.
//
// The fields of its filters have to exist already, or the user has the right to register them.
func (c *Client) Subscribe(ctx context.Context, db string, op query.SubscribeOp) (*Subscription, error) {
	lowered, err := lower(query.ExecuteRequest(db, query.NewBatch().Add(alone, op)))
	if err != nil {
		return nil, err
	}
	// Until then the pushes are kept that come before the reply is read.
	settle := func() {}
	defer func() { settle() }()
	got, err := c.runBy(ctx, lowered, naming.Values, func(ctx context.Context, s sent, body []byte) ([]byte, error) {
		// After another try.
		settle()
		reply, settled, err := c.exchange.Subscribe(ctx, s.link, body, func(reply []byte) {
			// Nobody waits for the subscription any more.
			if opened, err := c.name(context.Background(), reply, s, naming.Values); err == nil {
				for _, id := range opened.Granted {
					_ = (&Subscription{client: c, db: db, id: id, sent: s}).unsubscribe(context.Background())
				}
			}
		})
		if err == nil {
			settle = settled
		}
		return reply, err
	})
	deliver := lowered.Get("batch", "queries", alone, "deliver")
	if err != nil {
		if _, runs := deliver.(value.Object); runs {
			// Its batch may have run for the first changes already.
			return nil, err
		}
		return nil, storesNothing(err)
	}
	if len(got.reply.Granted) != 1 {
		return nil, refusedGrant(lowered, got)
	}
	s := &Subscription{client: c, db: db, id: got.reply.Granted[0], sent: got.sent, pushes: got.plan.Pushes(lowered), keys: deliver == any("keys")}
	s.queue = c.exchange.Pushes().Take(got.link, s.id)
	if from := lowered.Get("batch", "queries", alone, "from_version"); from != nil {
		s.position, s.known = unsigned(from), true
	}
	return s, nil
}

// refusedGrant is the error of a subscription that the server did not begin, although it has
// carried out the batch.
func refusedGrant(request *named.Request, got answer) error {
	e := &Error{Code: ErrProtocol, Message: "the server has granted no subscription", Outcome: NotApplied}
	if result := replyOf(got.reply, request, got.scope).Results.Get(alone); result != nil {
		grant, _ := result.Value.(map[string]any)
		if fault, isRefused := grant["error"].(map[string]any); isRefused {
			e.Code = Code(text(fault["code"]))
			e.Message = "the server has refused the subscription: mostly the connection has as many as the server allows"
			e.Fault = &Fault{Code: e.Code}
		}
	}
	return e
}

// Position is the version to go on from in a new subscription, for
// query.SubscribeOp.FromVersion: that of the last change after which the loop asked for the
// next one. FromVersion begins with this version, because one commit may have several changes,
// and some of them may come again.
//
// It is not known, and Position gives false, as long as there was no change after the
// records of Initial or the begin of the subscription, and when a batch or a call is
// delivered. Then begin anew with Initial. FromVersion gives a position from the start. After
// ErrJournalGap and ErrDictionaryMismatch it is of no use, and Initial is right too.
func (s *Subscription) Position() (version uint64, known bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.position, s.known
}

// Events gives the events in their order and waits for the next one, until ctx ends or the
// subscription does. The loop may be left and another one go on after the last event: only
// Close ends the subscription. After Close the loop ends without an error.
//
// Every error ends the loop. With ErrCanceled, the end of ctx, the subscription goes on, and
// so it does when the names of a new field could not be read; the event comes again then. After
// any other the subscription is over, and later changes are missing:
//
//	ErrConnection         the connection is lost
//	ErrSlowReader         the events were not read fast enough
//	ErrJournalGap         the journal does not go back so far, see Error.Gap
//	ErrUnknownTable       a table or the repository was dropped or renamed; its last changes
//	                      may be missing too
//	ErrDictionaryMismatch the repository was replaced by another one
//	ErrSubscriptionEnded  the server gives no reason, its log has it
func (s *Subscription) Events(ctx context.Context) iter.Seq2[Event, error] {
	return func(yield func(Event, error) bool) {
		if !s.reading.CompareAndSwap(false, true) {
			yield(Event{}, invalid("another loop reads this subscription", nil))
			return
		}
		defer s.reading.Store(false)
		for {
			event, err := s.next(ctx)
			if errors.Is(err, errLeft) {
				return
			}
			if err != nil {
				yield(Event{}, err)
				return
			}
			if !yield(event, nil) {
				return
			}
			s.passed(event)
		}
	}
}

// passed notes that a loop has finished with an event.
func (s *Subscription) passed(event Event) {
	if event.Kind != EventChange || event.Version == 0 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.position, s.known = event.Version, true
}

func (s *Subscription) next(ctx context.Context) (Event, error) {
	s.mu.Lock()
	closed, end := s.closed, s.end
	s.mu.Unlock()
	switch {
	case closed:
		return Event{}, errLeft
	case end != nil:
		return Event{}, end
	case ctx.Err() != nil:
		return Event{}, failed(ctx.Err(), outcome.Effects{}, NotApplied)
	}
	if s.pending == nil {
		push, err := s.queue.Next(ctx)
		if err != nil {
			return Event{}, s.interrupted(ctx, err)
		}
		if push.Sequence != s.sequence {
			return Event{}, s.finish(false, &Error{Code: ErrProtocol, Message: fmt.Sprintf("the server has sent the event number %d of the subscription "+
				"in the place of number %d", push.Sequence, s.sequence)})
		}
		s.sequence++
		s.pending = &push
	}
	event, err := s.read(ctx, *s.pending)
	if err == nil {
		s.pending = nil
	}
	return event, err
}

// interrupted is why the queue has no next push.
func (s *Subscription) interrupted(ctx context.Context, err error) error {
	s.mu.Lock()
	closed := s.closed
	s.mu.Unlock()
	switch {
	case closed:
		return errLeft
	case ctx.Err() != nil && errors.Is(err, ctx.Err()):
		return failed(err, outcome.Effects{}, NotApplied)
	case errors.Is(err, exchange.ErrOverflow):
		return s.finish(false, &Error{Code: ErrSlowReader, Message: "the events were not read fast enough, and there is no more room for them", Err: err})
	}
	lost := failed(err, outcome.Effects{}, NotApplied)
	lost.Retryable = false
	if errors.Is(err, link.ErrClosed) && !s.client.isClosed() {
		lost.Code, lost.Message = ErrConnection, "the connection was given up, because the server did not answer"
	}
	return s.finish(true, lost)
}

// finish keeps why the subscription is over. byServer: there is nothing to end on the server.
func (s *Subscription) finish(byServer bool, why *Error) error {
	why.Outcome = NotApplied
	position, known := s.Position()
	const over = "; the subscription is over, and later changes are missing"
	switch why.Code {
	case ErrClosed:
	case ErrUnknownTable:
		why.Message += over + ", maybe the last ones before the end of the table too"
	case ErrJournalGap, ErrDictionaryMismatch:
		// The position leads into the gap, or belongs to another repository.
		known = false
		fallthrough
	default:
		again := "Initial"
		if known {
			again = fmt.Sprintf("FromVersion(%d)", position)
		}
		why.Message += over + ": subscribe again with " + again
	}
	s.mu.Lock()
	s.end, s.over = why, byServer
	s.mu.Unlock()
	if byServer {
		s.client.exchange.Pushes().Drop(s.sent.link, s.id)
	}
	return why
}

// read makes an event of a push, or the end of the subscription. After any other error the
// push is read again.
func (s *Subscription) read(ctx context.Context, push frame.Push) (Event, error) {
	before := s.failure
	s.failure = nil
	switch push.Kind {
	case frame.PushEvent:
		return s.event(ctx, push.Data)
	case frame.PushReady:
		return Event{Kind: EventReady}, nil
	case frame.PushGap:
		gap := &Gap{}
		if push.HasGapAt {
			gap.At = &push.GapAt
		}
		return Event{}, s.finish(true, &Error{Code: ErrJournalGap, Message: "the journal does not have all changes that belong here", Gap: gap})
	case frame.PushSlowConsumer:
		return Event{}, s.finish(true, &Error{Code: ErrSlowReader, Message: "the server could not send the events, because this program reads too slowly"})
	}
	if before != nil {
		// The last event was the reason.
		why := *before
		return Event{}, s.finish(true, &why)
	}
	return Event{}, s.finish(true, &Error{Code: ErrSubscriptionEnded, Message: "the server has ended the subscription without a reason, its log may have it"})
}

// event names the data of a push.
func (s *Subscription) event(ctx context.Context, data []byte) (Event, error) {
	unreadable := func(err error) (Event, error) {
		return Event{}, &Error{Code: ErrProtocol, Message: "an event of the subscription can not be read: " + err.Error(), Outcome: NotApplied, Err: err}
	}
	push, err := s.pushes.Open(data)
	if err != nil {
		return unreadable(err)
	}
	got, err := push.Named(s.sent.scope, false)
	var unnamed *naming.Unnamed
	if errors.As(err, &unnamed) {
		// Another writer has registered a field since.
		learned := s.client.names.Read(ctx, s.sent.scope, unnamed.IDs)
		got, err = push.Named(s.sent.scope, true)
		if errors.As(err, &unnamed) && learned != nil {
			return Event{}, failed(learned, outcome.Effects{}, NotApplied)
		}
	}
	if err != nil {
		return unreadable(err)
	}
	switch {
	case got.Change != nil:
		return s.change(got.Change), nil
	case got.Reply != nil && got.Reply.Refusal == nil:
		results := reading{scope: s.sent.scope, unread: got.Reply.Passed}.batch(got.Reply.Members["response"], s.pushes.Operations())
		return Event{Kind: EventDelivery, Results: results}, nil
	case got.Reply != nil:
		return Event{Kind: EventDelivery, Err: unrepeated(got.Reply.Refusal)}, nil
	}
	failure := unrepeated(got.Refusal)
	if s.pushes.Operations() == nil {
		// Only the end of a subscription to changes has a fault.
		return Event{}, s.finish(true, failure)
	}
	s.failure = failure
	return Event{Kind: EventDelivery, Err: failure}, nil
}

// unrepeated is the error of a batch that the server runs for each change: nobody runs it
// again.
func unrepeated(refusal *naming.Refusal) *Error {
	failure := refusalOf(refusal)
	failure.Retryable = false
	return failure
}

func (s *Subscription) change(got *naming.Change) Event {
	event := Event{Version: got.Version, Change: Change{Table: got.Table}}
	if got.Deleted {
		event.Change.Kind = ChangeDelete
	}
	event.Change.put(got.Key, got.Value)
	copy(event.Change.Incarnation[:], got.Incarnation)
	if !got.Told && !got.Deleted && !s.keys {
		event.Err = &Error{Code: ErrDecode, Message: fmt.Sprintf("the server could not read the changed record %s of the table %q", event.Change.ID, got.Table), Outcome: Applied}
	}
	return event
}

// Close ends the subscription. A loop at work ends without an error. Closing twice, or after
// the subscription has ended, does nothing. An error says that the server did not confirm the
// end; its events are thrown away all the same.
func (s *Subscription) Close(ctx context.Context) error {
	s.mu.Lock()
	s.closed = true
	over := s.over
	s.mu.Unlock()
	s.client.exchange.Pushes().Drop(s.sent.link, s.id)
	if over {
		return nil
	}
	ctx, cancel := forEnding(ctx)
	defer cancel()
	return s.unsubscribe(ctx)
}

func (s *Subscription) unsubscribe(ctx context.Context) error {
	lowered, err := lower(query.ExecuteRequest(s.db, query.NewBatch().Add(alone, query.Unsubscribe(s.id))))
	if err != nil || isOver(s.sent.link) {
		return err
	}
	// It ends with its connection too.
	if err = s.client.undo(ctx, s.sent.link, lowered, nil); err != nil && !isOver(s.sent.link) {
		return storesNothing(err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.over = true
	return nil
}
