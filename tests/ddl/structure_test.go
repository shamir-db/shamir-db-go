package ddl_test

import (
	"math"
	"testing"
	"time"

	"github.com/shamir-db/shamir-db-go/ddl"
	"github.com/shamir-db/shamir-db-go/internal/named/draft"
	"github.com/shamir-db/shamir-db-go/query"
	"github.com/shamir-db/shamir-db-go/value"
)

// recordID has the text recordText; incarnation has the same bytes.
var (
	recordID    = value.RecordID{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16}
	incarnation = [16]byte(recordID)
)

const (
	recordText = "8DfbjXLth7APvt3qQPgtf"
	recordBin  = `{"$bin": "AQIDBAUGBwgJCgsMDQ4PEA"}`
)

var (
	age   = query.Field("age")
	name  = query.Field("name")
	email = query.Field("email")
	total = query.Field("total")
	body  = query.Field("body")
	city  = query.Path("address", "city")
)

func catalogueCases() []testCase {
	return []testCase{
		operation("create_db", ddl.CreateDatabase("archive").IfNotExists(), `{"create_db": "archive", "if_not_exists": true}`),
		operation("drop_db", ddl.DropDatabase("archive").Cascade().IfExists().Confirm(),
			`{"drop_db": "archive", "hmac": "confirm", "cascade": true, "if_exists": true}`),
		operation("go: drop_db without a confirmation", ddl.DropDatabase("archive"), `{"drop_db": "archive"}`),
		operation("rename_db", ddl.RenameDatabase("archive", "old"), `{"rename_db": "archive", "to": "old"}`),
		operation("go: create_repo", ddl.CreateRepo("staging").Engine(ddl.InMemory).Tables("users").Tables("orders").IfNotExists().
			Durability(ddl.WALCommit(ddl.Synced), ddl.WALMaxBytes(4096)).
			Durability(ddl.OnWALExceeded(ddl.DeclareGap), ddl.ReplicationServe(ddl.ServeReseed)), `{
				"create_repo": "staging",
				"engine": "in_memory",
				"tables": ["users", "orders"],
				"if_not_exists": true,
				"durability": {
					"wal_commit": "synced",
					"wal_retention_max_bytes": 4096,
					"on_wal_retention_exceeded": "declare_gap",
					"replication_serve": "completed_reseed"
				}
			}`),
		operation("create_repo with the defaults", ddl.CreateRepo("staging"), `{"create_repo": "staging"}`),
		operation("go: create_repo in each engine", query.SubBatch(query.NewBatch().
			Add("a", ddl.CreateRepo("a").Engine(ddl.Fjall)).Add("b", ddl.CreateRepo("b").Engine(ddl.Hybrid))), `{"batch": {"id": 1, "queries": {
				"a": {"create_repo": "a", "engine": "fjall"},
				"b": {"create_repo": "b", "engine": "hybrid"}
			}}}`),
		operation("drop_repo", ddl.DropRepo("staging").IfExists().Confirm(), `{"drop_repo": "staging", "hmac": "confirm", "if_exists": true}`),
		operation("go: drop_repo with its tables", ddl.DropRepo("staging").Cascade(), `{"drop_repo": "staging", "cascade": true}`),
		operation("rename_repo", ddl.RenameRepo("staging", "preview"), `{"rename_repo": "staging", "to": "preview"}`),
		operation("alter_repo", ddl.AlterRepo("main",
			ddl.WALCommit(ddl.Buffered), ddl.OnWALExceeded(ddl.RefuseWrites), ddl.ReplicationServe(ddl.ServeDurable),
			ddl.ChangelogMaxAge(time.Hour), ddl.ChangelogMaxBytes(1<<63)), `{
				"alter_repo": "main",
				"durability": {
					"wal_commit": "buffered",
					"on_wal_retention_exceeded": "refuse_writes",
					"replication_serve": "durable",
					"changelog_retention_max_age_secs": 3600,
					"changelog_retention_max_bytes": {"$u64": "9223372036854775808"}
				}
			}`),
		operation("describe_repo", ddl.DescribeRepo("main"), `{"describe_repo": "main"}`),
		operation("create_table", ddl.CreateTable("users").IfNotExists().Retention(ddl.Keep(ddl.MaxVersions(10))).
			Schema(ddl.Rule(email, ddl.String).Required().MaxLen(255)), `{
				"create_table": "users",
				"repo": "main",
				"if_not_exists": true,
				"retention": {"max_count": 10},
				"schema": [{"path": ["email"], "type": "string", "required": true, "max_len": 255}]
			}`),
		operation("create_table without a schema", ddl.CreateTable("users").Repo("second"), `{"create_table": "users", "repo": "second"}`),
		operation("go: create_table with rules one by one", ddl.CreateTable("users").
			Schema(ddl.Rule(name, ddl.String)).Schema(ddl.Rule(age, ddl.Int)).Retention(ddl.KeepAll()), `{
				"create_table": "users",
				"repo": "main",
				"retention": {},
				"schema": [{"path": ["name"], "type": "string"}, {"path": ["age"], "type": "int"}]
			}`),
		operation("drop_table", ddl.DropTable("users").Repo("second").Cascade().Confirm(),
			`{"drop_table": "users", "repo": "second", "hmac": "confirm", "cascade": true}`),
		operation("go: drop_table that may be missing", ddl.DropTable("users").IfExists(),
			`{"drop_table": "users", "repo": "main", "if_exists": true}`),
		operation("rename_table", ddl.RenameTable("users", "people").Repo("main"), `{"rename_table": "users", "to": "people", "repo": "main"}`),
		operation("rename_table without a repository", ddl.RenameTable("users", "people"), `{"rename_table": "users", "to": "people"}`),
		operation("describe_table", ddl.DescribeTable("users"), `{"describe_table": "users", "repo": "main"}`),
		operation("set_buffer_config", ddl.SetBufferConfig("users", ddl.MaxBytes(4096), ddl.MaxEntries(32), ddl.TTL(time.Second)), `{
			"set_buffer_config": "users",
			"repo": "main",
			"config": {"max_bytes": 4096, "max_entries": 32, "ttl_ms": 1000}
		}`),
		operation("go: set_buffer_config to nothing", ddl.SetBufferConfig("users", ddl.NoTTL(), ddl.MaxEntries(0), ddl.MaxBytes(0)).Repo("second"),
			`{"set_buffer_config": "users", "repo": "second", "config": {"max_bytes": 0, "max_entries": 0}}`),
		operation("get_buffer_config", ddl.GetBufferConfig("users"), `{"get_buffer_config": "users", "repo": "main"}`),
		operation("alter_buffer_config", ddl.AlterBufferConfig("users", ddl.MaxEntries(64), ddl.NoTTL()),
			`{"alter_buffer_config": "users", "repo": "main", "patch": {"max_entries": 64, "ttl_ms": null}}`),
		operation("alter_buffer_config of one member", ddl.AlterBufferConfig("users", ddl.MaxBytes(8192)),
			`{"alter_buffer_config": "users", "repo": "main", "patch": {"max_bytes": 8192}}`),
		operation("go: alter_buffer_config of the life", ddl.AlterBufferConfig("users", ddl.NoTTL(), ddl.TTL(time.Minute)),
			`{"alter_buffer_config": "users", "repo": "main", "patch": {"ttl_ms": 60000}}`),
	}
}

