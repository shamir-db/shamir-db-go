package data_test

import (
	"context"
	"errors"
	"fmt"

	shamir "github.com/shamir-db/shamir-db-go"
	"github.com/shamir-db/shamir-db-go/docs/examples/internal/guide"
	"github.com/shamir-db/shamir-db-go/query"
)

func Example_batch() {
	guide.Run(func(ctx context.Context, client *shamir.Client, db string) error {
		results, err := client.Execute(ctx, db, query.NewBatch().
			Add("users", query.From("users")).
			Add("open", query.From("orders").Where(query.Field("state").Eq("open"))))
		if err != nil {
			return err
		}
		fmt.Println(len(results.Get("users").Rows), "users")
		fmt.Println(len(results.Get("open").Rows), "open orders")
		return nil
	})
	// Output:
	// 3 users
	// 2 open orders
}

func Example_reference() {
	guide.Run(func(ctx context.Context, client *shamir.Client, db string) error {
		names := query.Result("adults").Column(query.Field("name"))
		results, err := client.Execute(ctx, db, query.NewBatch().
			Add("adults", query.From("users").Where(query.Field("age").Gte(18))).
			Add("orders", query.From("orders").
				Where(query.Field("user").In(names)).
				OrderBy(query.Field("number").Asc())))
		if err != nil {
			return err
		}
		orders, err := shamir.Decode[[]Order](results.Get("orders"))
		if err != nil {
			return err
		}
		for _, order := range orders {
			fmt.Println(order.Number, order.User)
		}
		return nil
	})
	// Output:
	// 1 Ada
	// 3 Bo
	// 4 Ada
}

func Example_together() {
	guide.Run(func(ctx context.Context, client *shamir.Client, db string) error {
		_, err := client.Execute(ctx, db, query.NewBatch().Transactional().
			Add("order", query.Insert("orders", map[string]any{
				"number": 5, "user": "Eve", "total": 10, "state": "open",
			})).
			// The address is that of Ada, and by_email is a unique index.
			Add("user", query.Insert("users", map[string]any{
				"name": "Eve", "email": "ada@example.com",
			})))
		fmt.Println("refused:", errors.Is(err, shamir.ErrUniqueViolation))

		orders, err := shamir.Fetch[[]Order](ctx, client, db, query.From("orders"))
		if err != nil {
			return err
		}
		fmt.Println(len(orders), "orders, as before")
		return nil
	})
	// Output:
	// refused: true
	// 4 orders, as before
}

func Example_condition() {
	guide.Run(func(ctx context.Context, client *shamir.Client, db string) error {
		second := query.Field("number").Eq(2)
		isOpen := query.Result("order").First().Field(query.Field("state")).Eq("open")
		results, err := client.Execute(ctx, db, query.NewBatch().Transactional().
			Add("order", query.From("orders").Where(second)).
			Add("cancel", query.Delete("orders", second), query.When(isOpen)))
		if err != nil {
			return err
		}
		if results.Get("cancel").Skipped {
			fmt.Println("the order is paid already")
		}
		return nil
	})
	// Output:
	// the order is paid already
}

func Example_loop() {
	guide.Run(func(ctx context.Context, client *shamir.Client, db string) error {
		numbers := query.Result("open").Column(query.Field("number"))
		remind := query.NewBatch().Add("note", query.Insert("notes", map[string]any{
			"order": query.Param("number"),
			"text":  "please pay",
		}))
		results, err := client.Execute(ctx, db, query.NewBatch().
			Add("open", query.From("orders").Where(query.Field("state").Eq("open"))).
			Add("notes", query.ForEach(numbers, "number", remind)))
		if err != nil {
			return err
		}
		fmt.Println(len(results.Get("notes").Turns), "customers are reminded")
		return nil
	})
	// Output:
	// 2 customers are reminded
}
