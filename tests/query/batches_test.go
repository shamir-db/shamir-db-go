package query_test

import (
	"math"
	"time"

	"github.com/shamir-db/shamir-db-go/query"
)

// same is the condition that a number is equal to itself.
func same(number string) string {
	return `{"op": "value_compare", "left": ` + number + `, "cmp": "eq", "right": ` + number + `}`
}

func batchCases() []testCase {
	base := query.NewBatch().Add("a", query.Insert("users", ada))
	option := func(name string, body query.Batch, want string) testCase {
		return batch(name, body, `{"id": 1, "queries": {"a": `+insertAda+`}, `+want+`}`)
	}
	body := func(text string) query.InsertOp { return query.Insert("users", map[string]any{"body": text}) }
	return []testCase{
		batch("batch with a name and an id of text", base.TextID("read-1").Name("nightly"),
			`{"id": "read-1", "queries": {"a": `+insertAda+`}, "name": "nightly"}`),
		batch("batch with the greatest id", base.ID(math.MaxUint64), `{"id": {"$u64": "18446744073709551615"}, "queries": {"a": `+insertAda+`}}`),
		option("batch transactional", base.Transactional(), `"transactional": true`),
		option("batch snapshot", base.Isolation(query.Snapshot), `"transactional": true, "isolation": "snapshot"`),
		option("batch serializable", base.Isolation(query.Serializable), `"transactional": true, "isolation": "serializable"`),
		option("batch pessimistic", base.Isolation(query.Pessimistic), `"transactional": true, "isolation": "pessimistic"`),
		option("batch buffered", base.Durability(query.Buffered), `"durability": "buffered"`),
		option("batch synced", base.Durability(query.Synced), `"durability": "synced"`),
		option("go: transaction with sync indexes", base.Transactional().IndexVisibility(query.IndexSync),
			`"transactional": true, "index_visibility": "sync"`),
		option("go: transaction with async indexes", base.IndexVisibility(query.IndexAsync).Transactional(),
			`"transactional": true, "index_visibility": "async"`),
		option("batch that waits", base.WaitVisibleFor(250*time.Millisecond), `"visibility_wait": {"mode": "bounded", "timeout_ms": 250}`),
		option("go: batch that waits as long as it takes", base.WaitVisible(), `"visibility_wait": {"mode": "strict"}`),
		option("batch that returns nothing by itself", base.ReturnAll(false), `"return_all": false`),
		option("go: batch that returns everything", base.ReturnAll(true), `"return_all": true`),
		batch("batch that returns one result", base.Add("b", query.Insert("users", ada)).ReturnOnly("@b"),
			`{"id": 1, "queries": {"a": `+insertAda+`, "b": `+insertAda+`}, "return_only": ["@b"]}`),
		option("batch with limits", base.Limits(query.MaxQueries(20), query.MaxOffset(7)), `"limits": {
			"max_queries": 20,
			"max_dependency_depth": 10,
			"max_execution_time_secs": 30,
			"max_result_size": 10485760,
			"max_nesting_depth": 4,
			"max_iterations": 1000,
			"max_offset": 7
		}`),
		option("go: batch with all limits", base.
			Limits(query.MaxQueries(1), query.MaxDependencyDepth(2), query.MaxExecutionTime(3*time.Second), query.MaxResultSize(4)).
			Limits(query.MaxNestingDepth(0), query.MaxIterations(5), query.MaxTotalQueries(6), query.MaxTotalWork(7)).
			Limits(query.MaxPageSize(8), query.MaxOffset(9)), `"limits": {
			"max_queries": 1,
			"max_dependency_depth": 2,
			"max_execution_time_secs": 3,
			"max_result_size": 4,
			"max_nesting_depth": 0,
			"max_iterations": 5,
			"max_total_queries": 6,
			"max_total_work": 7,
			"max_page_size": 8,
			"max_offset": 9
		}`),
		refusedByServer("a condition compares values, and only a transaction is aborted", queries("batch with conditions", base.
			Add("silent", query.UpdateAll("users", map[string]any{"age": 38}), query.NoResult(), query.DependsOn("a")).
			Add("guarded", query.Insert("users", ada), query.When(age.Gte(18)), query.AbortOnSkip(), query.DependsOn("@a", "silent")).
			Add("referring", query.Insert("users", ada), query.When(query.Result("a").First().Field(age).Gte(18))), `{
				"a": `+insertAda+`,
				"silent": {"update": "users", "set": {"age": 38}, "return_result": false, "after": ["a"]},
				"guarded": {
					"insert_into": "users",
					"values": [`+adaWant+`],
					"after": ["@a", "silent"],
					"when": `+adultsWant+`,
					"abort_on_skip": true
				},
				"referring": {
					"insert_into": "users",
					"values": [`+adaWant+`],
					"when": {"op": "value_compare", "left": {"$query": "a", "path": "[0].age"}, "cmp": "gte", "right": 18}
				}
			}`)),
		refusedByServer("a condition compares values", queries("batch with branches", query.NewBatch().Switch([]query.Branch{
			{Alias: "old", If: age.Gte(65), Op: body("old")},
			{Alias: "adult", If: age.Gte(18), Op: body("adult")},
		}, query.Branch{Alias: "young", Op: body("young")}), `{
			"old": {
				"insert_into": "users",
				"values": [{"body": "old"}],
				"when": {"op": "gte", "field": ["age"], "value": 65}
			},
			"adult": {
				"insert_into": "users",
				"values": [{"body": "adult"}],
				"when": {"op": "and", "filters": [
					{"op": "not", "filter": {"op": "gte", "field": ["age"], "value": 65}},
					`+adultsWant+`
				]}
			},
			"young": {
				"insert_into": "users",
				"values": [{"body": "young"}],
				"when": {"op": "not", "filter": {"op": "or", "filters": [
					{"op": "gte", "field": ["age"], "value": 65},
					`+adultsWant+`
				]}}
			}
		}`)),
		queries("go: batch with three branches", query.NewBatch().Switch([]query.Branch{
			{Alias: "a", If: query.Literal(1).Eq(1), Op: users},
			{Alias: "b", If: query.Literal(2).Eq(2), Op: users},
			{Alias: "c", If: query.Literal(3).Eq(3), Op: users},
		}, query.Branch{Alias: "d", Op: users}), `{
			"a": {"from": "users", "when": `+same("1")+`},
			"b": {"from": "users", "when": {"op": "and", "filters": [
				{"op": "not", "filter": `+same("1")+`},
				`+same("2")+`
			]}},
			"c": {"from": "users", "when": {"op": "and", "filters": [
				{"op": "not", "filter": `+same("1")+`},
				{"op": "and", "filters": [
					{"op": "not", "filter": `+same("2")+`},
					`+same("3")+`
				]}
			]}},
			"d": {"from": "users", "when": {"op": "not", "filter": {"op": "or", "filters": [
				`+same("1")+`, `+same("2")+`, `+same("3")+`
			]}}}
		}`),
		queries("alias with a marker", query.NewBatch().Add("@a", query.Insert("users", ada)), `{"@a": `+insertAda+`}`),
	}
}