func listCases() []testCase {
	return []testCase{
		operation("list_databases", ddl.ListDatabases(), `{"list": "databases"}`),
		operation("list_repos", ddl.ListRepos(), `{"list": "repos"}`),
		operation("list_tables", ddl.ListTables().Repo("second"), `{"list": "tables", "repo": "second"}`),
		operation("list_indexes", ddl.ListIndexes("users"), `{"list": "indexes", "table": "users", "repo": "main"}`),
		operation("list_functions", ddl.ListFunctionsIn("reports"), `{"list": "functions", "folder": "reports"}`),
		operation("list_functions of every folder", ddl.ListFunctions(), `{"list": "functions"}`),
		operation("list_validators of the server", ddl.ListValidators(), `{"list": "validators"}`),
		operation("list_function_folders", ddl.ListFunctionFoldersIn("reports"), `{"list": "function_folders", "parent": "reports"}`),
		operation("go: list_function_folders of the server", ddl.ListFunctionFolders(), `{"list": "function_folders"}`),
	}
}

// index is a case of an index `i` of the table `t`; want are the members of its kind.
func index(name string, kind ddl.IndexKind, want string) testCase {
	return operation(name, ddl.CreateIndex("t", "i", kind), `{"create_index": "i", "table": "t", `+want+`}`)
}

