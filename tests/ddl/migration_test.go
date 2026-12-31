package ddl_test

import (
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/shamir-db/shamir-db-go/ddl"
	"github.com/shamir-db/shamir-db-go/migration"
	"github.com/shamir-db/shamir-db-go/query"
)

// everyStep are all operations that may stand in a migration.
func everyStep() []migration.Step {
	return []migration.Step{
		ddl.CreateTable("users").IfNotExists().Retention(ddl.Keep(ddl.MaxVersions(10))),
		ddl.RenameTable("people", "persons").Repo("second"),
		ddl.CreateIndex("users", "by_age", ddl.Functional(age, "length")),
		ddl.RenameIndex("users", "by_age", "age"),
		ddl.ClearTableSchema("users"),
		ddl.AddSchemaRule("users", ddl.Rule(age, ddl.Int).Default(7)).Repo("second"),
		ddl.RemoveSchemaRule("users", city),
		// What a function has by itself may be said.
		ddl.CreateFunction("text/slug", ddl.Source("return 1")).Security(ddl.Invoker).SecretGrants(),
		ddl.RenameFunction("text/a", "text/b"),
		ddl.CheckFunction(ddl.Source("return 1")),
		ddl.AlterFunction("text/slug", ddl.OptimizeNow),
		ddl.CreateValidator("check", ddl.Source("return true")),
		ddl.RenameValidator("a", "b"),
		ddl.UnbindValidator("check", "app", "users"),
	}
}

const everyStepWant = `[
	{"operation": "create_table", "payload": {"create_table": "users", "repo": "main", "if_not_exists": true, "retention": {"max_count": 10}}},
	{"operation": "rename_table", "payload": {"rename_table": "people", "to": "persons", "repo": "second"}},
	{"operation": "create_index", "payload": {
		"create_index": "by_age", "table": "users", "fields": [["age"]], "unique": false, "sorted": false, "repo": "main",
		"index_type": "functional", "functional_op": "length"
	}},
	{"operation": "rename_index", "payload": {"rename_index": "by_age", "to": "age", "table": "users"}},
	{"operation": "set_table_schema", "payload": {"set_table_schema": "users", "repo": "main", "schema": []}},
	{"operation": "add_schema_rule", "payload": {"add_schema_rule": "users", "repo": "second", "rule": {"path": ["age"], "type": "int", "default": 7}}},
	{"operation": "remove_schema_rule", "payload": {"remove_schema_rule": "users", "repo": "main", "path": ["address", "city"]}},
	{"operation": "create_function", "payload": {
		"create_function": "text/slug", "source": "return 1", "replace": false, "security": "invoker", "secret_grants": [], "lang": "shamir"
	}},
	{"operation": "rename_function", "payload": {"rename_function": "text/a", "to": "text/b"}},
	{"operation": "check_function", "payload": {"check_function": {"lang": "shamir", "source": "return 1"}}},
	{"operation": "alter_function", "payload": {"alter_function": "text/slug", "optimize": "now"}},
	{"operation": "create_validator", "payload": {"create_validator": "check", "source": "return true", "replace": false, "lang": "shamir"}},
	{"operation": "rename_validator", "payload": {"rename_validator": "a", "to": "b"}},
	{"operation": "unbind_validator", "payload": {"unbind_validator": "check", "db": "app", "repo": "main", "table": "users"}}
]`

// The checksum of a request is that of Migration.Checksum, which the tests below compare
// with what the other clients have.
func checksumOf(m migration.Migration) string {
	sum, err := m.Checksum()
	if err != nil {
		return err.Error()
	}
	return `{"$bin": "` + base64.RawURLEncoding.EncodeToString(sum[:]) + `"}`
}

