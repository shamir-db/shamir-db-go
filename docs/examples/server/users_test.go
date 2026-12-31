package server_test

import (
	"context"
	"errors"
	"fmt"

	shamir "github.com/shamir-db/shamir-db-go"
	"github.com/shamir-db/shamir-db-go/admin"
	"github.com/shamir-db/shamir-db-go/docs/examples/internal/guide"
	"github.com/shamir-db/shamir-db-go/query"
	"github.com/shamir-db/shamir-db-go/receipt"
)

// numberOf is the number of a user, by which rights and groups name him.
func numberOf(ctx context.Context, client *shamir.Client, name string) (uint64, error) {
	list, err := shamir.Fetch[receipt.Users](ctx, client, "default", admin.ListUsers())
	if err != nil {
		return 0, err
	}
	for _, user := range list.Users {
		if user.Name == name {
			return user.ID, nil
		}
	}
	return 0, fmt.Errorf("there is no user %q", name)
}

func Example_rights() {
	guide.Run(func(ctx context.Context, client *shamir.Client, db string) error {
		address, pin := guide.Address(), guide.Pin()
		password := "a long password of it"

		// A user for the program that prints the reports.
		_, err := client.Do(ctx, admin.CreateScramUserRequest("reports", password).Confirm())
		if err != nil {
			return err
		}
		number, err := numberOf(ctx, client, "reports")
		if err != nil {
			return err
		}
		group, err := shamir.Fetch[receipt.Group](ctx, client, db, admin.CreateGroup("readers").Confirm())
		if err != nil {
			return err
		}

		// The group may read the orders, and pass through what they are in.
		orders := admin.Table(db, "main", "orders")
		for _, op := range []query.Operation{
			admin.AddGroupMember(admin.GroupNamed("readers"), number).Confirm(),
			admin.Chgrp(admin.Database(db), group.ID).Confirm(),
			admin.Chmod(admin.Database(db), 0o750).Confirm(),
			admin.Chgrp(admin.Repo(db, "main"), group.ID).Confirm(),
			admin.Chmod(admin.Repo(db, "main"), 0o710).Confirm(),
			admin.Chgrp(orders, group.ID).Confirm(),
			admin.Chmod(orders, 0o740).Confirm(),
		} {
			if _, err := client.Run(ctx, db, op); err != nil {
				return err
			}
		}

		reports, err := shamir.Open(ctx, address, shamir.Password("reports", password), shamir.WithPin(pin))
		if err != nil {
			return err
		}
		defer reports.Close(ctx)
		read, err := reports.Run(ctx, db, query.From("orders"))
		if err != nil {
			return err
		}
		fmt.Println("orders for the report:", len(read.Rows))
		_, err = reports.Run(ctx, db, query.Delete("orders", query.Field("state").Eq("paid")))
		fmt.Println("may not remove them:", errors.Is(err, shamir.ErrAccessDenied))
		return nil
	})
	// Output:
	// orders for the report: 4
	// may not remove them: true
}

func Example_password() {
	guide.Run(func(ctx context.Context, client *shamir.Client, db string) error {
		address, pin := guide.Address(), guide.Pin()
		former, next := "the first long password", "another long password"
		_, err := client.Do(ctx, admin.CreateScramUserRequest("clerk", former).Confirm())
		if err != nil {
			return err
		}
		clerk, err := shamir.Open(ctx, address, shamir.Password("clerk", former), shamir.WithPin(pin))
		if err != nil {
			return err
		}
		defer clerk.Close(ctx)

		// The program has stored next already, beside former.
		if err = clerk.ChangePassword(ctx, former, next, shamir.KeepActiveKeys); err != nil {
			return err
		}
		// This client goes on. Every other program of the account needs the new password.
		fmt.Println("still here:", clerk.Ping(ctx) == nil)
		_, err = shamir.Open(ctx, address, shamir.Password("clerk", former), shamir.WithPin(pin))
		fmt.Println("the old one is refused:", errors.Is(err, shamir.ErrLoginRefused))
		return nil
	})
	// Output:
	// still here: true
	// the old one is refused: true
}

func Example_loginKey() {
	guide.Run(func(ctx context.Context, client *shamir.Client, db string) error {
		address, pin := guide.Address(), guide.Pin()
		_, err := client.Do(ctx, admin.CreateScramUserRequest("worker", "a password for once").Confirm())
		if err != nil {
			return err
		}
		worker, err := shamir.Open(ctx, address,
			shamir.Password("worker", "a password for once"), shamir.WithPin(pin))
		if err != nil {
			return err
		}
		defer worker.Close(ctx)

		signer, seed, err := shamir.GenerateSigner()
		if err != nil {
			return err
		}
		// Here the program stores seed, where nobody else can read it.
		key, err := worker.EnrollKey(ctx, signer, "worker 7")
		if err != nil {
			return err
		}
		// And here key.Account and key.ID.

		// The next start of the program needs no password.
		signer, err = shamir.NewSigner(seed)
		if err != nil {
			return err
		}
		again, err := shamir.Open(ctx, address, shamir.Key(key.Account, key.ID, signer), shamir.WithPin(pin))
		if err != nil {
			return err
		}
		defer again.Close(ctx)
		fmt.Println("logged in as", again.Session().Account)
		return nil
	})
	// Output:
	// logged in as worker
}

func Example_sessions() {
	guide.Run(func(ctx context.Context, client *shamir.Client, db string) error {
		address, pin := guide.Address(), guide.Pin()
		_, err := client.Do(ctx, admin.CreateScramUserRequest("visitor", "a long password for him").Confirm())
		if err != nil {
			return err
		}
		visitor, err := shamir.Open(ctx, address,
			shamir.Password("visitor", "a long password for him"), shamir.WithPin(pin))
		if err != nil {
			return err
		}
		defer visitor.Close(ctx)

		list, err := shamir.Fetch[receipt.Activities](ctx, client, db, admin.ListActivity(admin.Everybody, admin.Sessions))
		if err != nil {
			return err
		}
		for _, session := range list.Page.Rows {
			if session.User != "visitor" || session.Session == nil {
				continue
			}
			_, err := client.Do(ctx, admin.KickSessionRequest(session.User, *session.Session).Confirm())
			if err != nil {
				return err
			}
			fmt.Println("a session of", session.User, "has ended")
		}
		return nil
	})
	// Output:
	// a session of visitor has ended
}
