package data_test

import (
	"context"
	"errors"
	"fmt"
	"log"
	"maps"
	"os"
	"slices"
	"sync"
	"testing"
	"time"

	shamir "github.com/shamir-db/shamir-db-go"
	"github.com/shamir-db/shamir-db-go/docs/examples/internal/guide"
	"github.com/shamir-db/shamir-db-go/query"
	"github.com/shamir-db/shamir-db-go/value"
)

func Example_journal() {
	guide.Run(func(ctx context.Context, client *shamir.Client, db string) error {
		isFirst := query.Field("text").Eq("first")
		for _, op := range []query.Operation{
			query.Insert("notes", map[string]any{"text": "first"}),
			query.Insert("notes", map[string]any{"text": "second"}),
			query.Delete("notes", isFirst),
		} {
			if _, err := client.Run(ctx, db, op); err != nil {
				return err
			}
		}

		var stored uint64 // the version that the program has come to; 0 is the beginning
		journal := client.ChangesSince(db, stored)
		for seen := 0; seen < 3; time.Sleep(100 * time.Millisecond) {
			for commit, err := range journal.Commits(ctx) {
				if err != nil {
					return err
				}
				for _, change := range commit.Changes {
					if change.Table != "notes" {
						continue
					}
					seen++
					if change.Kind == shamir.ChangeDelete {
						fmt.Println("a note is gone")
					} else {
						fmt.Println("a note is there:", change.Fields["text"])
					}
				}
				stored = commit.Version
			}
		}
		fmt.Println("the next start goes on from the same place:", stored == journal.Position())
		return nil
	})
	// Output:
	// a note is there: first
	// a note is there: second
	// a note is gone
	// the next start goes on from the same place: true
}

func Example_subscribe() {
	guide.Run(func(ctx context.Context, client *shamir.Client, db string) error {
		open := query.Watch("orders").Where(query.Field("state").Eq("open"))
		orders, err := client.Subscribe(ctx, db, query.Subscribe(open).Initial())
		if err != nil {
			return err
		}
		defer orders.Close(ctx)
		for event, err := range orders.Events(ctx) {
			switch {
			case err != nil:
				return err
			case event.Err != nil:
				// This delivery failed, but the subscription remains open.
				log.Print("subscription event: ", event.Err)
			case event.Kind == shamir.EventReady:
				// All that was there is through. This order comes after it.
				_, err := client.Run(ctx, db, query.Insert("orders", map[string]any{
					"number": 5, "user": "Bo", "total": 15, "state": "open",
				}))
				if err != nil {
					return err
				}
			case event.Version == 0:
				fmt.Println("open is the order", event.Change.Fields["number"])
			default:
				fmt.Println("and now the order", event.Change.Fields["number"])
				return nil
			}
		}
		return nil
	})
	// Unordered output:
	// open is the order 1
	// open is the order 3
	// and now the order 5
}

// losses pass by themselves: the connection, the session or a part of the journal is lost, the
// server is away for longer than a request waits for it, or it has too much to do.
var losses = []shamir.Code{
	shamir.ErrConnection, shamir.ErrCanceled, shamir.ErrSessionExpired, "session_invalidated",
	shamir.ErrJournalGap, shamir.ErrServerBusy,
}

// follow gives every user to put and every removed one to remove, until ctx ends or something is
// wrong that another subscription does not help against. After a loss it goes on where it was;
// where that is not possible it calls forget, and all users come again.
//
// A session lasts for 8 hours at most, so a loss is nothing rare.
func follow(ctx context.Context, client *shamir.Client, db string,
	put func(user shamir.Change), remove func(id value.RecordID), forget func(),
) error {
	watch := query.Subscribe(query.Watch("users"))
	next := watch.Initial()
	for {
		users, err := client.Subscribe(ctx, db, next)
		if err == nil {
			err = read(ctx, users, put, remove)
		}
		isLoss := slices.ContainsFunc(losses, func(code shamir.Code) bool { return errors.Is(err, code) })
		if ctx.Err() != nil || !isLoss {
			return err
		}
		log.Print("the users are followed anew after: ", err)
		if users != nil {
			// Otherwise nothing has come, and next is right as it is.
			if position, known := users.Position(); known {
				next = watch.FromVersion(position)
			} else {
				forget()
				next = watch.Initial()
			}
		}
		select {
		case <-time.After(time.Second):
		case <-ctx.Done():
		}
	}
}

