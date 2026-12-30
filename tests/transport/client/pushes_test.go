package client_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/shamir-db/shamir-db-go/internal/session/identity"
	"github.com/shamir-db/shamir-db-go/internal/transport/exchange"
	"github.com/shamir-db/shamir-db-go/internal/transport/keeper"
	"github.com/shamir-db/shamir-db-go/internal/transport/link"
	"github.com/shamir-db/shamir-db-go/tests/transport/peer"
)

// exchanged opens an exchange with a server that answers with the body of the request and
// then sends the pushes.
func exchanged(t *testing.T, pushes func(s *peer.Session) error) *exchange.Exchange {
	t.Helper()
	server := peer.NewServer(t)
	server.Handle = func(s *peer.Session, r peer.Request) error {
		if err := s.Reply(r.ID, r.Body); err != nil || string(r.Body) != "subscribe" {
			return err
		}
		return pushes(s)
	}
	l := peer.Listen(t, peer.Kinds["plain"])
	server.Serve(t, l)
	pins := identity.NewMemoryStore()
	if err := pins.Save(patient(t), l.Endpoint.Authority(), nil, server.Pin()); err != nil {
		t.Fatal(err)
	}
	x, err := exchange.New(exchange.Config{Ping: pingBody, Keeper: keeper.Config{
		Credentials: link.Key{Account: peer.Account, ID: peer.KeyID, Signer: server.Signer()},
		Link:        link.Config{Endpoint: l.Endpoint, Trust: link.Trust{Pins: pins}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = x.Close(patient(t)) })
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

// The server sends the first pushes right behind the reply that names the subscription.
func TestPushesBehindTheReply(t *testing.T) {
	const subscription, count = 5, 100
	x := exchanged(t, func(s *peer.Session) error {
		for i := range uint64(count) {
			if err := errors.Join(s.Push(subscription, i, []byte{byte(i)}), s.Push(subscription+1, i, []byte("other"))); err != nil {
				return err
			}
		}
		return nil
	})
	l := mustDo(t, x, "subscribe")
	// The reply to the next request comes behind them all, so they are there before
	// anybody has asked for them.
	mustDo(t, x, "another")
	queue, waits := x.Pushes().Take(l, subscription), patient(t)
	for i := range uint64(count) {
		push, err := queue.Next(waits)
		if err != nil || push.Sequence != i || push.Data[0] != byte(i) {
			t.Fatalf("push %d: got %+v, %v", i, push, err)
		}
	}
	ctx, cancel := context.WithTimeout(patient(t), 10*time.Millisecond)
	defer cancel()
	if push, err := queue.Next(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("one more push: %+v, %v", push, err)
	}

	x.Pushes().Drop(l, subscription+1)
	if push, err := x.Pushes().Take(l, subscription+1).Next(ctx); err == nil {
		t.Errorf("a push of a subscription that was given up: %+v", push)
	}
}

// What the server had sent before the connection broke is still read, and then the cause.
func TestPushesBeforeACut(t *testing.T) {
	x := exchanged(t, func(s *peer.Session) error {
		return errors.Join(s.Push(1, 0, []byte("last")), errCut)
	})
	l := mustDo(t, x, "subscribe")
	queue := x.Pushes().Take(l, 1)
	if push, err := queue.Next(patient(t)); err != nil || string(push.Data) != "last" {
		t.Errorf("the push before the end: %+v, %v", push, err)
	}
	if push, err := queue.Next(patient(t)); err == nil || !errors.Is(err, l.Err()) {
		t.Errorf("after the end: %+v, %v", push, err)
	}
}

// Pushes that nobody reads do not grow for ever, and whoever reads hears of the loss.
func TestPushesThatNobodyReads(t *testing.T) {
	const count = 1<<14 + 10
	x := exchanged(t, func(s *peer.Session) error {
		for i := range uint64(count) {
			if err := s.Push(1, i, nil); err != nil {
				return err
			}
		}
		return nil
	})
	l := mustDo(t, x, "subscribe")
	mustDo(t, x, "another")
	queue, waits := x.Pushes().Take(l, 1), patient(t)
	for read := 0; ; read++ {
		_, err := queue.Next(waits)
		if err == nil {
			continue
		}
		if !errors.Is(err, exchange.ErrOverflow) || read != 1<<14 {
			t.Errorf("after %d pushes: %v", read, err)
		}
		return
	}
}
