package migrate_test

import (
	"context"
	"errors"
	"fmt"
	"log"
	"time"

	shamir "github.com/shamir-db/shamir-db-go"
	"github.com/shamir-db/shamir-db-go/ddl"
	"github.com/shamir-db/shamir-db-go/migrate"
	"github.com/shamir-db/shamir-db-go/migration"
	"github.com/shamir-db/shamir-db-go/query"
)

// schema has all migrations of the program. A new one is added at the end, and none is changed.
var schema = migrate.NewSet(
	migration.New("users", 1, "the accounts",
		ddl.CreateTable("users"),
		ddl.CreateIndex("users", "by_email", ddl.Unique(query.Field("email")))),
	migration.New("orders", 2, "", ddl.CreateTable("orders")),
)

// The start of a program: whatever its database lacks is applied, in every copy of the program.
func ExampleSet_Up() {
	var client *shamir.Client // of shamir.Open
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()

	applied, err := schema.Up(ctx, client, "shop")
	for _, one := range applied {
		log.Printf("the database has the migration %s now", one.ID)
	}
	var failure *shamir.Error
	switch {
	case err == nil:
	case errors.Is(err, migrate.ErrAhead):
		log.Fatal("a newer version of this program has changed the database: ", err)
	case errors.As(err, &failure) && failure.Outcome == shamir.OutcomeUnknown:
		log.Fatal("a migration came only half way, and this is why: ", err)
	default:
		log.Fatal(err)
	}
}

// A test of the program finds a mistake in its migrations without a server.
func ExampleSet_Check() {
	broken := migrate.NewSet(
		migration.New("users", 1, "", ddl.CreateTable("users")),
		migration.New("invoices", 3, "", ddl.CreateTable("invoices")),
	)
	fmt.Println(schema.Check())
	fmt.Println(broken.Check())
	// Output:
	// <nil>
	// query: migration 1: it is number 3 and stands behind number 1: the numbers have no gaps
}
