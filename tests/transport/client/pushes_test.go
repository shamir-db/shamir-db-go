package client_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/shamir-db/shamir-db-go/internal/transport/exchange"
	"github.com/shamir-db/shamir-db-go/internal/transport/link"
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
	wantNothing(t, "a subscription that was given up", queue)
	wantNothing(t, "its number once more", x.Pushes().Take(l, subscription))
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

// Pushes that nobody reads do not grow for ever, all subscriptions of a connection together,
// and whoever reads hears of the loss.
func TestPushesThatNobodyReads(t *testing.T) {
	// 64 MiB wait at most, and each push costs a little more than its data.
	const size, each, kept = 1 << 20, 40, 63
	x := pushing(t, func(s *peer.Session) error {
		data := make([]byte, size)
		for _, subscription := range []uint64{1, 2} {
			for i := range uint64(each) {
				if err := s.Push(subscription, i, data); err != nil {
					return err
				}
			}
		}
		return nil
	})
	l, settle := mustSubscribe(t, x)
	mustDo(t, x, "another")
	first, second, waits := x.Pushes().Take(l, 1), x.Pushes().Take(l, 2), patient(t)
	settle()
	read := func(queue *exchange.Queue, most int) (count int, err error) {
		for ; count < most; count++ {
			if _, err := queue.Next(waits); err != nil {
				return count, err
			}
		}
		return count, nil
	}
	if count, err := read(second, each); count != kept-each || !errors.Is(err, exchange.ErrOverflow) {
		t.Errorf("the second one lost its pushes after %d: %v", count, err)
	}
	if count, err := read(first, each); count != each || err != nil {
		t.Errorf("the first one has %d pushes: %v", count, err)
	}
}

// Nobody waits any more for the reply that grants a subscription. It is heard all the same,
// so that the subscription can be given up, and its pushes are thrown away.
func TestAGrantThatComesLate(t *testing.T) {
	reached, release := make(chan struct{}, 1), make(chan struct{})
	x, _ := exchanged(t, func(s *peer.Session, r peer.Request) error {
		if string(r.Body) == "subscribe" {
			reached <- struct{}{}
			<-release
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
		_, _, err := x.Subscribe(ctx, l, []byte("subscribe"), func(reply []byte) {
			// Another request may be sent here.
			_, err := x.Do(context.Background(), l, []byte("give up"))
			given <- string(reply) + ", " + errorText(err)
		})
		failed <- err
	}()
	<-reached
	cancel()
	var request *link.RequestError
	if err := <-failed; !errors.Is(err, context.Canceled) || !errors.As(err, &request) || request.Outcome != link.Unknown {
		t.Errorf("a subscription that nobody waits for: %v", err)
	}
	close(release)
	if got := <-given; got != "granted 9, no error" {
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
