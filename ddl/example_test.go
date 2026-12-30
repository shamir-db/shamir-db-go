package ddl_test

import (
	"fmt"
	"time"

	"github.com/shamir-db/shamir-db-go/ddl"
	"github.com/shamir-db/shamir-db-go/query"
)

// show prints the named form of a batch in the database `shop`.
func show(batch query.Batch) {
	text, err := query.ExecuteRequest("shop", batch).Named()
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println(string(text))
}

// A new database with the repository that its tables will be in. The request goes to a
// database that is there already.
func ExampleCreateDatabase() {
	text, err := query.ExecuteRequest("default", query.NewBatch().Add("db", ddl.CreateDatabase("shop").IfNotExists())).Named()
	fmt.Println(string(text), err)
	show(query.NewBatch().Add("main", ddl.CreateRepo("main").IfNotExists().Durability(ddl.WALCommit(ddl.Synced))))
	// Output:
	// {"op":"execute","query_version":5,"db":"default","batch":{"id":1,"queries":{"db":{"create_db":"shop","if_not_exists":true}}}} <nil>
	// {"op":"execute","query_version":5,"db":"shop","batch":{"id":1,"queries":{"main":{"create_repo":"main","if_not_exists":true,"durability":{"wal_commit":"synced"}}}}}
}

// A table that checks what is written to it.
func ExampleCreateTable() {
	show(query.NewBatch().Add("orders", ddl.CreateTable("orders").Schema(
		ddl.Rule(query.Field("total"), ddl.Int).Required().Min(0),
		ddl.Rule(query.Field("state"), ddl.String).OneOf("open", "paid", "void").Default("open"),
		ddl.Rule(query.Field("created_at"), ddl.Int).AutoNowAdd(),
	)))
	// Output:
	// {"op":"execute","query_version":5,"db":"shop","batch":{"id":1,"queries":{"orders":{"create_table":"orders","repo":"main","schema":[{"path":["total"],"type":"int","required":true,"min":0},{"path":["state"],"type":"string","one_of":["open","paid","void"],"default":"open"},{"path":["created_at"],"type":"int","auto_now_add":true}]}}}}
}

// One user for each address, and an order that the oldest users are read by.
func ExampleCreateIndex() {
	show(query.NewBatch().
		Add("by_email", ddl.CreateIndex("users", "by_email", ddl.Unique(query.Field("email")))).
		Add("by_age", ddl.CreateIndex("users", "by_age", ddl.Sorted(query.Field("age")).Include(query.Field("name")))))
	// Output:
	// {"op":"execute","query_version":5,"db":"shop","batch":{"id":1,"queries":{"by_email":{"create_index":"by_email","table":"users","fields":[["email"]],"unique":true,"sorted":false,"repo":"main"},"by_age":{"create_index":"by_age","table":"users","fields":[["age"]],"unique":false,"sorted":true,"repo":"main","include":[["name"]]}}}}
}

// Documents that are found by their words and by their meaning.
func ExampleCreateIndex_search() {
	show(query.NewBatch().
		Add("words", ddl.CreateIndex("docs", "by_words", ddl.FullText(query.Field("body"), ddl.Stemmed(ddl.English)))).
		Add("meaning", ddl.CreateIndex("docs", "by_meaning", ddl.Vector(query.Field("embedding"), 384, ddl.Cosine))))
	// Output:
	// {"op":"execute","query_version":5,"db":"shop","batch":{"id":1,"queries":{"words":{"create_index":"by_words","table":"docs","fields":[["body"]],"unique":false,"sorted":false,"repo":"main","index_type":"fts","fts_tokenizer":"stemmed_en"},"meaning":{"create_index":"by_meaning","table":"docs","fields":[["embedding"]],"unique":false,"sorted":false,"repo":"main","index_type":"vector","vector_dim":384,"vector_metric":"cosine"}}}}
}

// Orders belong to a user who is there. The rule needs the index on the other side, so it
// waits for it.
func ExampleAddSchemaRule() {
	email := query.Field("email")
	show(query.NewBatch().
		Add("index", ddl.CreateIndex("users", "by_email", ddl.Unique(email)).IfNotExists()).
		Add("rule", ddl.AddSchemaRule("orders", ddl.Rule(query.Field("customer"), ddl.String).Required().ForeignKey("users", email)),
			query.DependsOn("index")))
	// Output:
	// {"op":"execute","query_version":5,"db":"shop","batch":{"id":1,"queries":{"index":{"create_index":"by_email","table":"users","fields":[["email"]],"unique":true,"sorted":false,"repo":"main","if_not_exists":true},"rule":{"add_schema_rule":"orders","repo":"main","rule":{"path":["customer"],"type":"string","required":true,"foreign_key":{"ref_table":"users","ref_field":"email","on_delete":"restrict"}},"after":["index"]}}}}
}

// Without Confirm the request is made all the same, and the server refuses it.
func ExampleDropTable() {
	show(query.NewBatch().Add("drafts", ddl.DropTable("drafts").IfExists().Confirm()))
	// Output:
	// {"op":"execute","query_version":5,"db":"shop","batch":{"id":1,"queries":{"drafts":{"drop_table":"drafts","repo":"main","hmac":"confirm","if_exists":true}}}}
}

// The versions of a month, and always the last one before the present.
func ExampleSetRetention() {
	month := ddl.Keep(ddl.MaxAge(30*24*time.Hour), ddl.MinVersions(1))
	show(query.NewBatch().Add("history", ddl.SetRetention("orders", month).Confirm()))
	// Output:
	// {"op":"execute","query_version":5,"db":"shop","batch":{"id":1,"queries":{"history":{"set_retention":"orders","repo":"main","retention":{"max_age_secs":2592000,"min_count":1},"hmac":"confirm"}}}}
}

// A function in the language of the server.
func ExampleCreateFunction() {
	vat := ddl.Source("@entry scalar vat() -> i64 { return 21; }")
	show(query.NewBatch().Add("vat", ddl.CreateFunction("vat", vat)))
	// Output:
	// {"op":"execute","query_version":5,"db":"shop","batch":{"id":1,"queries":{"vat":{"create_function":"vat","source":"@entry scalar vat() -> i64 { return 21; }","replace":false,"lang":"shamir"}}}}
}

// A module that looks at every new and changed order.
func ExampleBindValidator() {
	// It comes from a file: os.ReadFile("check.wasm").
	module := []byte("\x00asm\x01\x00\x00\x00")
	show(query.NewBatch().
		Add("check", ddl.CreateValidator("check", ddl.Module(module))).
		Add("bind", ddl.BindValidator("check", "shop", "orders", 1000, ddl.Inserts, ddl.Updates, ddl.Upserts), query.DependsOn("check")))
	// Output:
	// {"op":"execute","query_version":5,"db":"shop","batch":{"id":1,"queries":{"check":{"create_validator":"check","wasm":"AGFzbQEAAAA=","replace":false,"lang":"wasm"},"bind":{"bind_validator":"check","db":"shop","repo":"main","table":"orders","ops":["insert","update","upsert"],"priority":1000,"after":["check"]}}}}
}
