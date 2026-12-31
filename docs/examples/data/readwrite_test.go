package data_test

import (
	"context"
	"errors"
	"fmt"

	shamir "github.com/shamir-db/shamir-db-go"
	"github.com/shamir-db/shamir-db-go/docs/examples/internal/guide"
	"github.com/shamir-db/shamir-db-go/query"
)

func Example_insert() {
	guide.Run(func(ctx context.Context, client *shamir.Client, db string) error {
		added, err := client.Run(ctx, db, query.Insert("users",
			map[string]any{"name": "Lea", "email": "lea@example.com", "age": 29},
			map[string]any{"name": "Tom", "email": "tom@example.com"},
		))
		if err != nil {
			return err
		}
		for _, row := range added.Rows {
			fmt.Println("added", row.Fields["name"])
		}
		return nil
	})
	// Output:
	// added Lea
	// added Tom
}

func Example_read() {
	guide.Run(func(ctx context.Context, client *shamir.Client, db string) error {
		adults, err := shamir.Fetch[[]User](ctx, client, db, query.From("users").
			Where(query.Field("age").Gte(18)).
			OrderBy(query.Field("name").Asc()).
			Limit(10))
		if err != nil {
			return err
		}
		for _, user := range adults {
			fmt.Println(user.Name, user.Age)
		}
		return nil
	})
	// Output:
	// Ada 37
	// Bo 40
}

func Example_readOne() {
	guide.Run(func(ctx context.Context, client *shamir.Client, db string) error {
		for _, address := range []string{"ada@example.com", "eve@example.com"} {
			user, err := shamir.Fetch[User](ctx, client, db,
				query.From("users").Where(query.Field("email").Eq(address)))
			switch {
			case errors.Is(err, shamir.ErrNotFound):
				fmt.Println("nobody has the address", address)
			case err != nil:
				return err
			default:
				fmt.Println(user.Name, "has the address", address)
			}
		}
		return nil
	})
	// Output:
	// Ada has the address ada@example.com
	// nobody has the address eve@example.com
}

func Example_filters() {
	guide.Run(func(ctx context.Context, client *shamir.Client, db string) error {
		isYoung := query.Field("age").Lt(18)
		isBo := query.Field("email").Like("bo@%")
		users, err := shamir.Fetch[[]User](ctx, client, db, query.From("users").
			Where(query.Or(isYoung, isBo)).
			OrderBy(query.Field("age").Desc()))
		if err != nil {
			return err
		}
		for _, user := range users {
			fmt.Println(user.Name)
		}
		return nil
	})
	// Output:
	// Bo
	// Kim
}

func Example_groups() {
	guide.Run(func(ctx context.Context, client *shamir.Client, db string) error {
		type Spent struct {
			User   string `shamir:"user"`
			Orders int    `shamir:"orders"`
			Total  int    `shamir:"spent"`
		}
		all, err := shamir.Fetch[[]Spent](ctx, client, db, query.From("orders").
			Select(
				query.Field("user"),
				query.CountAll().As("orders"),
				query.Sum(query.Field("total")).As("spent"),
			).
			GroupBy(query.Field("user")).
			OrderBy(query.Field("spent").Desc()))
		if err != nil {
			return err
		}
		for _, spent := range all {
			fmt.Println(spent.User, spent.Orders, spent.Total)
		}
		return nil
	})
	// Output:
	// Ada 2 75
	// Bo 1 50
	// Kim 1 20
}

func Example_update() {
	guide.Run(func(ctx context.Context, client *shamir.Client, db string) error {
		paid, err := client.Run(ctx, db, query.Update("orders",
			map[string]any{"state": "paid"},
			query.And(query.Field("user").Eq("Ada"), query.Field("state").Eq("open")),
		).Returning(query.ReturnChanged, query.Field("number")))
		if err != nil {
			return err
		}
		for _, row := range paid.Rows {
			fmt.Println("the order", row.Fields["number"], "is paid")
		}
		return nil
	})
	// Output:
	// the order 1 is paid
}

func Example_writeBack() {
	guide.Run(func(ctx context.Context, client *shamir.Client, db string) error {
		isBo := query.Field("email").Eq("bo@example.com")
		bo, err := shamir.Fetch[User](ctx, client, db, query.From("users").Where(isBo))
		if err != nil {
			return err
		}
		bo.Name = "Bob"
		bo.Age++
		changed, err := client.Run(ctx, db, query.Update("users", bo, isBo).Returning(query.ReturnChanged))
		if err != nil {
			return err
		}
		fmt.Println(changed.Rows[0].Fields)
		return nil
	})
	// Output:
	// map[age:41 email:bo@example.com name:Bob]
}

func Example_upsert() {
	guide.Run(func(ctx context.Context, client *shamir.Client, db string) error {
		_, err := client.Run(ctx, db, query.Upsert("users",
			map[string]any{"email": "bo@example.com"},
			map[string]any{"email": "bo@example.com", "age": 41}))
		if err != nil {
			return err
		}
		bo, err := shamir.Fetch[User](ctx, client, db,
			query.From("users").Where(query.Field("email").Eq("bo@example.com")))
		if err != nil {
			return err
		}
		fmt.Println(bo.Name, bo.Age)
		return nil
	})
	// Output:
	// Bo 41
}

func Example_delete() {
	guide.Run(func(ctx context.Context, client *shamir.Client, db string) error {
		removed, err := client.Run(ctx, db,
			query.Delete("orders", query.Field("state").Eq("paid")).Returning(query.Field("number")))
		if err != nil {
			return err
		}
		fmt.Println(len(removed.Rows), "orders are gone")
		return nil
	})
	// Output:
	// 2 orders are gone
}

func Example_recordID() {
	guide.Run(func(ctx context.Context, client *shamir.Client, db string) error {
		added, err := client.Run(ctx, db, query.Insert("users", map[string]any{"name": "Lea"}))
		if err != nil {
			return err
		}
		id := added.Rows[0].ID

		reply, err := client.Do(ctx, query.GetRecordRequest(db, "main", "users", id))
		if err != nil {
			return err
		}
		lea, err := shamir.Decode[User](reply)
		if err != nil {
			return err
		}
		fmt.Println(lea.Name, lea.ID == id)
		return nil
	})
	// Output:
	// Lea true
}
