package main

import (
	"context"
	"fmt"
	"log"
	"os"
	"time"

	shamir "github.com/shamir-db/shamir-db-go"
	"github.com/shamir-db/shamir-db-go/ddl"
	"github.com/shamir-db/shamir-db-go/migrate"
	"github.com/shamir-db/shamir-db-go/migration"
	"github.com/shamir-db/shamir-db-go/query"
)

// schema is what this program needs of its database.
var schema = migrate.NewSet(
	migration.New("books", 1, "the books",
		ddl.CreateTable("books"),
		ddl.CreateIndex("books", "by_title", ddl.Unique(query.Field("title")))),
)

type Book struct {
	Title string `shamir:"title"`
	Year  int    `shamir:"year"`
}

func main() {
	if err := run(); err != nil {
		log.Fatal(err)
	}
}

func run() error {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	client, err := shamir.Open(ctx, os.Getenv("SHAMIR_SERVER"),
		shamir.Password("librarian", os.Getenv("LIBRARY_PASSWORD")))
	if err != nil {
		return err
	}
	defer client.Close(ctx)

	// The first start makes the table and its index, and the next one finds them.
	if _, err := schema.Up(ctx, client, "library"); err != nil {
		return err
	}

	for title, year := range map[string]int{"Walden": 1854, "Emma": 1815, "Ulysses": 1922} {
		_, err := client.Run(ctx, "library", query.Upsert("books",
			map[string]any{"title": title},
			map[string]any{"title": title, "year": year}))
		if err != nil {
			return err
		}
	}

	old, err := shamir.Fetch[[]Book](ctx, client, "library", query.From("books").
		Where(query.Field("year").Lt(1900)).
		OrderBy(query.Field("year").Asc()))
	if err != nil {
		return err
	}
	for _, book := range old {
		fmt.Println(book.Year, book.Title)
	}
	return nil
}
