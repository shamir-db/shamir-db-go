package data_test

import (
	"context"
	"errors"
	"fmt"

	shamir "github.com/shamir-db/shamir-db-go"
	"github.com/shamir-db/shamir-db-go/docs/examples/internal/guide"
	"github.com/shamir-db/shamir-db-go/query"
)

func Example_transact() {
	guide.Run(func(ctx context.Context, client *shamir.Client, db string) error {
		first := query.Field("number").Eq(1)
		done, err := shamir.Transact(ctx, client, db, func(ctx context.Context, tx *shamir.Tx) error {
			result, err := tx.Run(ctx, query.From("orders").Where(first))
			if err != nil {
				return err
			}
			order, err := shamir.Decode[Order](result)
			if err != nil {
				return err
			}
			if order.State != "open" {
				return errors.New("the order is paid already")
			}
			_, err = tx.Execute(ctx, query.NewBatch().
				Add("order", query.Update("orders", map[string]any{"state": "paid"}, first)).
				Add("note", query.Insert("notes", map[string]any{"order": 1, "text": "thank you"})))
			return err
		})
		if err != nil {
			return err
		}
		fmt.Println(done.Status)
		return nil
	})
	// Output:
	// committed
}

func Example_conflict() {
	guide.Run(func(ctx context.Context, client *shamir.Client, db string) error {
		first := query.Field("number").Eq(1)
		tries := 0
		_, err := shamir.Transact(ctx, client, db, func(ctx context.Context, tx *shamir.Tx) error {
			tries++
			result, err := tx.Run(ctx, query.From("orders").Where(first))
			if err != nil {
				return err
			}
			order, err := shamir.Decode[Order](result)
			if err != nil {
				return err
			}
			if tries == 1 {
				// Somebody else is faster this time.
				_, err := client.Run(ctx, db, query.Update("orders", map[string]any{"total": 100}, first))
				if err != nil {
					return err
				}
			}
			_, err = tx.Run(ctx, query.Update("orders", map[string]any{"total": order.Total + 5}, first))
			return err
		}, shamir.TxIsolation(query.Serializable), shamir.TxRepeats(5))
		if err != nil {
			return err
		}
		order, err := shamir.Fetch[Order](ctx, client, db, query.From("orders").Where(first))
		if err != nil {
			return err
		}
		fmt.Println("tries:", tries, "total:", order.Total)
		return nil
	})
	// Output:
	// tries: 2 total: 105
}

func Example_byHand() {
	guide.Run(func(ctx context.Context, client *shamir.Client, db string) error {
		tx, err := client.Begin(ctx, db)
		if err != nil {
			return err
		}
		defer tx.Rollback(ctx) // does nothing after Commit

		if _, err := tx.Run(ctx, query.Delete("orders", query.Field("state").Eq("paid"))); err != nil {
			return err
		}
		inside, err := tx.Run(ctx, query.From("orders"))
		if err != nil {
			return err
		}
		fmt.Println(len(inside.Rows), "orders for the transaction")

		if err := tx.Rollback(ctx); err != nil {
			return err
		}
		after, err := client.Run(ctx, db, query.From("orders"))
		if err != nil {
			return err
		}
		fmt.Println(len(after.Rows), "orders after the rollback")
		return nil
	})
	// Output:
	// 2 orders for the transaction
	// 4 orders after the rollback
}

func Example_version() {
	guide.Run(func(ctx context.Context, client *shamir.Client, db string) error {
		first := query.Field("number").Eq(1)
		seen, err := client.Run(ctx, db, query.From("orders").Where(first).WithVersion())
		if err != nil {
			return err
		}
		if len(seen.Versions) != 1 {
			return errors.New("there is no such order")
		}
		version := seen.Versions[0]
		change := func(total int) error {
			changed, err := client.Run(ctx, db, query.Update("orders", map[string]any{"total": total}, first).
				ExpectedVersion(version).Returning(query.ReturnAll, query.Field("number")))
			if err != nil {
				return err
			}
			if len(changed.Rows) == 0 {
				return errors.New("somebody has removed the order")
			}
			return nil
		}
		fmt.Println("the first change:", change(31))
		fmt.Println("the second one is refused:", errors.Is(change(32), shamir.ErrVersionConflict))

		if _, err := client.Run(ctx, db, query.Delete("orders", first)); err != nil {
			return err
		}
		fmt.Println("after its end:", change(33))
		return nil
	})
	// Output:
	// the first change: <nil>
	// the second one is refused: true
	// after its end: somebody has removed the order
}
