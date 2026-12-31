package client_test

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	shamir "github.com/shamir-db/shamir-db-go"
	"github.com/shamir-db/shamir-db-go/internal/ids"
	"github.com/shamir-db/shamir-db-go/internal/msgpack"
	"github.com/shamir-db/shamir-db-go/internal/session/frame"
	"github.com/shamir-db/shamir-db-go/internal/transport/exchange"
	"github.com/shamir-db/shamir-db-go/internal/transport/link"
	"github.com/shamir-db/shamir-db-go/query"
	"github.com/shamir-db/shamir-db-go/tests/transport/peer"
)

// pushing opens an exchange with a server that answers with the body of the request, and
// sends the pushes behind the answer to `subscribe`.
func pushing(t *testing.T, pushes func(s *peer.Session) error) *exchange.Exchange {
	t.Helper()
	x, _ := exchanged(t, func(s *peer.Session, r peer.Request) error {
		if err := s.Reply(r.ID, r.Body); err != nil || string(r.Body) != "subscribe" {
			return err
		}
		return pushes(s)
	}, exchange.Config{})
	return x
}

func mustDo(t *testing.T, x *exchange.Exchange, body string) *link.Link {
	t.Helper()
	l, err := x.Link(patient(t))
	if err == nil {
		_, err = x.Do(patient(t), l, []byte(body))
	}
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func mustSubscribe(t *testing.T, x *exchange.Exchange) (l *link.Link, settle func()) {
	t.Helper()
	l, err := x.Link(patient(t))
	if err == nil {
		_, settle, err = x.Subscribe(patient(t), l, []byte("subscribe"), nil)
	}
	if err != nil {
		t.Fatal(err)
	}
	return l, settle
}

// wantNothing wants a queue without a push. It waits only a moment: before it, the reply to
// a later request has come.
func wantNothing(t *testing.T, what string, queue *exchange.Queue) {
	t.Helper()
	ctx, cancel := context.WithTimeout(patient(t), 10*time.Millisecond)
	defer cancel()
	if push, err := queue.Next(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("%s: %+v, %v", what, push, err)
	}
}

// The server sends the first pushes right behind the reply that names the subscription.
func TestPushesBehindTheReply(t *testing.T) {
	const subscription, count = 5, 100
	x := pushing(t, func(s *peer.Session) error {
		for i := range uint64(count) {
			if err := errors.Join(s.Push(subscription, i, []byte{byte(i)}), s.Push(subscription+1, i, []byte("other"))); err != nil {
				return err
			}
		}
		return nil
	})
	l, settle := mustSubscribe(t, x)
	// The reply to the next request comes behind them all, so they are there before
	// anybody has asked for them.
	mustDo(t, x, "another")
	queue, waits := x.Pushes().Take(l, subscription), patient(t)
	settle()
	for i := range uint64(count) {
		push, err := queue.Next(waits)
		if err != nil || push.Sequence != i || push.Data[0] != byte(i) {
			t.Fatalf("push %d: got %+v, %v", i, push, err)
		}
	}
	wantNothing(t, "one more push", queue)
	wantNothing(t, "a subscription that nobody has taken", x.Pushes().Take(l, subscription+1))

	// The pushes of the taken one still come when others are not expected any more, and end
	// with it.
	_, settle = mustSubscribe(t, x)
	settle()
	if push, err := queue.Next(waits); err != nil || push.Sequence != 0 {
		t.Errorf("a later push: %+v, %v", push, err)
	}
	mustDo(t, x, "another")
	x.Pushes().Drop(l, subscription)
	if push, err := queue.Next(waits); !errors.Is(err, exchange.ErrDropped) {
		t.Errorf("a subscription that was given up: %+v, %v", push, err)
	}
	wantNothing(t, "its number once more", x.Pushes().Take(l, subscription))
}

// Whoever waits for a push hears that the subscription was given up.
func TestDropWakesTheReader(t *testing.T) {
	x := pushing(t, func(*peer.Session) error { return nil })
	l, settle := mustSubscribe(t, x)
	queue := x.Pushes().Take(l, 1)
	settle()
	heard := make(chan error, 1)
	go func() {
		_, err := queue.Next(context.Background())
		heard <- err
	}()
	wantWaiting(t, "exchange.(*Queue).Next", 1)
	x.Pushes().Drop(l, 1)
	if err := peer.Soon(t, "the end of the reader", heard); !errors.Is(err, exchange.ErrDropped) {
		t.Errorf("got %v", err)
	}
}

// A server that sends what nobody has asked for does not fill the memory.
func TestPushesThatNobodyExpects(t *testing.T) {
	x, _ := exchanged(t, func(s *peer.Session, r peer.Request) error {
		return errors.Join(s.Push(1, 0, []byte("unasked")), s.Reply(r.ID, r.Body))
	}, exchange.Config{})
	l := mustDo(t, x, "a request")
	wantNothing(t, "a push without a subscription", x.Pushes().Take(l, 1))
}

// What the server had sent before the connection broke is still read, and then the cause.
func TestPushesBeforeACut(t *testing.T) {
	x := pushing(t, func(s *peer.Session) error {
		return errors.Join(s.Push(1, 0, []byte("last")), errCut)
	})
	l, settle := mustSubscribe(t, x)
	queue := x.Pushes().Take(l, 1)
	settle()
	push, err := queue.Next(patient(t))
	if err != nil || string(push.Data) != "last" {
		t.Errorf("the push before the end: %+v, %v", push, err)
	}
	if push, err := queue.Next(patient(t)); err == nil || !errors.Is(err, l.Err()) {
		t.Errorf("after the end: %+v, %v", push, err)
	}
}

// Pushes that nobody reads do not grow for ever, all subscriptions of a connection together.
// The one that has the most of them loses them and says so; the others do not suffer.
func TestPushesThatNobodyReads(t *testing.T) {
	// 64 MiB wait at most, and each push costs a little more than its data.
	const size = 1 << 20
	for name, test := range map[string]struct {
		// sent and read are the pushes of the subscriptions 1 and 2.
		sent, read [2]int
		lost       [2]bool
	}{
		"one subscription":            {[2]int{70, 0}, [2]int{63, 0}, [2]bool{true, false}},
		"another beside a large one":  {[2]int{40, 39}, [2]int{0, 39}, [2]bool{true, false}},
		"another beside a full one":   {[2]int{70, 10}, [2]int{0, 10}, [2]bool{true, false}},
		"the later one is the larger": {[2]int{10, 70}, [2]int{10, 53}, [2]bool{false, true}},
	} {
		x := pushing(t, func(s *peer.Session) error {
			data := make([]byte, size)
			for i, count := range test.sent {
				for sequence := range uint64(count) {
					if err := s.Push(uint64(i+1), sequence, data); err != nil {
						return err
					}
				}
			}
			return nil
		})
		l, settle := mustSubscribe(t, x)
		mustDo(t, x, "another")
		queues := [2]*exchange.Queue{x.Pushes().Take(l, 1), x.Pushes().Take(l, 2)}
		settle()
		for i, queue := range queues {
			for number := range test.read[i] {
				if push, err := queue.Next(patient(t)); err != nil || push.Sequence != uint64(number) {
					t.Fatalf("%s: push %d of %d: %d, %v", name, number, i+1, push.Sequence, err)
				}
			}
			if test.lost[i] {
				if _, err := queue.Next(patient(t)); !errors.Is(err, exchange.ErrOverflow) {
					t.Errorf("%s: %d does not say what it has lost: %v", name, i+1, err)
				}
			} else {
				wantNothing(t, name, queue)
			}
		}
	}
}

// Nobody waits any more for the reply that grants a subscription. It is heard all the same,
// so that the subscription can be given up, and its pushes are thrown away.
func TestAGrantThatComesLate(t *testing.T) {
	reached, release := make(chan struct{}, 1), make(chan struct{})
	x, _ := exchanged(t, func(s *peer.Session, r peer.Request) error {
		if string(r.Body) == "subscribe" {
			reached <- struct{}{}
			peer.Held(release)
			return errors.Join(s.Reply(r.ID, []byte("granted 9")), s.Push(9, 0, []byte("late")))
		}
		return s.Reply(r.ID, r.Body)
	}, exchange.Config{})
	l, err := x.Link(patient(t))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(patient(t))
	given := make(chan string, 1)
	failed := make(chan error, 1)
	go func() {
		_, _, err := x.Subscribe(ctx, l, []byte("subscribe"), func(reply []byte, _ error) {
			// Another request may be sent here.
			_, err := x.Do(context.Background(), l, []byte("give up"))
			given <- string(reply) + ", " + errorText(err)
		})
		failed <- err
	}()
	peer.Soon(t, "the subscription at the server", reached)
	cancel()
	var request *link.RequestError
	if err := peer.Soon(t, "the error of the subscription", failed); !errors.Is(err, context.Canceled) || !errors.As(err, &request) || request.Outcome != link.Unknown {
		t.Errorf("a subscription that nobody waits for: %v", err)
	}
	close(release)
	if got := peer.Soon(t, "the late reply", given); got != "granted 9, no error" {
		t.Errorf("the late reply: %q", got)
	}
	wantNothing(t, "pushes that nobody has asked for", x.Pushes().Take(l, 9))
}

func errorText(err error) string {
	if err != nil {
		return err.Error()
	}
	return "no error"
}

// feed plays one subscription of a session, which has the number 9. The database notes what
// it was asked: "subscribe", "unsubscribe 9".
type feed struct {
	d *database
	// behind sends the pushes right behind the grant, later those behind the reply to the
	// next request that reads.
	behind, later func(p *stream) error
	stream        stream
}

const feedID = 9

func playFeed(d *database, behind, later func(p *stream) error) *feed {
	f := &feed{d: d, behind: behind, later: later}
	d.answer = f.answer
	return f
}

func (f *feed) answer(a *asked) error {
	number, members := a.operation()
	push := f.later
	var reply any
	switch number {
	case opSubscribe:
		f.d.note("subscribe")
		f.stream = stream{session: a.Session, id: feedID}
		push, reply = f.behind, grant(2, feedID)
	case opUnsubscribe:
		f.d.note(fmt.Sprintf("unsubscribe %d", member(members, 0)))
		push, reply = nil, batch(m(1, []any{}, 4, m(10, m(0, true, 1, feedID))))
	default:
		reply = batch(m(1, []any{}))
	}
	if err := a.reply(reply); err != nil || push == nil {
		return err
	}
	return push(&f.stream)
}

// grant is the answer to a subscription: with the member 2 its number, with 3 a fault.
func grant(member int, about any) any {
	return batch(m(1, []any{}, 4, m(9, m(0, true, 1, 1, member, about))))
}

// stream numbers the pushes of a subscription, which has the number id.
type stream struct {
	session  *peer.Session
	id, next uint64
}

func (p *stream) send(kind frame.PushKind, more ...any) error {
	push := m(append([]any{0, int(kind), 1, p.id, 2, p.next}, more...)...)
	p.next++
	return p.session.Send(uint64(3), push)
}

func (p *stream) event(data any) error {
	body, err := msgpack.Encode(data)
	if err != nil {
		return err
	}
	return p.send(frame.PushEvent, 3, body)
}

// changed is the change of a user: put with the fields, or removed without any.
func changed(version uint64, source uint64, fields ...any) any {
	change := []any{0, "users", 1, 0, 2, recordKey(someID)}
	if len(fields) == 0 {
		change[3] = 1
	} else {
		record := msgpack.Map{}
		for i := 0; i < len(fields); i += 2 {
			record = append(record, msgpack.Entry{Key: ids.FieldKey(fields[i].(uint64)), Value: fields[i+1]})
		}
		change = append(change, 3, record)
	}
	return m(0, m(append(change, 4, version, 5, source)...))
}

// failed is the end of a delivery, or of the whole subscription, for a fault.
func failed(fault int) any { return m(3, m(0, m(0, fault))) }

func mustWatch(t *testing.T, client *shamir.Client, op query.SubscribeOp) *shamir.Subscription {
	t.Helper()
	s, err := client.Subscribe(patient(t), "app", op)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func watchUsers() query.SubscribeOp { return query.Subscribe(query.Watch("users")) }

// readEvents describes the next events, at most so many, and gives the error that ends them.
func readEvents(ctx context.Context, s *shamir.Subscription, most int) (events []string, err error) {
	for event, err := range s.Events(ctx) {
		if err != nil {
			return events, err
		}
		switch event.Kind {
		case shamir.EventReady:
			_, known := s.Position()
			events = append(events, fmt.Sprintf("ready, position %v", known))
		case shamir.EventDelivery:
			if event.Err != nil {
				failure, ok := event.Err.(*shamir.Error)
				if !ok {
					events = append(events, "failed: unexpected event error")
				} else {
					events = append(events, "failed: "+string(failure.Code))
				}
			} else {
				var eventErr error = event.Err
				if eventErr != nil {
					events = append(events, "failed: non-nil healthy event error")
				} else {
					events = append(events, fmt.Sprintf("delivered %d", len(slices.Collect(event.Results.All()))))
				}
			}
		default:
			text := fmt.Sprintf("%v %s %d", event.Change.Kind, event.Change.Table, event.Version)
			for _, name := range slices.Sorted(maps.Keys(event.Change.Fields)) {
				text += fmt.Sprintf(" %s=%v", name, event.Change.Fields[name])
			}
			if event.Err != nil {
				failure, ok := event.Err.(*shamir.Error)
				if !ok {
					text += " unexpected event error"
				} else {
					text += " " + string(failure.Code)
				}
			} else {
				var eventErr error = event.Err
				if eventErr != nil {
					text += " non-nil healthy event error"
				}
			}
			if event.Change.ID.String() != someID {
				text += " of another record"
			}
			events = append(events, text)
		}
		if len(events) == most {
			break
		}
	}
	return events, nil
}

func wantEvents(t *testing.T, s *shamir.Subscription, want ...string) {
	t.Helper()
	got, err := readEvents(patient(t), s, len(want))
	if err != nil || !slices.Equal(got, want) {
		t.Errorf("the events are %q, %v, want %q", got, err, want)
	}
}

func TestEventsOfASubscription(t *testing.T) {
	d := newDatabase("name")
	playFeed(d, func(p *stream) error {
		// The first ones come with the grant. Another writer has a field that is new.
		city := d.id("city")
		healthy := d.id("name")
		return errors.Join(p.event(changed(0, 0, healthy, "Ada")), p.send(frame.PushReady),
			p.event(changed(41, 0, healthy, "Ada", city, "Paris")), p.event(changed(42, 0)), p.event(changed(42, 0, healthy, "Bo")))
	}, func(p *stream) error {
		// The server could not read this record.
		return p.event(m(0, m(0, "users", 1, 0, 2, recordKey(someID), 4, 43, 5, 0)))
	})
	client, _ := start(t, d)
	s := mustWatch(t, client, query.Subscribe(query.Watch("users").Where(query.Field("name").Ne("Kim"))).Initial())
	wantEvents(t, s, "put users 0 name=Ada", "ready, position false", "put users 41 city=Paris name=Ada", "delete users 42")
	// The loop was left at the first change of the last commit, with which FromVersion begins.
	if position, known := s.Position(); position != 42 || !known {
		t.Errorf("the position is %d, %v", position, known)
	}
	mustRead(t, client)
	wantEvents(t, s, "put users 42 name=Bo", "put users 43 decode_failed")
	for range 2 {
		if err := s.Close(patient(t)); err != nil {
			t.Error(err)
		}
	}
	if events, err := readEvents(patient(t), s, 1); events != nil || err != nil {
		t.Errorf("after Close: %q, %v", events, err)
	}
	wantSeen(t, d, "read main", "subscribe", "read main", "unsubscribe 9")
}

// mustRead sends a request whose reply comes behind the pushes before it, and lets the feed
// send the later ones.
func mustRead(t *testing.T, client *shamir.Client) {
	t.Helper()
	if _, err := client.Run(patient(t), "app", users("name")); err != nil {
		t.Fatal(err)
	}
}

func TestEventsOfKeys(t *testing.T) {
	d := newDatabase("name")
	incarnation := make([]any, 16)
	for i := range incarnation {
		incarnation[i] = uint64(i)
	}
	playFeed(d, func(p *stream) error {
		return p.event(m(1, m(0, "users", 1, 1, 2, recordKey(someID), 3, 41, 4, 1, 5, incarnation)))
	}, nil)
	client, _ := start(t, d)
	s := mustWatch(t, client, query.Subscribe(query.Watch("orders"), query.Watch("users")).DeliverKeys().Incarnations().FromVersion(40))
	if position, known := s.Position(); position != 40 || !known {
		t.Errorf("before the first event the position is %d, %v", position, known)
	}
	for event, err := range s.Events(patient(t)) {
		if err != nil {
			t.Fatal(err)
		}
		change := event.Change
		var eventErr error = event.Err
		if eventErr != nil || change.ID.String() != someID || change.Table != "users" || change.SourceOrdinal != 1 || change.Fields != nil || change.Incarnation[15] != 15 {
			t.Errorf("the event is %+v", event)
		}
		_, err = shamir.Decode[named](change)
		wantError(t, "a record that was not delivered", err, shamir.ErrDecode, shamir.Applied)
		if event.Version == 41 {
			break
		}
	}
}

// What a batch or a call gives for each change. When it fails once, the next one still comes.
func TestDeliveriesOfABatch(t *testing.T) {
	d := newDatabase("name")
	one := []any{[]any{uint64(0)}}
	playFeed(d, func(p *stream) error {
		read := m(2, m(0, 1, 1, m(0, m(1, []any{row(someID, uint64(1), "Ada")})), 2, one, 4, 5))
		// The server answers a transaction that was rolled back like a success.
		undone := m(2, m(0, 1, 1, m(), 2, []any{}, 4, 5, 5, m(0, 9, 1, 1, 2, m(0, faultUnique))))
		return errors.Join(p.event(read), p.event(undone), p.event(failed(faultInternal)), p.event(read),
			p.event(failed(faultUnknownTable)), p.send(frame.PushClosed))
	}, nil)
	client, _ := start(t, d)
	s := mustWatch(t, client, watchUsers().DeliverBatch(query.SubBatch(query.NewBatch().Add("all", users("name")))))
	events, err := readEvents(patient(t), s, 100)
	if want := []string{"delivered 1", "failed: unique_violation", "failed: internal", "delivered 1", "failed: unknown_table"}; !slices.Equal(events, want) {
		t.Errorf("the events are %q, want %q", events, want)
	}
	failure := wantError(t, "the end for the last reason", err, shamir.ErrUnknownTable, shamir.NotApplied)
	if !strings.Contains(failure.Message, "subscribe again without FromVersion") {
		t.Errorf("the advice can not help: %v", failure)
	}
	if _, known := s.Position(); known {
		t.Error("the results of a batch do not say of which version they are, and the position is known")
	}

	d = newDatabase()
	playFeed(d, func(p *stream) error {
		return p.event(m(2, m(0, 0, 1, m(0, m(1, []any{}, 4, 5)), 2, one, 4, 5)))
	}, nil)
	client, _ = start(t, d)
	for event, err := range mustWatch(t, client, watchUsers().DeliverCall(query.Call("count"))).Events(patient(t)) {
		if err != nil {
			t.Fatal(err)
		}
		var eventErr error = event.Err
		if eventErr != nil {
			t.Errorf("healthy delivery has event error: %v", eventErr)
		}
		count, err := shamir.Decode[int](event.Results.Get("call"))
		if err != nil || count != 5 {
			t.Errorf("the call gives %d, %v", count, err)
		}
		if event.Kind == shamir.EventDelivery {
			break
		}
	}
}

// A subscription never ends in silence, and says how to go on.
func TestTheEndOfASubscription(t *testing.T) {
	for name, test := range map[string]struct {
		end  func(p *stream) error
		code shamir.Code
		says string
		// left: the server has the subscription still.
		left bool
	}{
		"a gap":              {end: func(p *stream) error { return p.send(frame.PushGap, 4, 7) }, code: shamir.ErrJournalGap, says: "with Initial"},
		"a slow program":     {end: func(p *stream) error { return p.send(frame.PushSlowConsumer) }, code: shamir.ErrSlowReader, says: "FromVersion(41)"},
		"a dropped table":    {end: func(p *stream) error { return p.event(failed(faultUnknownTable)) }, code: shamir.ErrUnknownTable, says: "later changes"},
		"another repository": {end: func(p *stream) error { return p.event(failed(faultDictionary)) }, code: shamir.ErrDictionaryMismatch, says: "with Initial"},
		"no reason":          {end: func(p *stream) error { return p.send(frame.PushClosed) }, code: shamir.ErrSubscriptionEnded, says: "FromVersion(41)"},
		"a hole": {end: func(p *stream) error {
			p.next++
			return p.event(changed(43, 0))
		}, code: shamir.ErrProtocol, says: "number 2", left: true},
		"a lost connection": {end: func(*stream) error { return errCut }, code: shamir.ErrConnection, says: "FromVersion(41)"},
	} {
		t.Run(name, func(t *testing.T) {
			d := newDatabase("name")
			playFeed(d, func(p *stream) error { return errors.Join(p.event(changed(41, 0, uint64(1), "Ada")), test.end(p)) }, nil)
			client, _ := start(t, d)
			s := mustWatch(t, client, watchUsers())
			events, err := readEvents(patient(t), s, 100)
			if len(events) != 1 {
				t.Errorf("the events are %q", events)
			}
			for range 2 {
				failure := wantError(t, name, err, test.code, shamir.NotApplied)
				if !strings.Contains(failure.Message, test.says) || failure.Retryable {
					t.Errorf("the error does not say %q: %v", test.says, failure)
				}
				if isGap := test.code == shamir.ErrJournalGap; isGap != (failure.Gap != nil) || isGap && *failure.Gap.At != 7 {
					t.Errorf("the gap is %+v", failure.Gap)
				}
				// Another loop hears the same.
				_, err = readEvents(patient(t), s, 100)
			}
			// The version leads nowhere in a gap, and in another repository.
			_, known := s.Position()
			if isUseless := slices.Contains([]shamir.Code{shamir.ErrJournalGap, shamir.ErrUnknownTable, shamir.ErrDictionaryMismatch}, test.code); known == isUseless {
				t.Errorf("the position is known: %v", known)
			}
			if err := s.Close(patient(t)); err != nil {
				t.Error(err)
			}
			want := []string{"read main", "subscribe"}
			if test.left {
				want = append(want, "unsubscribe 9")
			}
			wantSeen(t, d, want...)
		})
	}
}

// A batch does not run for the records of Initial, and the version that it has given back last
// leads nowhere after some of the ends.
func TestTheEndOfADeliveredBatch(t *testing.T) {
	const goesOn = "FromVersion and the last version that the batch has given back"
	for name, test := range map[string]struct {
		end  func(p *stream) error
		code shamir.Code
		says []string
	}{
		"a gap": {func(p *stream) error { return p.send(frame.PushGap, 4, 7) }, shamir.ErrJournalGap,
			[]string{"Gap.VisibleThrough of Client.ChangesSince", "FromVersion and the version after it"}},
		"a dropped table": {func(p *stream) error {
			return errors.Join(p.event(failed(faultUnknownTable)), p.send(frame.PushClosed))
		}, shamir.ErrUnknownTable,
			[]string{"again without FromVersion"}},
		"another repository": {func(p *stream) error { return errors.Join(p.event(failed(faultDictionary)), p.send(frame.PushClosed)) }, shamir.ErrDictionaryMismatch,
			[]string{"again without FromVersion"}},
		"a slow program": {func(p *stream) error { return p.send(frame.PushSlowConsumer) }, shamir.ErrSlowReader,
			[]string{goesOn, "FromVersion(0) is the whole journal"}},
		"a lost connection": {func(*stream) error { return errCut }, shamir.ErrConnection,
			[]string{goesOn, "FromVersion(0) is the whole journal"}},
	} {
		d := newDatabase("name")
		playFeed(d, test.end, nil)
		client, _ := start(t, d)
		s := mustWatch(t, client, watchUsers().DeliverBatch(query.SubBatch(query.NewBatch().Add("all", users("name")))))
		_, err := readEvents(patient(t), s, 100)
		failure := wantError(t, name, err, test.code, shamir.NotApplied)
		for _, part := range test.says {
			if !strings.Contains(failure.Message, part) {
				t.Errorf("%s: the error does not say %q: %v", name, part, failure)
			}
		}
		if strings.Contains(failure.Message, goesOn) != (test.says[0] == goesOn) || strings.Contains(failure.Message, "again with Initial") {
			t.Errorf("%s: the advice can not help: %v", name, failure)
		}
	}
}

// The end of a context ends only the loop.
func TestALoopThatIsLeft(t *testing.T) {
	d := newDatabase("name")
	playFeed(d, func(p *stream) error { return p.event(changed(41, 0, uint64(1), "Ada")) },
		func(p *stream) error { return p.event(changed(42, 0, uint64(1), "Bo")) })
	client, _ := start(t, d)
	s := mustWatch(t, client, watchUsers())
	ctx, cancel := context.WithCancel(patient(t))
	defer cancel()
	var last error
	for _, err := range s.Events(ctx) {
		if last = err; err == nil {
			_, err = readEvents(patient(t), s, 1)
			wantError(t, "a loop inside of the first", err, shamir.ErrInvalid, shamir.NotApplied)
			cancel()
		}
	}
	wantError(t, "the end of the context", last, shamir.ErrCanceled, shamir.NotApplied)
	mustRead(t, client)
	wantEvents(t, s, "put users 42 name=Bo")
}

// Whoever waits for an event hears that this program has closed the subscription, which is no
// error, or the client, which is one.
func TestCloseWhileALoopWaits(t *testing.T) {
	for name, test := range map[string]struct {
		close func(client *shamir.Client, s *shamir.Subscription) error
		code  shamir.Code
	}{
		"the subscription": {func(_ *shamir.Client, s *shamir.Subscription) error { return s.Close(patient(t)) }, ""},
		"the client":       {func(client *shamir.Client, _ *shamir.Subscription) error { return client.Close(patient(t)) }, shamir.ErrClosed},
	} {
		t.Run(name, func(t *testing.T) {
			d := newDatabase("name")
			playFeed(d, func(p *stream) error { return p.event(changed(41, 0, uint64(1), "Ada")) }, nil)
			client, _ := start(t, d)
			s := mustWatch(t, client, watchUsers())
			read, ended := make(chan struct{}, 1), make(chan error, 1)
			go func() {
				var last error
				for _, err := range s.Events(context.Background()) {
					last = err
					read <- struct{}{}
				}
				ended <- last
			}()
			arrives(t, "the first event", read)
			if err := test.close(client, s); err != nil {
				t.Error(err)
			}
			err := arrives(t, "the end of the loop", ended)
			if test.code == "" {
				if err != nil {
					t.Error(err)
				}
				return
			}
			wantError(t, name, err, test.code, shamir.NotApplied)
			wantNoGoroutines(t)
		})
	}
}

// Nobody waits any more for the grant. The subscription is ended all the same, and what a
// batch of it may have done by then is not known.
func TestASubscriptionThatComesLate(t *testing.T) {
	for name, test := range map[string]struct {
		op      query.SubscribeOp
		outcome shamir.Outcome
	}{
		"records": {watchUsers(), shamir.NotApplied},
		"a batch": {watchUsers().DeliverBatch(query.SubBatch(inBatch["write"])), shamir.OutcomeUnknown},
	} {
		d := newDatabase("name")
		f := playFeed(d, nil, nil)
		reached, ended := make(chan struct{}, 1), make(chan struct{}, 1)
		var late *asked
		d.answer = func(a *asked) error {
			switch number, _ := a.operation(); number {
			case opSubscribe:
				late = a
				reached <- struct{}{}
				return nil
			case opFrom:
				return errors.Join(f.answer(late), f.answer(a))
			case opUnsubscribe:
				ended <- struct{}{}
			}
			return f.answer(a)
		}
		client, _ := start(t, d)
		ctx, cancel := context.WithCancel(patient(t))
		failed := make(chan error, 1)
		go func() {
			_, err := client.Subscribe(ctx, "app", test.op)
			failed <- err
		}()
		arrives(t, "the request for a subscription", reached)
		cancel()
		wantError(t, name, arrives(t, "the end of the call", failed), shamir.ErrCanceled, test.outcome)
		mustRead(t, client)
		arrives(t, "the end of the subscription", ended)
	}
}

func TestSubscriptionsThatAreNotGranted(t *testing.T) {
	d := newDatabase("name")
	// The connection has as many as the server allows.
	d.answer = func(a *asked) error { return a.reply(grant(3, m(0, faultUnsupported))) }
	client, _ := start(t, d)
	_, err := client.Subscribe(patient(t), "app", watchUsers())
	wantError(t, "one subscription too many", err, "unsupported_operation", shamir.NotApplied)
	d.swap(func(a *asked) error { return a.reply(refusal(faultUnknownTable)) })
	_, err = client.Subscribe(patient(t), "app", watchUsers())
	wantError(t, "a table that is not there", err, shamir.ErrUnknownTable, shamir.NotApplied)
	_, err = client.Subscribe(patient(t), "app", query.Subscribe())
	wantError(t, "no table", err, shamir.ErrInvalid, shamir.NotApplied)
}

// A program that does not read hears of it, behind the events that there was room for.
func TestASlowReader(t *testing.T) {
	const size, count, kept = 1 << 20, 70, 63
	d := newDatabase("name")
	playFeed(d, func(p *stream) error {
		large := make([]byte, size)
		for version := range uint64(count) {
			if err := p.event(changed(version+1, 0, uint64(1), large)); err != nil {
				return err
			}
		}
		return nil
	}, nil)
	client, _ := start(t, d)
	s := mustWatch(t, client, watchUsers())
	// Its reply comes behind them all.
	mustRead(t, client)
	read := 0
	var last error
	for event, err := range s.Events(patient(t)) {
		if last = err; err == nil {
			read++
			if event.Version != uint64(read) {
				t.Fatalf("the event %d has the version %d", read, event.Version)
			}
		}
	}
	failure := wantError(t, "events that nobody has read", last, shamir.ErrSlowReader, shamir.NotApplied)
	if read != kept || !strings.Contains(failure.Message, fmt.Sprintf("FromVersion(%d)", kept)) {
		t.Errorf("read %d events: %v", read, failure)
	}
	if err := s.Close(patient(t)); err != nil {
		t.Error(err)
	}
	wantSeen(t, d, "read main", "subscribe", "unsubscribe 9")
}

// The name of a new field can not be read for the time of one loop, so the event waits for the
// next one.
func TestAnEventWithoutItsNames(t *testing.T) {
	d := newDatabase("name")
	reached, release := make(chan struct{}, 1), make(chan struct{})
	readings := 0
	d.before = func(*asked, string) error {
		if readings++; readings == 2 {
			reached <- struct{}{}
			peer.Held(release)
		}
		return nil
	}
	playFeed(d, func(p *stream) error { return p.event(changed(41, 0, d.id("city"), "Paris")) }, nil)
	client, _ := start(t, d)
	s := mustWatch(t, client, watchUsers())
	ctx, cancel := context.WithCancel(patient(t))
	defer cancel()
	ended := make(chan error, 1)
	go func() {
		_, err := readEvents(ctx, s, 1)
		ended <- err
	}()
	peer.Soon(t, "the question for the name", reached)
	cancel()
	wantError(t, "a loop without the names", peer.Soon(t, "the end of the loop", ended), shamir.ErrCanceled, shamir.NotApplied)
	if _, known := s.Position(); known {
		t.Error("the event counts as handled, and nobody has got it")
	}
	close(release)
	wantEvents(t, s, "put users 41 city=Paris")
}

// An event that can not be read ends the subscription, and is not tried again and again.
func TestAnEventThatCanNotBeRead(t *testing.T) {
	d := newDatabase("name")
	playFeed(d, func(p *stream) error {
		return errors.Join(p.event(changed(41, 0, uint64(1), "Ada")), p.send(frame.PushEvent, 3, []byte{0xc1}), p.event(changed(42, 0)))
	}, nil)
	client, _ := start(t, d)
	s := mustWatch(t, client, watchUsers())
	for i := range 2 {
		events, err := readEvents(patient(t), s, 100)
		failure := wantError(t, "an event of rubbish", err, shamir.ErrProtocol, shamir.NotApplied)
		if len(events) != 1-i || !strings.Contains(failure.Message, "the subscription is over") || !strings.Contains(failure.Message, "FromVersion(41)") {
			t.Errorf("after %q: %v", events, failure)
		}
	}
	if err := s.Close(patient(t)); err != nil {
		t.Error(err)
	}
	wantSeen(t, d, "read main", "subscribe", "unsubscribe 9")
}

// What a program is told when the records that are there already were too many for it.
func TestInitialThatIsTooLarge(t *testing.T) {
	d := newDatabase("name")
	playFeed(d, func(p *stream) error {
		return errors.Join(p.event(changed(0, 0, uint64(1), "Ada")), p.send(frame.PushSlowConsumer))
	}, nil)
	client, _ := start(t, d)
	_, err := readEvents(patient(t), mustWatch(t, client, watchUsers().Initial()), 100)
	failure := wantError(t, "a table that is too large", err, shamir.ErrSlowReader, shamir.NotApplied)
	if !strings.Contains(failure.Message, "read the table with a Cursor") || strings.Contains(failure.Message, "again with Initial") {
		t.Errorf("the advice can not help: %v", failure)
	}
}

// Nobody reads a subscription any more that has ended for an event of rubbish. What the server
// still sends for it takes no room from the others.
func TestASubscriptionThatHasFailedTakesNoRoom(t *testing.T) {
	// Both together are more than there is room for.
	const size, count = 1 << 20, 40
	d := newDatabase("name")
	var streams []*stream
	d.answer = func(a *asked) error {
		switch number, members := a.operation(); number {
		case opSubscribe:
			p := &stream{session: a.Session, id: feedID + uint64(len(streams))}
			streams = append(streams, p)
			err := a.reply(grant(2, p.id))
			if p.id == feedID {
				err = errors.Join(err, p.send(frame.PushEvent, 3, []byte{0xc1}))
			}
			return err
		case opUnsubscribe:
			d.note(fmt.Sprintf("unsubscribe %d", member(members, 0)))
			return a.reply(batch(m(1, []any{}, 4, m(10, m(0, true, 1, member(members, 0))))))
		}
		large := make([]byte, size)
		for _, p := range []*stream{streams[1], streams[0]} {
			for version := range uint64(count) {
				if err := p.event(changed(version+1, 0, uint64(1), large)); err != nil {
					return err
				}
			}
		}
		return a.reply(batch(m(1, []any{})))
	}
	client, _ := start(t, d)
	broken := mustWatch(t, client, watchUsers())
	_, err := readEvents(patient(t), broken, 1)
	wantError(t, "an event of rubbish", err, shamir.ErrProtocol, shamir.NotApplied)
	other := mustWatch(t, client, watchUsers())
	// Its reply comes behind them all.
	mustRead(t, client)
	read := 0
	for _, err := range other.Events(patient(t)) {
		if err != nil {
			t.Fatalf("after %d events: %v", read, err)
		}
		if read++; read == count {
			break
		}
	}
	// The server has it still.
	if err := broken.Close(patient(t)); err != nil {
		t.Error(err)
	}
	wantLast(t, d, "unsubscribe 9")
}

// The last event has a new field, and before its name is known the server is started again: its
// dictionary is another one then. Only the connection is lost, and the position stays.
func TestAnEventBeforeARestart(t *testing.T) {
	d := newDatabase("name")
	f := playFeed(d, func(p *stream) error { return p.event(changed(41, 0, uint64(1), "Ada")) }, nil)
	d.swap(func(a *asked) error {
		if number, _ := a.operation(); number != opFrom {
			return f.answer(a)
		}
		err := f.stream.event(changed(42, 0, d.id("city"), "Paris"))
		d.replace("main", "name", "city")
		return errors.Join(err, errCut)
	})
	client, _ := start(t, d)
	s := mustWatch(t, client, watchUsers())
	_, err := client.Run(patient(t), "app", users("name"))
	wantError(t, "a read that the end of the server cuts off", err, shamir.ErrConnection, shamir.NotApplied)
	d.swap(f.answer)
	events, err := readEvents(patient(t), s, 100)
	if want := []string{"put users 41 name=Ada"}; !slices.Equal(events, want) {
		t.Errorf("the events are %q, want %q", events, want)
	}
	failure := wantError(t, "the end of the subscription", err, shamir.ErrConnection, shamir.NotApplied)
	if position, known := s.Position(); position != 41 || !known || !strings.Contains(failure.Message, "FromVersion(41)") {
		t.Errorf("the position is %d, %v: %v", position, known, failure)
	}
	// The next one goes on in the same repository.
	wantEvents(t, mustWatch(t, client, watchUsers().FromVersion(41)), "put users 41 name=Ada")
}

// A server that was started again has the same repository and another dictionary of it, so a
// journal goes on.
func TestAJournalAfterARestart(t *testing.T) {
	d := newDatabase("name")
	playJournal(d, map[uint64]any{0: m(0, 0, 1, []any{commitOf(5)}, 3, 5), 5: m(0, 5, 1, []any{commitOf(7)}, 3, 7)})
	client, _ := start(t, d)
	journal := client.ChangesSince("app", 0)
	var versions []uint64
	for commit, err := range journal.Commits(patient(t)) {
		if err != nil {
			t.Fatal(err)
		}
		if versions = append(versions, commit.Version); commit.Version == 5 {
			d.replace("main", "name")
		}
	}
	if want := []uint64{5, 7}; !slices.Equal(versions, want) {
		t.Errorf("the versions are %d, want %d", versions, want)
	}
}

// The versions of a repository begin anew when it is made again. The journal says so where it can
// know: they have not come as far as the last commit that it has read.
func TestAJournalOfAnotherRepository(t *testing.T) {
	d := newDatabase("name")
	playJournal(d, map[uint64]any{0: m(0, 0, 1, []any{commitOf(5)}, 3, 5), 5: m(0, 5, 1, []any{}, 3, 2)})
	client, _ := start(t, d)
	journal := client.ChangesSince("app", 0)
	for range 2 {
		var last error
		for _, last = range journal.Commits(patient(t)) {
		}
		failure := wantError(t, "a repository that ends before the position", last, shamir.ErrRepositoryReplaced, shamir.NotApplied)
		if !strings.Contains(failure.Message, "version 5") || !strings.Contains(failure.Message, "ends at 2") {
			t.Errorf("the error does not say why: %v", failure)
		}
		if position := journal.Position(); position != 5 {
			t.Errorf("the position is %d", position)
		}
	}
	// A version that the program has brought along may be one that new readers do not see yet.
	for _, err := range client.ChangesSince("app", 5).Commits(patient(t)) {
		t.Errorf("a version that nobody has read: %v", err)
	}
}

// A gap that the server tells without the version from which a program goes on: it knows that
// a moment later.
func TestAGapWithoutAVersion(t *testing.T) {
	d := newDatabase("name")
	requests := 0
	d.answer = func(a *asked) error {
		page := []any{0, 2, 1, []any{}, 2, 3}
		if requests++; requests > 1 {
			page = append(page, 3, 40)
		}
		return a.reply(batch(m(1, []any{m(4, m(page...))})))
	}
	client, _ := start(t, d)
	for _, err := range client.ChangesSince("app", 2).Commits(patient(t)) {
		failure := wantError(t, "a gap", err, shamir.ErrJournalGap, shamir.NotApplied)
		if gap := failure.Gap; gap == nil || gap.VisibleThrough == nil || *gap.VisibleThrough != 40 {
			t.Errorf("the gap is %+v", gap)
		}
	}
}