// read takes the events of a subscription to its end, and gives the reason of that.
func read(ctx context.Context, users *shamir.Subscription,
	put func(user shamir.Change), remove func(id value.RecordID),
) error {
	defer users.Close(ctx)
	for event, err := range users.Events(ctx) {
		switch {
		case err != nil:
			return err
		case event.Err != nil:
			return event.Err
		case event.Kind != shamir.EventChange:
		case event.Change.Kind == shamir.ChangeDelete:
			remove(event.Change.ID)
		default:
			put(event.Change)
		}
	}
	return nil
}

func Example_follow() {
	guide.Run(func(ctx context.Context, client *shamir.Client, db string) error {
		add := func(name string) error {
			_, err := client.Run(ctx, db, query.Insert("users", map[string]any{"name": name, "email": name}))
			return err
		}
		until, stop := context.WithCancel(ctx)
		defer stop()
		var failed error
		steps := map[string]bool{}
		once := func(step string, do func() error) {
			if failed == nil && !steps[step] {
				steps[step] = true
				failed = do()
			}
		}
		names := map[value.RecordID]string{}
		err := follow(until, client, db, func(user shamir.Change) {
			name := user.Fields["name"].(string)
			names[user.ID] = name
			if len(names) == 3 {
				once("all are there", func() error { return add("Lea") })
			}
			if name == "Lea" {
				// In the middle of the loop the server is started again.
				once("a loss", func() error { return errors.Join(guide.Stop(), guide.Start(), add("Tom")) })
			}
			if name == "Tom" || failed != nil {
				stop()
			}
		}, func(id value.RecordID) { delete(names, id) }, func() { clear(names) })
		if failed != nil {
			return failed
		}
		fmt.Println(slices.Sorted(maps.Values(names)))
		fmt.Println("given up:", errors.Is(err, shamir.ErrCanceled))
		return nil
	})
	// Output:
	// [Ada Bo Kim Lea Tom]
	// given up: true
}

// attempts hears of every loss that follow writes into the log.
type attempts chan struct{}

func (a attempts) Write(line []byte) (int, error) {
	a <- struct{}{}
	return len(line), nil
}

// The server is away for longer than a request waits, so new subscriptions fail too. The context
// of the program has no deadline that would bound them.
func TestFollowALongOutage(t *testing.T) {
	err := guide.Do(func(ctx context.Context, owner *shamir.Client, db string) error {
		client, err := guide.Open(ctx, shamir.WithLimits(shamir.Limits{Request: time.Second}))
		if err != nil {
			return err
		}
		defer client.Close(ctx)
		add := func(name string) error {
			_, err := owner.Run(ctx, db, query.Insert("users", map[string]any{"name": name, "email": name}))
			return err
		}
		// It has room for all that may come before the test ends.
		lost, back := make(attempts, 100), make(chan error, 1)
		log.SetOutput(lost)
		defer log.SetOutput(os.Stderr)

		until, stop := context.WithCancel(context.Background())
		defer stop()
		defer context.AfterFunc(ctx, stop)()
		names := map[value.RecordID]string{}
		var failed error
		// Changes may come twice.
		var fourth, outage sync.Once
		err = follow(until, client, db, func(user shamir.Change) {
			names[user.ID] = user.Fields["name"].(string)
			if len(names) == 3 {
				fourth.Do(func() { failed = add("Lea") })
			}
			if names[user.ID] == "Lea" {
				outage.Do(func() {
					if failed = guide.Stop(); failed != nil {
						return
					}
					go func() {
						// The end of the subscription, and two attempts to begin another one.
						for range 3 {
							select {
							case <-lost:
							case <-ctx.Done():
							}
						}
						back <- errors.Join(guide.Start(), add("Tom"))
					}()
				})
			}
			if len(names) == 5 || failed != nil {
				stop()
			}
		}, func(id value.RecordID) { delete(names, id) }, func() { clear(names) })
		if failed != nil {
			return failed
		}
		if got, want := slices.Sorted(maps.Values(names)), []string{"Ada", "Bo", "Kim", "Lea", "Tom"}; !slices.Equal(got, want) {
			t.Errorf("the users are %q, want %q", got, want)
		}
		if !errors.Is(err, context.Canceled) {
			t.Errorf("the end is %v", err)
		}
		select {
		case err := <-back:
			return err
		case <-ctx.Done():
			return ctx.Err()
		}
	})
	if err != nil {
		t.Error(err)
	}
}
