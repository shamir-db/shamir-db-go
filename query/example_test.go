package query_test

import (
	"fmt"
	"time"

	"github.com/shamir-db/shamir-db-go/query"
	"github.com/shamir-db/shamir-db-go/value"
)

// show prints the named form of a batch in the database `app`.
func show(batch query.Batch) {
	text, err := query.ExecuteRequest("app", batch).Named()
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println(string(text))
}

// The first ten adults by name. The request is what the client sends.
func ExampleFrom() {
	adults := query.From("users").
		Where(query.Field("age").Gte(18)).
		Select(query.Field("name"), query.Path("address", "city").As("town")).
		OrderBy(query.Field("name").Asc()).
		Limit(10)
	request := query.ExecuteRequest("app", query.NewBatch().Add("adults", adults))

	text, err := request.Named()
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println(string(text))
	// Output:
	// {"op":"execute","query_version":5,"db":"app","batch":{"id":1,"queries":{"adults":{"from":"users","select":{"items":[{"type":"field","path":["name"]},{"type":"field","path":["address","city"],"alias":"town"}],"distinct":false},"where":{"op":"gte","field":["age"],"value":18},"order_by":{"items":[{"field":["name"],"direction":"asc"}]},"pagination":{"mode":"LimitOffset","offset":0,"limit":10}}}}}
}

// What each customer has spent, for those who have spent much.
func ExampleQuery_GroupBy() {
	customer, spent := query.Field("customer"), query.Field("spent")
	show(query.NewBatch().Add("report", query.From("orders").
		Select(customer, query.CountAll().As("orders"), query.Sum(query.Field("total")).As("spent")).
		GroupBy(customer).
		Having(spent.Gt(1000)).
		OrderBy(spent.Desc())))
	// Output:
	// {"op":"execute","query_version":5,"db":"app","batch":{"id":1,"queries":{"report":{"from":"orders","select":{"items":[{"type":"field","path":["customer"]},{"type":"count_all","alias":"orders"},{"type":"aggregate","func":"sum","field":["total"],"distinct":false,"alias":"spent"}],"distinct":false},"group_by":{"fields":[["customer"]],"having":{"op":"gt","field":["spent"],"value":1000}},"order_by":{"items":[{"field":["spent"],"direction":"desc"}]}}}}}
}

// The page after the last row of the page before: its total and its id.
func ExampleQuery_After() {
	last, err := value.ParseRecordID("8DfbjXLth7APvt3qQPgtf")
	if err != nil {
		fmt.Println(err)
		return
	}
	show(query.NewBatch().Add("next", query.From("orders").
		OrderBy(query.Field("total").Asc()).
		After(250).
		AfterID(last).
		Limit(50)))
	// Output:
	// {"op":"execute","query_version":5,"db":"app","batch":{"id":1,"queries":{"next":{"from":"orders","order_by":{"items":[{"field":["total"],"direction":"asc"}]},"pagination":{"mode":"After","key":[250],"limit":50,"after_id":"8DfbjXLth7APvt3qQPgtf"}}}}}
}

// A new record with the time of the server in milliseconds. Its id comes back.
func ExampleInsert() {
	ada := map[string]any{
		"name":   "Ada",
		"age":    37,
		"joined": query.Fn("datetime/now"),
	}
	show(query.NewBatch().Add("ada", query.Insert("users", ada).Returning(query.Identity())))
	// Output:
	// {"op":"execute","query_version":5,"db":"app","batch":{"id":1,"queries":{"ada":{"insert_into":"users","values":[{"age":37,"joined":{"$fn":"datetime/now"},"name":"Ada"}],"select":{"fields":[{"identity":true}]}}}}}
}

// A struct is written by the tags that read it again. It has no phone yet, so the record has no
// such field, and the town that nobody knows is null.
func ExampleInsert_struct() {
	type User struct {
		ID     value.RecordID `shamir:"_id"`
		Name   string         `shamir:"name"`
		Phone  string         `shamir:"phone,omitzero"`
		Town   *string        `shamir:"town"`
		Joined time.Time      `shamir:"joined"`
	}
	ada := User{Name: "Ada", Joined: time.Date(2026, time.March, 1, 9, 30, 0, 0, time.UTC)}
	show(query.NewBatch().Add("ada", query.Insert("users", ada)))
	// Output:
	// {"op":"execute","query_version":5,"db":"app","batch":{"id":1,"queries":{"ada":{"insert_into":"users","values":[{"joined":"2026-03-01T09:30:00Z","name":"Ada","town":null}]}}}}
}

// A change of a record that nobody else has changed since version 41 was read.
func ExampleUpdate() {
	show(query.NewBatch().Add("rename", query.Update("users", map[string]any{"name": "Anna"},
		query.Field("email").Eq("ann@example.com"),
	).ExpectedVersion(41)))
	// Output:
	// {"op":"execute","query_version":5,"db":"app","batch":{"id":1,"queries":{"rename":{"update":"users","set":{"name":"Anna"},"where":{"op":"eq","field":["email"],"value":"ann@example.com"},"expected_version":41}}}}
}

// The record with this address is changed, or added when there is none.
func ExampleUpsert() {
	show(query.NewBatch().Add("bob", query.Upsert("users",
		map[string]any{"email": "bob@example.com"},
		map[string]any{"email": "bob@example.com", "name": "Robert"},
	)))
	// Output:
	// {"op":"execute","query_version":5,"db":"app","batch":{"id":1,"queries":{"bob":{"set":"users","key":{"email":"bob@example.com"},"value":{"email":"bob@example.com","name":"Robert"}}}}}
}

