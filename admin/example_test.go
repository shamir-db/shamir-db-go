package admin_test

import (
	"fmt"

	"github.com/shamir-db/shamir-db-go/admin"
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

// The group 3 works with the orders: it passes through the database and the repository,
// and reads and writes the table.
func ExampleChmod() {
	orders := admin.Table("shop", "main", "orders")
	show(query.NewBatch().
		Add("db", admin.Chmod(admin.Database("shop"), 0o755).Confirm()).
		Add("repo", admin.Chmod(admin.Repo("shop", "main"), 0o711).Confirm()).
		Add("group", admin.Chgrp(orders, 3).Confirm()).
		Add("table", admin.Chmod(orders, 0o770).Confirm()))
	// Output:
	// {"op":"execute","query_version":5,"db":"shop","batch":{"id":1,"queries":{"db":{"chmod":{"database":"shop"},"mode":493,"hmac":"confirm"},"repo":{"chmod":{"store":["shop","main"]},"mode":457,"hmac":"confirm"},"group":{"chgrp":{"table":["shop","main","orders"]},"group":3,"hmac":"confirm"},"table":{"chmod":{"table":["shop","main","orders"]},"mode":504,"hmac":"confirm"}}}}
}

// A new user. A log may have the request: the password is not in it. The text of Named, which
// goes to the server, has it.
func ExampleCreateScramUserRequest() {
	password := "a long passphrase" // It comes from the user, or from a store of secrets.
	request := admin.CreateScramUserRequest("ann", password).Confirm()
	if _, err := request.Named(); err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println(request)
	// Output:
	// admin.Request{CreateScramUserRequest "ann"}
}

// A server that has a copy of the repository `main` of another one.
func ExampleCreateSubscription() {
	show(query.NewBatch().
		Add("profile", admin.CreateReplicationProfile("replica", admin.StreamOf(admin.WholeRepo("shop", "main")))).
		Add("replica", admin.CreateSubscription("shop_main", admin.Subscription{
			Upstream:    "leader.example.com:8443",
			Publication: "shop_main",
			Profile:     "replica",
		}), query.DependsOn("profile")))
	// Output:
	// {"op":"execute","query_version":5,"db":"shop","batch":{"id":1,"queries":{"profile":{"create_replication_profile":"replica","streams":[{"scope":{"db":"shop","repo":"main"},"direction":"pull","mode":"read_only"}]},"replica":{"create_subscription":"shop_main","upstream":"leader.example.com:8443","publication":"shop_main","profile":"replica","after":["profile"]}}}}
}

// What this user has running, and the end of one request of it.
func ExampleListActivity() {
	show(query.NewBatch().Add("running", admin.ListActivity(admin.Own, admin.Requests).Limit(20)))
	show(query.NewBatch().Add("stop", admin.CancelRequest(77)))
	// Output:
	// {"op":"execute","query_version":5,"db":"shop","batch":{"id":1,"queries":{"running":{"list_activity":true,"scope":"own","kind":"requests","limit":20}}}}
	// {"op":"execute","query_version":5,"db":"shop","batch":{"id":1,"queries":{"stop":{"cancel_request":77}}}}
}

// Somebody has to log in again everywhere.
func ExampleKickAllSessionsRequest() {
	text, err := admin.KickAllSessionsRequest("ann").Confirm().Named()
	fmt.Println(string(text), err)
	// Output:
	// {"op":"kick_sessions","user":"ann","session":null,"hmac":"confirm"} <nil>
}