// otherRepoCases are the operations that no case above asks of another repository.
func otherRepoCases() []testCase {
	return []testCase{
		operation("go: describe_table in another repository", ddl.DescribeTable("users").Repo("second"), `{"describe_table": "users", "repo": "second"}`),
		operation("go: get_table_schema in another repository", ddl.GetTableSchema("users").Repo("second"),
			`{"get_table_schema": "users", "repo": "second"}`),
		operation("go: get_buffer_config in another repository", ddl.GetBufferConfig("users").Repo("second"),
			`{"get_buffer_config": "users", "repo": "second"}`),
		operation("go: alter_buffer_config in another repository", ddl.AlterBufferConfig("users", ddl.MaxBytes(1)).Repo("second"),
			`{"alter_buffer_config": "users", "repo": "second", "patch": {"max_bytes": 1}}`),
		operation("go: list_indexes in another repository", ddl.ListIndexes("users").Repo("second"),
			`{"list": "indexes", "table": "users", "repo": "second"}`),
		operation("go: list_tables of the main repository", ddl.ListTables(), `{"list": "tables", "repo": "main"}`),
		operation("go: rename_index in another repository", ddl.RenameIndex("users", "a", "b").Repo("second"),
			`{"rename_index": "a", "to": "b", "table": "users", "repo": "second"}`),
		operation("go: list_validators in another repository", ddl.ListValidatorsOf("app", "users").Repo("second"),
			`{"list_validators": "users", "db": "app", "repo": "second"}`),
		operation("go: changes_since in another repository", ddl.ChangesSince(0).Repo("second"), `{"changes_since": 0, "repo": "second"}`),
	}
}