// All sessions that are over: ends_at has milliseconds, as the function gives them.
func ExampleDelete() {
	show(query.NewBatch().Add("clean", query.Delete("sessions", query.Field("ends_at").Lt(query.Fn("datetime/now")))))
	// Output:
	// {"op":"execute","query_version":5,"db":"app","batch":{"id":1,"queries":{"clean":{"delete_from":"sessions","where":{"op":"lt","field":["ends_at"],"value":{"$fn":"datetime/now"}}}}}}
}

// The orders of a user in one round trip: the second operation reads the first result.
func ExampleResult() {
	show(query.NewBatch().
		Add("user", query.From("users").Where(query.Field("email").Eq("ann@example.com"))).
		Add("orders", query.From("orders").Where(
			query.Field("user_id").Eq(query.Result("user").First().Field(query.Identity())),
		)))
	// Output:
	// {"op":"execute","query_version":5,"db":"app","batch":{"id":1,"queries":{"user":{"from":"users","where":{"op":"eq","field":["email"],"value":"ann@example.com"}},"orders":{"from":"orders","where":{"op":"eq","field":["user_id"],"value":{"$query":"user","path":"[0]._id"}}}}}}
}

// A payment only if the account has enough, or nothing at all.
func ExampleWhen() {
	enough := query.Result("account").First().Field(query.Field("balance")).Gte(40)
	show(query.NewBatch().
		Add("account", query.From("accounts").Where(query.Field("owner").Eq("ann"))).
		Add("debit", query.Insert("ledger", map[string]any{"owner": "ann", "amount": -40}), query.When(enough), query.AbortOnSkip()).
		Isolation(query.Serializable))
	// Output:
	// {"op":"execute","query_version":5,"db":"app","batch":{"id":1,"queries":{"account":{"from":"accounts","where":{"op":"eq","field":["owner"],"value":"ann"}},"debit":{"insert_into":"ledger","values":[{"amount":-40,"owner":"ann"}],"when":{"op":"value_compare","left":{"$query":"account","path":"[0].balance"},"cmp":"gte","right":40},"abort_on_skip":true}},"transactional":true,"isolation":"serializable"}}
}

// A note for each open order.
func ExampleForEach() {
	note := query.NewBatch().Add("note", query.Insert("audit", map[string]any{"order": query.Param("id"), "note": "checked"}))
	show(query.NewBatch().
		Add("open", query.From("orders").Where(query.Field("state").Eq("open"))).
		Add("each", query.ForEach(query.Result("open").Column(query.Field("number")), "id", note), query.NoResult()))
	// Output:
	// {"op":"execute","query_version":5,"db":"app","batch":{"id":1,"queries":{"open":{"from":"orders","where":{"op":"eq","field":["state"],"value":"open"}},"each":{"over":{"$query":"open","path":"[].number"},"bind_row":"id","for_each":{"id":1,"queries":{"note":{"insert_into":"audit","values":[{"note":"checked","order":{"$param":"id"}}]}}},"return_result":false}}}}
}

// The open orders of now, and every one that opens later.
func ExampleSubscribe() {
	open := query.Watch("orders").On(query.Puts).Where(query.Field("state").Eq("open"))
	show(query.NewBatch().Add("open", query.Subscribe(open).Initial()))
	// Output:
	// {"op":"execute","query_version":5,"db":"app","batch":{"id":1,"queries":{"open":{"subscribe":[{"table":"orders","filter":{"op":"eq","field":["state"],"value":"open"},"events":"put"}],"initial":true}}}}
}

// The ten documents in English that are nearest to a vector.
func ExampleFieldPath_VectorSimilarity() {
	show(query.NewBatch().Add("near", query.From("docs").Where(
		query.Field("embedding").VectorSimilarity([]float32{0.1, 0.9, 0.3}, 10, query.EfSearch(200)),
		query.Field("lang").Eq("en"),
	)))
	// Output:
	// {"op":"execute","query_version":5,"db":"app","batch":{"id":1,"queries":{"near":{"from":"docs","where":{"op":"and","filters":[{"op":"vector_similarity","field":["embedding"],"query":[0.1,0.9,0.3],"k":10,"ef_search":200},{"op":"eq","field":["lang"],"value":"en"}]}}}}}
}

// A large table, 500 records at a time and all of the same moment.
func ExampleCreateCursorRequest() {
	all := query.From("orders").OrderBy(query.Field("total").Asc())
	text, err := query.CreateCursorRequest("app", all, 500).Named()
	fmt.Println(string(text), err)
	// Output:
	// {"op":"create_cursor","query_version":5,"db":"app","query":{"from":"orders","order_by":{"items":[{"field":["total"],"direction":"asc"}]}},"page_size":500} <nil>
}

// A mistake is found when the request is made, and says where it is.
func ExampleError() {
	late := query.From("orders").Where(query.Field("paid_at").Lt(time.Unix(0, 0)))
	_, err := query.ExecuteRequest("app", query.NewBatch().Add("late", late)).Named()
	fmt.Println(err)
	// Output:
	// query: operation "late": Where: field "paid_at": Lt: a value of the Go type time.Time has no form in a request
}
