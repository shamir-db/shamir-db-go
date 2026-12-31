package examples_test

import (
	"fmt"
	"time"

	"github.com/shamir-db/shamir-db-go/ddl"
	"github.com/shamir-db/shamir-db-go/query"
)

func Example_namedRequest() {
	adults := query.From("users").Where(query.Field("age").Gte(18))
	request := query.ExecuteRequest("shop", query.NewBatch().Add("adults", adults))

	text, err := request.Named()
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println(string(text))
	// Output:
	// {"op":"execute","query_version":5,"db":"shop","batch":{"id":1,"queries":{"adults":{"from":"users","where":{"op":"gte","field":["age"],"value":18}}}}}
}

func Example_namedConfirm() {
	text, err := query.ExecuteRequest("shop", query.NewBatch().
		Add("drafts", ddl.DropTable("drafts").Confirm())).Named()
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println(string(text))
	// Output:
	// {"op":"execute","query_version":5,"db":"shop","batch":{"id":1,"queries":{"drafts":{"drop_table":"drafts","repo":"main","hmac":"confirm"}}}}
}

func Example_namedMistake() {
	late := query.From("orders").Where(query.Field("paid_at").Lt(time.Now()))
	_, err := query.ExecuteRequest("shop", query.NewBatch().Add("late", late)).Named()
	fmt.Println(err)
	// Output:
	// query: operation "late": Where: field "paid_at": Lt: a value of the Go type time.Time has no form in a request
}
