package program_test

import (
	"context"
	"errors"
	"fmt"
	"time"

	shamir "github.com/shamir-db/shamir-db-go"
	"github.com/shamir-db/shamir-db-go/admin"
	"github.com/shamir-db/shamir-db-go/docs/examples/internal/guide"
	"github.com/shamir-db/shamir-db-go/query"
)

func Example_deadline() {
	guide.Run(func(ctx context.Context, client *shamir.Client, db string) error {
		soon, cancel := context.WithTimeout(ctx, 0) // too short on purpose
		defer cancel()
		_, err := client.Run(soon, db, query.From("orders"))
		fmt.Println(errors.Is(err, shamir.ErrCanceled), errors.Is(err, context.DeadlineExceeded))
		return nil
	})
	// Output:
	// true true
}

func Example_limits() {
	guide.Run(func(ctx context.Context, client *shamir.Client, db string) error {
		address, pin := guide.Address(), guide.Pin()
		password := "a long password for it"
		_, err := client.Do(ctx, admin.CreateScramUserRequest("robot", password).Confirm())
		if err != nil {
			return err
		}

		robot, err := shamir.Open(ctx, address, shamir.Password("robot", password), shamir.WithPin(pin),
			shamir.WithLimits(shamir.Limits{
				Request: 5 * time.Second, // when the context has no deadline
				Retries: 5,               // of what certainly did not run and can succeed later
			}))
		if err != nil {
			return err
		}
		defer robot.Close(ctx)
		fmt.Println("the server answers:", robot.Ping(context.Background()) == nil)
		return nil
	})
	// Output:
	// the server answers: true
}

func Example_batchLimits() {
	guide.Run(func(ctx context.Context, client *shamir.Client, db string) error {
		results, err := client.Execute(ctx, db, query.NewBatch().
			Limits(query.MaxExecutionTime(50*time.Second), query.MaxResultSize(15<<20)).
			Add("orders", query.From("orders")))
		if err != nil {
			return err
		}
		fmt.Println(len(results.Get("orders").Rows), "orders")
		return nil
	})
	// Output:
	// 4 orders
}