func nestedCases() []testCase {
	return []testCase{
		queries("batch in a batch", query.NewBatch().
			Add("source", users.Select(age)).
			Add("nested", query.SubBatch(query.NewBatch().Add("add", query.Insert("users",
				ordered("age", query.Param("years"), "name", query.Param("$who")),
			))).
				Bind("years", query.Result("source").First().Field(age)).
				Bind("$who", "Ada"), query.DependsOn("source")), `{
				"source": {
					"from": "users",
					"select": {"items": [{"type": "field", "path": ["age"]}], "distinct": false}
				},
				"nested": {
					"batch": {"id": 1, "queries": {"add": {
						"insert_into": "users",
						"values": [{"age": {"$param": "years"}, "name": {"$param": "$who"}}]
					}}},
					"bind": {"years": {"$query": "source", "path": "[0].age"}, "$who": "Ada"},
					"after": ["source"]
				}
			}`),
		queries("batch with a binding named like a tag", query.NewBatch().Add("$fn", query.SubBatch(
			query.NewBatch().Add("$i64", query.Insert("users", map[string]any{"age": query.Param("$map")})),
		).Bind("$map", 5)), `{"$fn": {
			"batch": {"id": 1, "queries": {"$i64": {"insert_into": "users", "values": [{"age": {"$param": "$map"}}]}}},
			"bind": {"$map": 5}
		}}`),
		queries("go: batch with a binding named like a reference", query.NewBatch().Add("$query", query.SubBatch(
			query.NewBatch().Add("found", users.Where(name.Eq(query.Param("$query")))),
		).Bind("$query", "$query")), `{"$query": {
			"batch": {"id": 1, "queries": {"found": {
				"from": "users",
				"where": {"op": "eq", "field": ["name"], "value": {"$param": "$query"}}
			}}},
			"bind": {"$query": "$query"}
		}}`),
		queries("loop over a result", query.NewBatch().
			Add("source", users.Select(age)).
			Add("loop", query.ForEach(query.Result("source").Column(age), "years", query.NewBatch().
				Add("save", query.Upsert("users",
					map[string]any{"age": query.Param("years")}, map[string]any{"age": query.Param("years")},
				), query.NoResult())), query.DependsOn("source")), `{
				"source": {
					"from": "users",
					"select": {"items": [{"type": "field", "path": ["age"]}], "distinct": false}
				},
				"loop": {
					"over": {"$query": "source", "path": "[].age"},
					"bind_row": "years",
					"for_each": {"id": 1, "queries": {"save": {
						"set": "users",
						"key": {"age": {"$param": "years"}},
						"value": {"age": {"$param": "years"}},
						"return_result": false
					}}},
					"after": ["source"]
				}
			}`),
		queries("loop in another repository", query.NewBatch().Add("loop", query.ForEach([]any{18, 65}, "years", query.NewBatch().
			Add("add", query.Insert("users", map[string]any{"age": query.Param("years")}).Repo("second")))), `{"loop": {
			"over": [18, 65],
			"bind_row": "years",
			"for_each": {"id": 1, "queries": {"add": {
				"insert_into": ["second", "users"],
				"values": [{"age": {"$param": "years"}}]
			}}}
		}}`),
		queries("go: whole records of a loop", query.NewBatch().
			Add("source", users).
			Add("loop", query.ForEach(query.Result("source"), "row", query.NewBatch().
				Add("change", query.Update("users", query.Param("row"), age.Gte(18))))), `{
				"source": {"from": "users"},
				"loop": {
					"over": {"$query": "source"},
					"bind_row": "row",
					"for_each": {"id": 1, "queries": {"change": {
						"update": "users",
						"set": {"$param": "row"},
						"where": `+adultsWant+`
					}}}
				}
			}`),
		queries("go: a nested batch with options", query.NewBatch().Add("nested", query.SubBatch(
			query.NewBatch().Add("a", users).Add("b", users).ReturnOnly("b"),
		), query.When(query.Literal(1).Eq(1))), `{"nested": {
			"batch": {"id": 1, "queries": {"a": {"from": "users"}, "b": {"from": "users"}}, "return_only": ["b"]},
			"when": `+same("1")+`
		}}`),
	}
}

