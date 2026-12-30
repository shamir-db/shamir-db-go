package migration_test

import (
	"context"
	"errors"
	"fmt"
	"log"
	"time"

	shamir "github.com/shamir-db/shamir-db-go"
	"github.com/shamir-db/shamir-db-go/ddl"
	"github.com/shamir-db/shamir-db-go/migration"
	"github.com/shamir-db/shamir-db-go/query"
	"github.com/shamir-db/shamir-db-go/value"
)

// schema has all migrations of the program. A new one is added at the end, and none is changed.
var schema = migration.NewSet(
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
	case errors.Is(err, migration.ErrAhead):
		log.Fatal("a newer version of this program has changed the database: ", err)
	case errors.As(err, &failure) && failure.Outcome == shamir.OutcomeUnknown:
		log.Fatal("a migration came only half way, and this is why: ", err)
	default:
		log.Fatal(err)
	}
}

// A test of the program finds a mistake in its migrations without a server.
func ExampleSet_Check() {
	broken := migration.NewSet(
		migration.New("users", 1, "", ddl.CreateTable("users")),
		migration.New("invoices", 3, "", ddl.CreateTable("invoices")),
	)
	fmt.Println(schema.Check())
	fmt.Println(broken.Check())
	// Output:
	// <nil>
	// query: migration 1: it is number 3 and stands behind number 1: the numbers have no gaps
}

// The first migration of a program, for a database that has none yet. The identity of the
// database and the number of the fence come from the reply to Status.
func ExampleApply() {
	database, err := value.ParseRecordID("8DfbjXLth7APvt3qQPgtf")
	if err != nil {
		fmt.Println(err)
		return
	}
	first := migration.New("field_free", 1, "Field-free create table", ddl.CreateTable("t"))
	apply := migration.Apply(database, migration.NoneApplied(), 0, first)

	text, err := query.ExecuteRequest("shop", query.NewBatch().Add("first", apply)).Named()
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println(string(text))
	// Output:
	// {"op":"execute","query_version":5,"db":"shop","batch":{"id":1,"queries":{"first":{"application_schema":true,"operation":"apply_application_schema_migration","payload":{"protocol_version":1,"target":{"database_identity":"8DfbjXLth7APvt3qQPgtf"},"expected_predecessor":{"ordinal":0,"checksum":{"$bin":"AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"}},"expected_fence_generation":0,"migration":{"metadata":{"id":"field_free","ordinal":1,"display_name":"Field-free create table","canonical_version":1},"operations":[{"operation":"create_table","payload":{"create_table":"t","repo":"main"}}],"checksum":{"$bin":"FfUkBDDb8VPiSmjAnqE3NW7A_u1eTH-2gYC-0q83Ntg"}}}}}}}
}

// The checksum tells whether the journal of a database has this very migration.
func ExampleMigration_Checksum() {
	first := migration.New("field_free", 1, "Field-free create table", ddl.CreateTable("t"))
	sum, err := first.Checksum()
	fmt.Println(sum, err)
	// Output:
	// 15f5240430dbf153e24a68c09ea137356ec0feed5e4c7fb68180bed2af3736d8 <nil>
}

// An operation that needs a confirmation has no place in a migration.
func ExampleNew() {
	vat := ddl.Source("@entry scalar vat() -> i64 { return 19; }")
	wrong := migration.New("vat", 2, "", ddl.CreateFunction("vat", vat).Replace())
	_, err := wrong.Checksum()
	fmt.Println(err)
	// Output:
	// query: step 0: a step takes no Replace: the server applies no migration with an operation that needs a confirmation, so send that one alone
}