func indexCases() []testCase {
	return []testCase{
		operation("create_index", ddl.CreateIndex("users", "by_city", ddl.Unique(city, email)), `{
			"create_index": "by_city",
			"table": "users",
			"fields": [["address", "city"], ["email"]],
			"unique": true,
			"sorted": false,
			"repo": "main"
		}`),
		operation("go: create_index on a function", ddl.CreateIndex("orders", "by_total", ddl.Functional(total, "lower")).Repo("second").IfNotExists(), `{
			"create_index": "by_total",
			"table": "orders",
			"fields": [["total"]],
			"unique": false,
			"sorted": false,
			"repo": "second",
			"index_type": "functional",
			"functional_op": "lower",
			"if_not_exists": true
		}`),
		operation("create_index for vectors",
			ddl.CreateIndex("notes", "by_embedding", ddl.Vector(query.Field("embedding"), 3, ddl.Cosine).Quantized(ddl.SQ8)), `{
				"create_index": "by_embedding",
				"table": "notes",
				"fields": [["embedding"]],
				"unique": false,
				"sorted": false,
				"repo": "main",
				"index_type": "vector",
				"vector_dim": 3,
				"vector_metric": "cosine",
				"vector_quantization": "sq8"
			}`),
		index("go: create_index for words", ddl.FullText(body, ddl.Unicode),
			`"fields": [["body"]], "unique": false, "sorted": false, "repo": "main", "index_type": "fts", "fts_tokenizer": "unicode"`),
		operation("create_index with more fields", ddl.CreateIndex("users", "by_age", ddl.Sorted(age).Include(name, city)), `{
			"create_index": "by_age",
			"table": "users",
			"fields": [["age"]],
			"unique": false,
			"sorted": true,
			"repo": "main",
			"include": [["name"], ["address", "city"]]
		}`),
		index("go: create_index of equal values", ddl.Hash(name, age), `"fields": [["name"], ["age"]], "unique": false, "sorted": false, "repo": "main"`),
		index("go: create_index of an order", ddl.Sorted(age), `"fields": [["age"]], "unique": false, "sorted": true, "repo": "main"`),
		index("go: create_index of words at spaces", ddl.FullText(body, ddl.Whitespace),
			`"fields": [["body"]], "unique": false, "sorted": false, "repo": "main", "index_type": "fts", "fts_tokenizer": "whitespace"`),
		index("go: create_index of parts of words", ddl.FullText(body, ddl.Ngram(3)),
			`"fields": [["body"]], "unique": false, "sorted": false, "repo": "main", "index_type": "fts", "fts_tokenizer": "ngram3"`),
		index("go: create_index of stems", ddl.FullText(body, ddl.Stemmed(ddl.English)),
			`"fields": [["body"]], "unique": false, "sorted": false, "repo": "main", "index_type": "fts", "fts_tokenizer": "stemmed_en"`),
		index("go: create_index of stems by the name of the language", ddl.FullText(body, ddl.Stemmed("german")),
			`"fields": [["body"]], "unique": false, "sorted": false, "repo": "main", "index_type": "fts", "fts_tokenizer": "stemmed_german"`),
		index("go: create_index for vectors as they are", ddl.Vector(body, 384, ddl.L2),
			`"fields": [["body"]], "unique": false, "sorted": false, "repo": "main", "index_type": "vector", "vector_dim": 384, "vector_metric": "l2"`),
		index("go: create_index for products of vectors", ddl.Vector(body, 2, ddl.Dot),
			`"fields": [["body"]], "unique": false, "sorted": false, "repo": "main", "index_type": "vector", "vector_dim": 2, "vector_metric": "dot"`),
		operation("drop_index", ddl.DropIndex("users", "by_city").IfExists().RequestID(recordID).Confirm(), `{
			"drop_index": "by_city",
			"table": "users",
			"repo": "main",
			"hmac": "confirm",
			"if_exists": true,
			"request_id": "`+recordText+`"
		}`),
		operation("go: drop_index in another repository", ddl.DropIndex("users", "by_city").Repo("second"),
			`{"drop_index": "by_city", "table": "users", "repo": "second"}`),
		operation("rename_index", ddl.RenameIndex("users", "by_city", "city").Repo("main").IfExists().RequestID(recordID), `{
			"rename_index": "by_city",
			"to": "city",
			"table": "users",
			"repo": "main",
			"if_exists": true,
			"request_id": "`+recordText+`"
		}`),
		operation("go: rename_index without a repository", ddl.RenameIndex("users", "by_city", "city"),
			`{"rename_index": "by_city", "to": "city", "table": "users"}`),
	}
}

// The wire knows every language that has a constant.
func TestEveryLanguage(t *testing.T) {
	for _, language := range []ddl.Language{
		ddl.Arabic, ddl.Danish, ddl.Dutch, ddl.English, ddl.Finnish, ddl.French, ddl.German, ddl.Greek, ddl.Hungarian, ddl.Italian,
		ddl.Norwegian, ddl.Portuguese, ddl.Romanian, ddl.Russian, ddl.Spanish, ddl.Swedish, ddl.Tamil, ddl.Turkish,
	} {
		lower(t, alone(ddl.CreateIndex("t", "i", ddl.FullText(body, ddl.Stemmed(language)))))
	}
}

// rule is a case of AddSchemaRule for the table `t`; want is the rule.
func rule(name string, given ddl.FieldRule, want string) testCase {
	return operation(name, ddl.AddSchemaRule("t", given), `{"add_schema_rule": "t", "repo": "main", "rule": `+want+`}`)
}

