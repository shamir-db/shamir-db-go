package data_test

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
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
				return event.Err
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

// losses end a subscription, and the next one can go on.
var losses = []shamir.Code{
	shamir.ErrConnection, shamir.ErrSessionExpired, "session_invalidated", shamir.ErrJournalGap,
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
		if err != nil {
			return err
		}
		for event, failure := range users.Events(ctx) {
			switch {
			case failure != nil:
				err = failure
			case event.Err != nil:
				err = event.Err
			case event.Kind != shamir.EventChange:
			case event.Change.Kind == shamir.ChangeDelete:
				remove(event.Change.ID)
			default:
				put(event.Change)
			}
			if err != nil {
				break
			}
		}
		position, known := users.Position()
		_ = users.Close(ctx)
		isLoss := slices.ContainsFunc(losses, func(code shamir.Code) bool { return errors.Is(err, code) })
		switch {
		case !isLoss:
			return err
		case known:
			next = watch.FromVersion(position)
		default:
			forget()
			next = watch.Initial()
		}
	}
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
				once("a loss", func() error { return errors.Join(guide.Restart(), add("Tom")) })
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
