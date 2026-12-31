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

type Product struct {
	Name   string        `shamir:"name"`
	Price  value.Decimal `shamir:"price"`
	Weight *float64      `shamir:"weight"`
	Tags   []string      `shamir:"tags"`
	Size   struct {
		Width  int `shamir:"width"`
		Height int `shamir:"height"`
	} `shamir:"size"`
	Since time.Time      `shamir:"since"`
	Rest  map[string]any `shamir:",rest"`
}

func Example_struct() {
	guide.Run(func(ctx context.Context, client *shamir.Client, db string) error {
		since := time.Date(2026, time.March, 1, 9, 30, 0, 0, time.UTC)
		_, err := client.Run(ctx, db, query.Insert("products", map[string]any{
			"name":   "lamp",
			"price":  value.Decimal("19.90"),
			"tags":   []string{"light", "home"},
			"size":   map[string]any{"width": 12, "height": 40},
			"since":  since.Format(time.RFC3339Nano),
			"colour": "red",
		}))
		if err != nil {
			return err
		}
		lamp, err := shamir.Fetch[Product](ctx, client, db, query.From("products"))
		if err != nil {
			return err
		}
		fmt.Println(lamp.Name, lamp.Price, lamp.Tags, lamp.Size.Height)
		fmt.Println(lamp.Weight == nil, lamp.Since.Equal(since), lamp.Rest)
		return nil
	})
	// Output:
	// lamp 19.90 [light home] 40
	// true true map[colour:red]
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