func schemaCases() []testCase {
	state := query.Field("state")
	return []testCase{
		operation("set_table_schema", ddl.SetTableSchema("users",
			ddl.Rule(email, ddl.String).Required().MinLen(3),
			ddl.Rule(query.Field("tags"), ddl.List).ArrayOf(ddl.String).Len(3).Scalar("text/known"),
		).ExpectedVersion(3), `{
			"set_table_schema": "users",
			"repo": "main",
			"schema": [
				{"path": ["email"], "type": "string", "required": true, "min_len": 3},
				{"path": ["tags"], "type": "list", "len": 3, "array_of": "string", "scalar": "text/known"}
			],
			"expected_version": 3
		}`),
		operation("go: set_table_schema to nothing", ddl.ClearTableSchema("users").Repo("second"),
			`{"set_table_schema": "users", "repo": "second", "schema": []}`),
		refusedByServer("only a text can be an email", operation("add_schema_rule", ddl.AddSchemaRule("users",
			ddl.Rule(query.Path("address", "zip"), ddl.Int).
				Nullable().Unsigned().Min(0).MaxFloat(99999.5).
				OneOf(1, "x", map[string]any{"city": "Z"}).
				Default(7).TextFormat(ddl.Email).Compare(ddl.GreaterOrEqual, total).
				ForeignKey("cities", query.Field("id"), ddl.OnDelete(ddl.Cascade), ddl.OnUpdate(ddl.SetNull)).
				Unique().AutoNowAdd()), `{
			"add_schema_rule": "users",
			"repo": "main",
			"rule": {
				"path": ["address", "zip"],
				"type": "int",
				"nullable": true,
				"unsigned": true,
				"min": 0,
				"max": 99999.5,
				"one_of": [1, "x", {"city": "Z"}],
				"default": 7,
				"format": "email",
				"compare": {"other": ["total"], "op": ">="},
				"foreign_key": {"ref_table": "cities", "ref_field": "id", "on_delete": "cascade", "on_update": "set_null"},
				"unique": true,
				"auto_now_add": true
			}
		}`)),
		operation("go: add_schema_rule with a computed default", ddl.AddSchemaRule("users",
			ddl.Rule(query.Field("created_at"), ddl.Int).Default(query.Fn("datetime/now")).AutoNow().ForeignKey("days", query.Field("id"))), `{
			"add_schema_rule": "users",
			"repo": "main",
			"rule": {
				"path": ["created_at"],
				"type": "int",
				"default": {"$fn": "datetime/now"},
				"foreign_key": {"ref_table": "days", "ref_field": "id", "on_delete": "restrict"},
				"auto_now": true
			}
		}`),
		operation("add_schema_rule with the default null", ddl.AddSchemaRule("users", ddl.Rule(query.Field("score"), ddl.Any).Nullable().Default(nil)),
			`{"add_schema_rule": "users", "repo": "main", "rule": {"path": ["score"], "type": "any", "nullable": true, "default": null}}`),
		operation("add_schema_rule without an action", ddl.AddSchemaRule("users",
			ddl.Rule(total, ddl.Any).ForeignKey("totals", query.Field("id"), ddl.OnDelete(ddl.NoAction))), `{
			"add_schema_rule": "users",
			"repo": "main",
			"rule": {
				"path": ["total"],
				"type": "any",
				"foreign_key": {"ref_table": "totals", "ref_field": "id", "on_delete": "no_action"}
			}
		}`),
		rule("go: add_schema_rule with functions in its default",
			ddl.Rule(name, ddl.Any).Default(query.Fn("strings/concat", "a", 1, query.Fn("strings/upper", nil))),
			`{"path": ["name"], "type": "any", "default":
				{"$fn": {"name": "strings/concat", "args": ["a", 1, {"$fn": {"name": "strings/upper", "args": [null]}}]}}}`),
		rule("go: add_schema_rule with a list of constants as its default", ddl.Rule(name, ddl.List).Default([]any{nil, []int{1}, query.Literal("c")}),
			`{"path": ["name"], "type": "list", "default": [null, [1], "c"]}`),
		rule("go: add_schema_rule with whole floats", ddl.Rule(total, ddl.Float).MinFloat(math.Copysign(0, -1)).MaxFloat(1),
			`{"path": ["total"], "type": "f64", "min": {"$f64": "-0"}, "max": {"$f64": "1"}}`),
		rule("go: add_schema_rule with one value and one length", ddl.Rule(total, ddl.Any).Min(5).MaxFloat(5).MinLen(2).MaxLen(2),
			`{"path": ["total"], "type": "any", "min": 5, "max": {"$f64": "5"}, "max_len": 2, "min_len": 2}`),
		rule("go: add_schema_rule whose bounds were wrong for a while", ddl.Rule(age, ddl.Int).Min(9).Max(1).Max(10),
			`{"path": ["age"], "type": "int", "min": 9, "max": 10}`),
		rule("go: add_schema_rule with integers", ddl.Rule(age, ddl.Int).Min(math.MinInt64).Max(150),
			`{"path": ["age"], "type": "int", "min": {"$i64": "-9223372036854775808"}, "max": 150}`),
		rule("go: add_schema_rule with defaults of data", ddl.Rule(body, ddl.List).Default([]string{"a", "b"}).OneOf([]string{"a"}, []int{1}),
			`{"path": ["body"], "type": "list", "one_of": [["a"], [1]], "default": ["a", "b"]}`),
		rule("go: add_schema_rule given twice", ddl.Rule(age, ddl.Int).Min(1).Min(2).ForeignKey("a", name).ForeignKey("b", name, nil),
			`{"path": ["age"], "type": "int", "min": 2, "foreign_key": {"ref_table": "b", "ref_field": "name", "on_delete": "restrict"}}`),
		operation("go: set_table_schema with every type", ddl.SetTableSchema("t",
			ddl.Rule(state, ddl.Bool), ddl.Rule(state, ddl.Bytes), ddl.Rule(state, ddl.Map), ddl.Rule(state, ddl.Null),
		), `{
			"set_table_schema": "t",
			"repo": "main",
			"schema": [
				{"path": ["state"], "type": "bool"}, {"path": ["state"], "type": "bin"}, {"path": ["state"], "type": "map"}, {"path": ["state"], "type": "null"}
			]
		}`),
		operation("go: set_table_schema with every form and comparison", ddl.SetTableSchema("t",
			ddl.Rule(state, ddl.String).TextFormat(ddl.URL).Compare(ddl.Less, name),
			ddl.Rule(state, ddl.String).TextFormat(ddl.UUID).Compare(ddl.LessOrEqual, name),
			ddl.Rule(state, ddl.String).TextFormat(ddl.Date).Compare(ddl.Equal, name),
			ddl.Rule(state, ddl.String).Compare(ddl.NotEqual, city),
			ddl.Rule(state, ddl.String).Compare(ddl.Greater, name),
		), `{
			"set_table_schema": "t",
			"repo": "main",
			"schema": [
				{"path": ["state"], "type": "string", "format": "url", "compare": {"other": ["name"], "op": "<"}},
				{"path": ["state"], "type": "string", "format": "uuid", "compare": {"other": ["name"], "op": "<="}},
				{"path": ["state"], "type": "string", "format": "date", "compare": {"other": ["name"], "op": "=="}},
				{"path": ["state"], "type": "string", "compare": {"other": ["address", "city"], "op": "!="}},
				{"path": ["state"], "type": "string", "compare": {"other": ["name"], "op": ">"}}
			]
		}`),
		operation("go: add_schema_rule in another repository", ddl.AddSchemaRule("users", ddl.Rule(age, ddl.Int)).Repo("second"),
			`{"add_schema_rule": "users", "repo": "second", "rule": {"path": ["age"], "type": "int"}}`),
		operation("remove_schema_rule", ddl.RemoveSchemaRule("users", city).Repo("second"),
			`{"remove_schema_rule": "users", "repo": "second", "path": ["address", "city"]}`),
		operation("get_table_schema", ddl.GetTableSchema("users"), `{"get_table_schema": "users", "repo": "main"}`),
	}
}