func migrationCases() []testCase {
	const target = `"protocol_version": 1, "target": {"database_identity": "` + recordText + `"}`
	zeros := `{"$bin": "` + base64.RawURLEncoding.EncodeToString(make([]byte, 32)) + `"}`
	first := migration.New("m1", 1, "first", everyStep()...).DependsOn("text/slug", "text/trim")
	second := migration.New("m2", 2, "")
	last, _ := first.Checksum()
	return []testCase{
		operation("application_schema_status", migration.Status(recordID),
			`{"application_schema": true, "operation": "application_schema_status", "payload": {`+target+`}}`),
		operation("go: application_schema_plan",
			migration.Plan(recordID, migration.NoneApplied(), first, second), `{
				"application_schema": true,
				"operation": "application_schema_plan",
				"payload": {
					`+target+`,
					"expected_predecessor": {"ordinal": 0, "checksum": `+zeros+`},
					"migrations": [
						{
							"metadata": {"id": "m1", "ordinal": 1, "display_name": "first", "canonical_version": 1},
							"function_dependencies": [{"function": "text/slug", "depends_on": ["text/trim"]}],
							"operations": `+everyStepWant+`,
							"checksum": `+checksumOf(first)+`
						},
						{
							"metadata": {"id": "m2", "ordinal": 2, "display_name": "", "canonical_version": 1},
							"operations": [],
							"checksum": `+checksumOf(second)+`
						}
					]
				}
			}`),
		operation("go: application_schema_apply", migration.Apply(recordID, migration.LastApplied("m1", 1, last), 4, second), `{
			"application_schema": true,
			"operation": "apply_application_schema_migration",
			"payload": {
				`+target+`,
				"expected_predecessor": {"migration_id": "m1", "ordinal": 1, "checksum": `+checksumOf(first)+`},
				"expected_fence_generation": 4,
				"migration": {
					"metadata": {"id": "m2", "ordinal": 2, "display_name": "", "canonical_version": 1},
					"operations": [],
					"checksum": `+checksumOf(second)+`
				}
			}
		}`),
	}
}

// The builders give the checksums that the Rust and the TypeScript client have for the same
// migrations. Those of functions and validators are in package canonical: the shared ones
// are of sources without a language, which no builder makes any more.
func TestChecksumOfMigration(t *testing.T) {
	old := func(parent string) migration.Migration {
		return migration.New("old-001", 1, "old defaults", ddl.CreateTable("old_child").Schema(
			ddl.Rule(query.Field("parent_id"), ddl.Int).ForeignKey(parent, query.Field("id"), ddl.OnDelete(ddl.Cascade)),
			ddl.Rule(query.Field("code"), ddl.String).Unique(),
			ddl.Rule(query.Field("state"), ddl.String).OneOf("open", "closed").Default("open"),
			ddl.Rule(query.Field("extra"), ddl.Map).OneOf(map[string]any{"b": 1, "a": []bool{true}}),
		))
	}
	for _, row := range []struct {
		name string
		m    migration.Migration
		want string
	}{
		{"first of two", migration.New("order-a", 1, "order first",
			ddl.RenameTable("oa", "ob"), ddl.RenameFunction("oa_f", "oa_g"), ddl.UnbindValidator("oa_v", "db", "oa_t"),
		), "67d2f010ee63482657da3d826b22e3b9936c191ba5760745ece0fdc3a89f5115"},
		{"second of two", migration.New("order-b", 2, "order second",
			ddl.UnbindValidator("ob_v", "db", "ob_t"), ddl.RenameFunction("ob_f", "ob_g"), ddl.RenameTable("ob", "oc").Repo("main"),
		), "183f792b9fced8dd569084486157152d32f907313213d33d227b2ccb13535dfc"},
		{"no field", migration.New("field_free", 1, "Field-free create table", ddl.CreateTable("t")),
			"15f5240430dbf153e24a68c09ea137356ec0feed5e4c7fb68180bed2af3736d8"},
		{"defaults", migration.New("old-001", 1, "old defaults",
			ddl.CreateTable("old_items").Schema(
				ddl.Rule(query.Field("title"), ddl.String).Default("untitled"),
				ddl.Rule(query.Field("blob"), ddl.Bytes).Default([]byte{1, 2, 3}),
			),
			ddl.AddSchemaRule("old_items", ddl.Rule(query.Field("tags"), ddl.List).Default([]string{"new", "draft"})),
		), "e4010e14a42358e2a4a5dcd33431bf178651ff0256b7b9bad0eba3f421557b4b"},
		{"before field ids", old("old_parent"), "a671f820c031275b4165bf728d36ca72741661db6ec7f0185efa05a7fd4bde28"},
	} {
		if sum, err := row.m.Checksum(); err != nil || sum.String() != row.want {
			t.Errorf("%s: got %s, %v, want %s", row.name, sum, err, row.want)
		}
	}
	if sum, err := old("other").Checksum(); err != nil || sum.String() == "a671f820c031275b4165bf728d36ca72741661db6ec7f0185efa05a7fd4bde28" {
		t.Errorf("another migration has the same checksum: %s, %v", sum, err)
	}

	// An old migration is compared with the journal, and applied never again.
	sum, _ := old("old_parent").Checksum()
	next := migration.New("next", 2, "", ddl.CreateTable("t"))
	namedText(t, alone(migration.Plan(recordID, migration.LastApplied("old-001", 1, sum), old("old_parent"), next)))
	for _, op := range []migration.Op{
		migration.Plan(recordID, migration.NoneApplied(), old("old_parent"), next),
		migration.Apply(recordID, migration.NoneApplied(), 0, old("old_parent")),
	} {
		if text, err := alone(op).Named(); err == nil {
			t.Errorf("an old migration is applied: %s", text)
		}
	}
}