func subscriptionCases() []testCase {
	return []testCase{
		operation("subscribe", query.Subscribe(query.Watch("users")), `{"subscribe": [{"table": "users", "events": "all"}]}`),
		refusedByServer("all sources of a subscription are in one repository", operation("subscribe to two tables", query.Subscribe(
			query.Watch("users").On(query.Puts).Where(age.Gte(18)),
			query.Watch("users").Repo("second").On(query.Deletes).Where(query.Field("city").Exists()),
		).DeliverKeys().DeliverRecords().Initial().FromVersion(1<<53+1).Incarnations(), `{
			"subscribe": [
				{"table": "users", "filter": `+adultsWant+`, "events": "put"},
				{"table": ["second", "users"], "filter": {"op": "exists", "field": ["city"]}, "events": "delete"}
			],
			"deliver": "records",
			"initial": true,
			"from_version": {"$i64": "9007199254740993"},
			"incarnations": true
		}`)),
		operation("subscribe to keys", query.Subscribe(query.Watch("users")).DeliverKeys(),
			`{"subscribe": [{"table": "users", "events": "all"}], "deliver": "keys"}`),
		operation("subscribe with a reaction", query.Subscribe(query.Watch("users")).DeliverBatch(
			query.SubBatch(query.NewBatch().Add("log", query.Insert("log", ordered(
				"name", query.Event(query.EventTable),
				"body", query.Event(query.EventOp),
				"id", query.Event(query.EventKey),
				"total", query.Event(query.EventCommitVersion),
				"score", query.Param("weight"),
			)))).Bind("weight", 2),
		), `{
			"subscribe": [{"table": "users", "events": "all"}],
			"deliver": {"batch": {
				"batch": {"id": 1, "queries": {"log": {
					"insert_into": "log",
					"values": [{
						"name": {"$event": "table"},
						"body": {"$event": "op"},
						"id": {"$event": "key"},
						"total": {"$event": "commit_version"},
						"score": {"$param": "weight"}
					}]
				}}},
				"bind": {"weight": 2}
			}}
		}`),
		operation("subscribe with a call", query.Subscribe(query.Watch("users").Repo("second")).DeliverCall(
			query.Call("people.changed", query.Event(query.EventKey)).Repo("second"),
		), `{
			"subscribe": [{"table": ["second", "users"], "events": "all"}],
			"deliver": {"call": {"call": "people.changed", "repo": "second", "params": [{"$event": "key"}]}}
		}`),
		queries("subscribe beside a read", query.NewBatch().
			Add("present", users.Where(email.Eq("ada@example.com"))).
			Add("future", query.Subscribe(query.Watch("users").Where(age.Gte(18)))), `{
				"present": {
					"from": "users",
					"where": {"op": "eq", "field": ["email"], "value": "ada@example.com"}
				},
				"future": {"subscribe": [{"table": "users", "filter": `+adultsWant+`, "events": "all"}]}
			}`),
		operation("unsubscribe", query.Unsubscribe(math.MaxUint64), `{"unsubscribe": {"$u64": "18446744073709551615"}}`),
	}
}