func codeCases() []testCase {
	source := ddl.Source("return 1")
	// The first bytes of every module.
	module := ddl.Module([]byte("\x00asm"))
	return []testCase{
		operation("create_function", ddl.CreateFunction("text/slug", source).Optimize(ddl.OptimizeNow).Replace().
			Visibility(ddl.Public).Security(ddl.Definer).SecretGrants("key").NetGrants("example.com").Confirm(), `{
			"create_function": "text/slug",
			"source": "return 1",
			"replace": true,
			"visibility": "public",
			"security": "definer",
			"secret_grants": ["key"],
			"net_grants": ["example.com"],
			"lang": "shamir",
			"optimize": "now",
			"hmac": "confirm"
		}`),
		operation("create_function from a module", ddl.CreateFunction("text/slug", module),
			`{"create_function": "text/slug", "wasm": "AGFzbQ==", "replace": false, "lang": "wasm"}`),
		operation("go: create_function as it is by itself", ddl.CreateFunction("text/slug", source).
			Visibility(ddl.Private).Security(ddl.Invoker).SecretGrants().NetGrants("a").NetGrants("b"), `{
			"create_function": "text/slug",
			"source": "return 1",
			"replace": false,
			"visibility": "private",
			"security": "invoker",
			"secret_grants": [],
			"net_grants": ["a", "b"],
			"lang": "shamir"
		}`),
		operation("drop_function", ddl.DropFunction("text/slug").IfExists().Confirm(), `{"drop_function": "text/slug", "if_exists": true, "hmac": "confirm"}`),
		operation("rename_function", ddl.RenameFunction("text/slug", "text/slug2"), `{"rename_function": "text/slug", "to": "text/slug2"}`),
		operation("describe_function", ddl.DescribeFunction("text/slug"), `{"describe_function": "text/slug"}`),
		operation("export_function", ddl.ExportFunction("text/slug"), `{"export_function": "text/slug"}`),
		operation("check_function", ddl.CheckFunction(source).Optimize(ddl.OptimizeAuto),
			`{"check_function": {"lang": "shamir", "source": "return 1", "optimize": "auto"}}`),
		operation("go: check_function of a module", ddl.CheckFunction(module), `{"check_function": {"lang": "wasm", "wasm": "AGFzbQ=="}}`),
		operation("alter_function", ddl.AlterFunction("text/slug", ddl.OptimizeNever), `{"alter_function": "text/slug", "optimize": "never"}`),
		operation("create_function_folder", ddl.CreateFunctionFolder("reports/daily"), `{"create_function_folder": ["reports", "daily"]}`),
		operation("rename_function_folder", ddl.RenameFunctionFolder("reports/daily", "reports/old"),
			`{"rename_function_folder": ["reports", "daily"], "to": ["reports", "old"]}`),
		operation("create_validator", ddl.CreateValidator("check", ddl.Source("return true")).Replace().Confirm(),
			`{"create_validator": "check", "source": "return true", "replace": true, "hmac": "confirm", "lang": "shamir"}`),
		operation("go: create_validator from a module", ddl.CreateValidator("check", module),
			`{"create_validator": "check", "wasm": "AGFzbQ==", "replace": false, "lang": "wasm"}`),
		operation("drop_validator", ddl.DropValidator("check").IfExists().Confirm(), `{"drop_validator": "check", "if_exists": true, "hmac": "confirm"}`),
		operation("rename_validator", ddl.RenameValidator("check", "check2"), `{"rename_validator": "check", "to": "check2"}`),
		operation("bind_validator", ddl.BindValidator("check", "app", "users", 1600, ddl.Inserts, ddl.Updates, ddl.Upserts, ddl.Deletes), `{
			"bind_validator": "check",
			"db": "app",
			"repo": "main",
			"table": "users",
			"ops": ["insert", "update", "upsert", "delete"],
			"priority": 1600
		}`),
		operation("go: bind_validator in another repository", ddl.BindValidator("check", "app", "users", 9999, ddl.Deletes).Repo("second"),
			`{"bind_validator": "check", "db": "app", "repo": "second", "table": "users", "ops": ["delete"], "priority": 9999}`),
		operation("unbind_validator", ddl.UnbindValidator("check", "app", "users"),
			`{"unbind_validator": "check", "db": "app", "repo": "main", "table": "users"}`),
		operation("go: unbind_validator in another repository", ddl.UnbindValidator("check", "app", "users").Repo("second"),
			`{"unbind_validator": "check", "db": "app", "repo": "second", "table": "users"}`),
		operation("list_validators", ddl.ListValidatorsOf("app", "users"), `{"list_validators": "users", "db": "app", "repo": "main"}`),
	}
}

