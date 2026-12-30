package migration_test

import (
	"fmt"

	"github.com/shamir-db/shamir-db-go/ddl"
	"github.com/shamir-db/shamir-db-go/migration"
	"github.com/shamir-db/shamir-db-go/query"
	"github.com/shamir-db/shamir-db-go/value"
)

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