func requestCases() []testCase {
	cursor := func(name string, read query.Query, want string) testCase {
		return whole(name, query.CreateCursorRequest("app", read, 25),
			`{"op": "create_cursor", "query_version": 5, "db": "app", "query": `+want+`, "page_size": 25}`)
	}
	return []testCase{
		operation("execute", users, `{"from": "users"}`),
		batch("go: execute nothing", query.NewBatch(), `{"id": 1, "queries": {}}`),
		cursor("create_cursor", users.Where(age.Eq(37)), `{"from": "users", "where": {"op": "eq", "field": ["age"], "value": 37}}`),
		cursor("create_cursor in another repository", users.Repo("second"), `{"from": ["second", "users"]}`),
		cursor("create_cursor with an unknown name", users.Where(query.Field("never").Eq(7)),
			`{"from": "users", "where": {"op": "eq", "field": ["never"], "value": 7}}`),
		whole("get_record", query.GetRecordRequest("app", "second", "users", recordID), `{
			"op": "get_record",
			"db": "app",
			"repo": "second",
			"table": "users",
			"key": {"$bin": "AQIDBAUGBwgJCgsMDQ4PEA"}
		}`),
		whole("fetch_next", query.FetchNextRequest(17, 25), `{"op": "fetch_next", "cursor_id": 17, "page_size": 25}`),
		whole("fetch_next of the same size", query.FetchNextRequest(17, 0), `{"op": "fetch_next", "cursor_id": 17}`),
		whole("cancel_cursor", query.CancelCursorRequest(17), `{"op": "cancel_cursor", "cursor_id": 17}`),
	}
}
