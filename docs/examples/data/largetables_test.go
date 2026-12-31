package data_test

import (
	"context"
	"fmt"
	"slices"

	shamir "github.com/shamir-db/shamir-db-go"
	"github.com/shamir-db/shamir-db-go/ddl"
	"github.com/shamir-db/shamir-db-go/docs/examples/internal/guide"
	"github.com/shamir-db/shamir-db-go/query"
)

func Example_cursor() {
	guide.Run(func(ctx context.Context, client *shamir.Client, db string) error {
		cursor, err := client.Cursor(ctx, db, query.From("orders"), shamir.PageSize(1000))
		if err != nil {
			return err
		}
		sum := 0
		for order, err := range shamir.Rows[Order](ctx, cursor) {
			if err != nil {
				return err
			}
			sum += order.Total
		}
		fmt.Println("all orders together:", sum)
		return nil
	})
	// Output:
	// all orders together: 145
}

// page gives the two orders behind the last one of the page before, the most expensive first.
func page(ctx context.Context, client *shamir.Client, db string, last *shamir.Row) ([]shamir.Row, error) {
	orders := query.From("orders").OrderBy(query.Field("total").Desc()).Limit(2)
	if last != nil {
		orders = orders.After(last.Fields["total"]).AfterID(last.ID)
	}
	result, err := client.Run(ctx, db, orders)
	if err != nil {
		return nil, err
	}
	return result.Rows, nil
}

func Example_pages() {
	guide.Run(func(ctx context.Context, client *shamir.Client, db string) error {
		_, err := client.Run(ctx, db, ddl.CreateIndex("orders", "by_total", ddl.Sorted(query.Field("total"))))
		if err != nil {
			return err
		}

		var last *shamir.Row
		for {
			rows, err := page(ctx, client, db, last)
			if err != nil {
				return err
			}
			if len(rows) == 0 {
				return nil
			}
			var totals []any
			for _, row := range rows {
				totals = append(totals, row.Fields["total"])
			}
			fmt.Println(totals...)
			last = &rows[len(rows)-1]
		}
	})
	// Output:
	// 50 45
	// 30 20
}

func Example_pageOfSome() {
	guide.Run(func(ctx context.Context, client *shamir.Client, db string) error {
		paid := query.From("orders").Where(query.Field("state").Eq("paid")).
			OrderBy(query.Field("total").Desc()).Limit(1)
		first, err := client.Run(ctx, db, paid)
		if err != nil {
			return err
		}
		for _, last := range first.Rows {
			results, err := client.Execute(ctx, db, query.NewBatch().Transactional().
				Add("next", paid.After(last.Fields["total"]).AfterID(last.ID)))
			if err != nil {
				return err
			}
			for _, next := range results.Get("next").Rows {
				fmt.Println("after the order", last.Fields["number"], "comes", next.Fields["number"])
			}
		}
		return nil
	})
	// Output:
	// after the order 4 comes 2
}

func Example_manyRecords() {
	guide.Run(func(ctx context.Context, client *shamir.Client, db string) error {
		records := make([]map[string]any, 2500)
		for i := range records {
			records[i] = map[string]any{"order": i, "text": "from the old system"}
		}
		for part := range slices.Chunk(records, 1000) {
			_, err := client.Run(ctx, db, query.Insert("notes", part...).Returning(query.Identity()))
			if err != nil {
				return err
			}
		}
		count, err := shamir.Fetch[struct {
			Notes int `shamir:"notes"`
		}](ctx, client, db, query.From("notes").Select(query.CountAll().As("notes")))
		if err != nil {
			return err
		}
		fmt.Println(count.Notes, "notes")
		return nil
	})
	// Output:
	// 2500 notes
}