// Any migration that the database has may be left out: another client may have given it a
// checksum that this one does not make.
func TestPlanWithoutSomeAppliedOnes(t *testing.T) {
	one, three := migration.New("one", 1, ""), migration.New("three", 3, "")
	four, five := migration.New("four", 4, ""), migration.New("five", 5, "")
	sum, _ := three.Checksum()
	for _, row := range []struct {
		given []migration.Migration
		ids   []string
	}{
		{[]migration.Migration{one, three, four}, []string{"one", "three", "four"}},
		{[]migration.Migration{one, four, five}, []string{"one", "four", "five"}},
		{[]migration.Migration{three, four}, []string{"three", "four"}},
		{[]migration.Migration{four, five}, []string{"four", "five"}},
	} {
		text := namedText(t, alone(migration.Plan(recordID, migration.LastApplied("three", 3, sum), row.given...)))
		for _, id := range row.ids {
			if !strings.Contains(text, `"metadata":{"id":"`+id+`"`) {
				t.Errorf("%v: %s is missing in %s", row.ids, id, text)
			}
		}
	}
}

// What a migration refuses, and where.
func TestRefusalsOfMigration(t *testing.T) {
	step := func(steps ...migration.Step) migration.Migration { return migration.New("m", 1, "", steps...) }
	rule := func(given ddl.FieldRule) migration.Migration {
		return step(ddl.CreateTable("a"), ddl.AddSchemaRule("t", given))
	}
	var nothing *ddl.CreateTableOp
	code := ddl.Source("return 1")
	const needsTag = "the server applies no migration with an operation that needs a confirmation, so send that one alone"
	for name, row := range map[string]struct {
		m    migration.Migration
		want string
	}{
		"empty":      {migration.Migration{}, "query: the migration is empty: it is made by New"},
		"no id":      {migration.New(" ", 1, ""), "query: id: a migration has no id"},
		"no ordinal": {migration.New("m", 0, ""), "query: ordinal: the first migration is 1"},
		"bad name":   {migration.New("m", 1, "\xff"), "query: name: the text is not valid UTF-8"},
		"nil":        {step(nil), "query: step 0: the step is nil"},
		"nil step":   {step(nothing), "query: step 0: the step is nil"},
		"mistake":    {step(ddl.CreateTable("a"), ddl.CreateTable("")), "query: step 1: CreateTable: a table has no name"},
		"empty step": {step(ddl.CreateTableOp{}), "query: step 0: it is empty: a variable of its type was never set"},
		"confirmed":  {step(ddl.CreateFunction("f", code).Confirm()), "query: step 0: a step takes no Confirm, and this one needs none: leave it out"},
		"replaced":   {step(ddl.CreateTable("a"), ddl.CreateFunction("f", code).Replace().Confirm()), "query: step 1: a step takes no Replace: " + needsTag},
		"validator":  {step(ddl.CreateValidator("v", code).Replace()), "query: step 0: a step takes no Replace: " + needsTag},
		"definer":    {step(ddl.CreateFunction("f", code).Security(ddl.Definer)), "query: step 0: a step takes no Security(Definer): " + needsTag},
		"secrets":    {step(ddl.CreateFunction("f", code).SecretGrants("KEY")), "query: step 0: a step takes no SecretGrants: " + needsTag},
		"request id": {step(ddl.RenameIndex("t", "a", "b").RequestID(recordID)),
			"query: step 0: a step takes no RequestID: Status tells what has become of a migration"},
		"scalar": {rule(ddl.Rule(age, ddl.Int).Scalar("a/f")),
			"query: step 1: a migration takes no rule with Scalar or Compare, which depend on more than the field: add it by an AddSchemaRule of its own"},
		"computed": {rule(ddl.Rule(age, ddl.Int).Default(query.Fn("datetime/now"))),
			"query: step 1: the default of a rule in a migration is a constant, not a function or another expression"},
		"null": {rule(ddl.Rule(age, ddl.List).Default([]any{1, nil})),
			"query: step 1: the default of a rule in a migration is not null and has none in its list"},
		"nothing but null": {rule(ddl.Rule(age, ddl.Int).Nullable().Default(nil)),
			"query: step 1: the default of a rule in a migration is not null and has none in its list"},
		"large": {rule(ddl.Rule(age, ddl.Int).Default(uint64(1 << 63))),
			"query: step 1: the value has no form in the checksum of a migration"},
		"dependency":       {step().DependsOn(""), `query: DependsOn "": a function has no name`},
		"dependency twice": {step().DependsOn("f").DependsOn("f", "g"), `query: DependsOn "f": the function is given twice: name all others in one call`},
		"function twice":   {step().DependsOn("f", "g", "g"), `query: DependsOn "f": it names a function twice`},
	} {
		sum, err := row.m.Checksum()
		var mistake *query.Error
		if !errors.As(err, &mistake) || err.Error() != row.want || sum != (migration.Checksum{}) {
			t.Errorf("%s:\ngot  %s, %v\nwant %s", name, sum, err, row.want)
		}
	}
	one, two, three := step(), migration.New("two", 2, ""), migration.New("three", 3, "")
	for _, row := range []struct {
		op   migration.Op
		want string
	}{
		{migration.Op{}, "it is empty: a variable of its type was never set"},
		{migration.Plan(recordID, migration.Head{}, one), "Plan: head: it is empty: it is made by NoneApplied or LastApplied"},
		{migration.Plan(recordID, migration.LastApplied("m", 0, migration.Checksum{}), one),
			"Plan: head: the first migration is 1, not 0: NoneApplied is the head without one"},
		{migration.Plan(recordID, migration.LastApplied("", 1, migration.Checksum{}), one), "Plan: head: the last migration has no name"},
		{migration.Plan(recordID, migration.NoneApplied()), "Plan: there is no migration to plan"},
		{migration.Plan(recordID, migration.NoneApplied(), one, three),
			"Plan: migration 1: it is number 3 and follows number 1: the numbers have no gaps"},
		{migration.Plan(recordID, migration.NoneApplied(), one, migration.New("m", 2, "")), "Plan: migration 1: another one has the same id"},
		{migration.Plan(recordID, migration.NoneApplied(), one, migration.Migration{}),
			"Plan: migration 1: the migration is empty: it is made by New"},
		{migration.Plan(recordID, migration.LastApplied("two", 2, migration.Checksum{}), one, two),
			"Plan: the database has all of these migrations already, so there is nothing to plan"},
		{migration.Plan(recordID, migration.LastApplied("m", 1, migration.Checksum{}), three),
			"Plan: migration 0: it is number 3 and follows number 1: the numbers have no gaps"},
		{migration.Plan(recordID, migration.LastApplied("three", 3, migration.Checksum{}), one, migration.New("five", 5, "")),
			"Plan: migration 1: it is number 5 and follows number 3: the numbers have no gaps"},
		{migration.Plan(recordID, migration.LastApplied("three", 3, migration.Checksum{}), three, one, migration.New("four", 4, "")),
			"Plan: migration 1: it is number 1 and stands behind number 3: they are given in their order"},
		{migration.Plan(recordID, migration.NoneApplied(), one, migration.New("other", 1, "")),
			"Plan: migration 1: it is number 1 and stands behind number 1: they are given in their order"},
		{migration.Apply(recordID, migration.NoneApplied(), 0, two), "Apply: next: it is number 2 and cannot follow number 0"},
		{migration.Apply(recordID, migration.NoneApplied(), 0, rule(ddl.Rule(age, ddl.Int).Unique())),
			"Apply: next: step 1: a new migration takes no rule with OneOf, ForeignKey or Unique: add it by an AddSchemaRule of its own"},
		{migration.Apply(recordID, migration.NoneApplied(), 0, step(ddl.CreateIndex("t", "i", ddl.Hash(query.Field("*"))))),
			`next: step 0: CreateIndex "i": field 0: "*" cannot name a field: a name has 1 to 256 bytes, no NUL and is not "*"`},
		{migration.Plan(recordID, migration.NoneApplied(), one, migration.New("n", 2, "", ddl.RemoveSchemaRule("t", query.Field("*")))),
			`migration 1: step 0: RemoveSchemaRule "t": field: "*" cannot name a field: a name has 1 to 256 bytes, no NUL and is not "*"`},
	} {
		_, err := alone(row.op).Named()
		if want := `query: operation "a": ` + row.want; err == nil || err.Error() != want {
			t.Errorf("\ngot  %v\nwant %s", err, want)
		}
	}
	if got := fmt.Sprintf("%v %+v", step(ddl.CreateTable("a").Retention(ddl.Keep(ddl.MaxAge(time.Hour)))), migration.LastApplied("m", 1, migration.Checksum{})); got !=
		`migration.Migration{id "m", 1 steps} migration.Head{id "m"}` {
		t.Errorf("printed as %s", got)
	}
}