func historyCases() []testCase {
	return []testCase{
		operation("interner_dump", draft.DumpNamesSince("main", 2, incarnation),
			`{"interner_dump": "main", "since": 2, "incarnation": `+recordBin+`}`),
		operation("interner_dump of everything", draft.DumpNames("main"), `{"interner_dump": "main"}`),
		operation("interner_touch", draft.TouchNames("main", incarnation, "age"), `{"interner_touch": "main", "names": ["age"], "incarnation": `+recordBin+`}`),
		operation("go: interner_touch in another repository", draft.TouchNames("second", incarnation, "age", "name"),
			`{"interner_touch": "second", "names": ["age", "name"], "incarnation": `+recordBin+`}`),
		operation("purge_history", ddl.PurgeHistoryOlderThan("users", time.Hour).Confirm(),
			`{"purge_history": "users", "repo": "main", "scope": {"older_than_age": {"age_secs": 3600}}, "hmac": "confirm"}`),
		operation("purge_history before a time", ddl.PurgeHistoryBefore("users", time.UnixMilli(1_700_000_000_000)).Confirm(),
			`{"purge_history": "users", "repo": "main", "scope": {"older_than": {"timestamp": 1700000000000}}, "hmac": "confirm"}`),
		operation("go: purge_history before a time with a fraction", ddl.PurgeHistoryBefore("users", time.UnixMilli(1_700_000_000_000).Add(999_999)),
			`{"purge_history": "users", "repo": "main", "scope": {"older_than": {"timestamp": 1700000000000}}}`),
		operation("go: purge_history of everything", ddl.PurgeAllHistory("users").Repo("second"),
			`{"purge_history": "users", "repo": "second", "scope": {"older_than_age": {"age_secs": 0}}}`),
		operation("go: set_retention", ddl.SetRetention("users",
			ddl.Keep(ddl.MaxAge(30*24*time.Hour), ddl.MinVersions(1), ddl.MaxVersions(5))).Repo("second").Confirm(), `{
			"set_retention": "users",
			"repo": "second",
			"retention": {"max_age_secs": 2592000, "max_count": 5, "min_count": 1},
			"hmac": "confirm"
		}`),
		operation("set_retention to the present only", ddl.SetRetention("users", ddl.KeepCurrent()).Confirm(),
			`{"set_retention": "users", "repo": "main", "retention": {"max_count": 0}, "hmac": "confirm"}`),
		operation("go: set_retention to everything", ddl.SetRetention("users", ddl.KeepAll()),
			`{"set_retention": "users", "repo": "main", "retention": {}}`),
		operation("changes_since", ddl.ChangesSince(7).Limit(25).Incarnations(),
			`{"changes_since": 7, "repo": "main", "limit": 25, "incarnations": true}`),
		refusedByServer("nothing can come after the greatest version", operation("changes_since the last version",
			ddl.ChangesSince(math.MaxUint64).Repo("main"), `{"changes_since": {"$u64": "18446744073709551615"}, "repo": "main"}`)),
	}
}
