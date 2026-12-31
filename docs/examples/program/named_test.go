package program_test

import (
	"context"
	"fmt"

	shamir "github.com/shamir-db/shamir-db-go"
	"github.com/shamir-db/shamir-db-go/docs/examples/internal/guide"
	"github.com/shamir-db/shamir-db-go/query"
)

func Example_namedReply() {
	guide.Run(func(ctx context.Context, client *shamir.Client, db string) error {
		request := query.ExecuteRequest(db, query.NewBatch().
			Add("open", query.From("orders").
				Where(query.Field("state").Eq("open")).
				OrderBy(query.Field("number").Asc())))
		text, err := request.Named()
		if err != nil {
			return err
		}
		answer, err := client.DoNamed(ctx, text)
		if err != nil {
			return err
		}
		reply, err := shamir.ParseNamedReply(answer, request)
		if err != nil {
			return err
		}
		orders, err := shamir.Decode[[]Order](reply.Results.Get("open"))
		if err != nil {
			return err
		}
		fmt.Println(reply.Kind)
		for _, order := range orders {
			fmt.Println(order.Number, order.User)
		}
		return nil
	})
	// Output:
	// batch
	// 1 Ada
	// 3 Bo
}
