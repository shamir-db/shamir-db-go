package data_test

import (
	"context"
	"errors"
	"fmt"
	"math"
	"time"

	shamir "github.com/shamir-db/shamir-db-go"
	"github.com/shamir-db/shamir-db-go/docs/examples/internal/guide"
	"github.com/shamir-db/shamir-db-go/query"
	"github.com/shamir-db/shamir-db-go/value"
)

type Size struct {
	Width  int `shamir:"width"`
	Height int `shamir:"height"`
}

type Product struct {
	Name   string         `shamir:"name"`
	Price  value.Decimal  `shamir:"price"`
	Weight *float64       `shamir:"weight"`
	Tags   []string       `shamir:"tags"`
	Size   Size           `shamir:"size"`
	Since  time.Time      `shamir:"since"`
	Note   string         `shamir:"note,omitzero"`
	Rest   map[string]any `shamir:",rest"`
}

func Example_struct() {
	guide.Run(func(ctx context.Context, client *shamir.Client, db string) error {
		since := time.Date(2026, time.March, 1, 9, 30, 0, 0, time.UTC)
		_, err := client.Run(ctx, db, query.Insert("products", Product{
			Name:  "lamp",
			Price: "19.90",
			Tags:  []string{"light", "home"},
			Size:  Size{Width: 12, Height: 40},
			Since: since,
			Rest:  map[string]any{"colour": "red"},
		}))
		if err != nil {
			return err
		}
		read, err := client.Run(ctx, db, query.From("products"))
		if err != nil {
			return err
		}
		fmt.Println(read.Rows[0].Fields)
		lamp, err := shamir.Decode[Product](read)
		if err != nil {
			return err
		}
		fmt.Println(lamp.Name, lamp.Price, lamp.Size.Height, lamp.Since.Equal(since), lamp.Rest)
		return nil
	})
	// Output:
	// map[colour:red name:lamp price:19.90 since:2026-03-01T09:30:00Z size:map[height:40 width:12] tags:[light home] weight:<nil>]
	// lamp 19.90 40 true map[colour:red]
}

func Example_structInAMap() {
	guide.Run(func(ctx context.Context, client *shamir.Client, db string) error {
		_, err := client.Run(ctx, db, query.Insert("products", map[string]any{
			"name":  "lamp",
			"size":  Size{Width: 12, Height: 40},
			"boxes": []Size{{20, 50}, {60, 50}},
			"seen":  query.Fn("datetime/now"),
		}))
		if err != nil {
			return err
		}
		lamp, err := shamir.Fetch[Product](ctx, client, db, query.From("products"))
		if err != nil {
			return err
		}
		fmt.Println(lamp.Size.Height, lamp.Rest["boxes"])
		return nil
	})
	// Output:
	// 40 [map[height:50 width:20] map[height:50 width:60]]
}

func Example_refusedStruct() {
	guide.Run(func(ctx context.Context, client *shamir.Client, db string) error {
		_, err := client.Run(ctx, db, query.Insert("products", []Product{
			{Name: "cup", Price: "3"},
			{Name: "pen"},
		}))
		fmt.Println(err)
		return nil
	})
	// Output:
	// shamir: operation "result": record 1: "price": the text of the decimal is no plain number: it has digits and a fraction behind a point, no exponent and no `+` [invalid_input, not applied]
}

func Example_exact() {
	guide.Run(func(ctx context.Context, client *shamir.Client, db string) error {
		_, err := client.Run(ctx, db, query.Insert("products", map[string]any{
			"count": 5,
			"whole": 5.0,
			"most":  uint64(math.MaxUint64),
			"bytes": []byte{0, 255},
		}))
		if err != nil {
			return err
		}
		read, err := client.Run(ctx, db, query.From("products"))
		if err != nil {
			return err
		}
		for _, name := range []string{"count", "whole", "most", "bytes"} {
			fmt.Printf("%s: %T %v\n", name, read.Rows[0].Fields[name], read.Rows[0].Fields[name])
		}
		return nil
	})
	// Output:
	// count: int64 5
	// whole: float64 5
	// most: uint64 18446744073709551615
	// bytes: []uint8 [0 255]
}

func Example_misfit() {
	guide.Run(func(ctx context.Context, client *shamir.Client, db string) error {
		type Wrong struct {
			Name int `shamir:"name"`
		}
		_, err := shamir.Fetch[[]Wrong](ctx, client, db, query.From("users").Limit(1))
		fmt.Println(err)
		fmt.Println(errors.Is(err, shamir.ErrDecode))
		return nil
	})
	// Output:
	// shamir: row 0, field "name": a text does not fit a int [decode_failed, applied]
	// true
}

func Example_null() {
	guide.Run(func(ctx context.Context, client *shamir.Client, db string) error {
		_, err := client.Run(ctx, db, query.Insert("products",
			map[string]any{"name": "cup"},
			map[string]any{"name": "pen", "colour": nil},
			map[string]any{"name": "bag", "colour": "red"}))
		if err != nil {
			return err
		}
		type Coloured struct {
			Name   string `shamir:"name"`
			Colour string `shamir:"colour,nullzero"`
		}
		colour := query.Field("colour")
		for _, filter := range []query.Filter{colour.IsNull(), colour.NotExists(), colour.Ne("red")} {
			found, err := shamir.Fetch[[]Coloured](ctx, client, db,
				query.From("products").Where(filter).OrderBy(query.Field("name").Asc()))
			if err != nil {
				return err
			}
			fmt.Println(found)
		}
		return nil
	})
	// Output:
	// [{cup } {pen }]
	// [{cup }]
	// [{cup } {pen }]
}
