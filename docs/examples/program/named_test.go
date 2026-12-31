package program_test

import (
	"context"
	"encoding/json"
	"fmt"

	shamir "github.com/shamir-db/shamir-db-go"
	"github.com/shamir-db/shamir-db-go/docs/examples/internal/guide"
	"github.com/shamir-db/shamir-db-go/query"
)

func Example_namedReply() {
	guide.Run(func(ctx context.Context, client *shamir.Client, db string) error {
		text, err := query.ExecuteRequest(db, query.NewBatch().
			Add("open", query.From("orders").
				Where(query.Field("state").Eq("open")).
				OrderBy(query.Field("number").Asc()))).Named()
		if err != nil {
			return err
		}
		answer, err := client.DoNamed(ctx, text)
		if err != nil {
			return err
		}
		var reply struct {
			Kind     string `json:"kind"`
			Response struct {
				Results map[string]struct {
					Records []Order `json:"records"`
				} `json:"results"`
			} `json:"response"`
		}
		if err := json.Unmarshal(answer, &reply); err != nil {
			return err
		}
		fmt.Println(reply.Kind)
		for _, order := range reply.Response.Results["open"].Records {
			fmt.Println(order.Number, order.User)
		}
		return nil
	})
	// Output:
	// batch
	// 1 Ada
	// 3 Bo
}
