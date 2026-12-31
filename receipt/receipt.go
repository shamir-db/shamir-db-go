// Package receipt has the answers of the administrative operations as Go types, for
// shamir.Decode and shamir.Fetch:
//
//	table, err := shamir.Fetch[receipt.Table](ctx, client, "app", ddl.DescribeTable("users"))
//
// The names of the members are those of NAMED_FORM.md of the server. What the server only
// repeats of the request is in Rest, and so is what a newer server says beyond these types;
// shamir.Reply.Unread names the members that the client itself did not know. A pointer is nil
// where the server has said nothing.
package receipt

// Change is the answer of an operation that creates, drops, renames or changes one thing.
type Change struct {
	// Created is false when the thing was there already and that was allowed.
	Created *bool `shamir:"created"`
	// Existed is false when there was nothing to drop, and true when there was something
	// before one was created.
	Existed *bool `shamir:"existed"`
	// Purged is how many old versions a purge has removed.
	Purged *int64 `shamir:"purged"`
	// Rest repeats the names of the request.
	Rest map[string]any `shamir:",rest"`
}

// Group is the answer of CreateGroup. The number is what Chgrp takes.
type Group struct {
	ID   uint64         `shamir:"group_id"`
	Rest map[string]any `shamir:",rest"`
}

// Validator is the answer of CreateValidator. The id is what a binding of a table shows.
type Validator struct {
	ID   string         `shamir:"id"`
	Rest map[string]any `shamir:",rest"`
}

// FunctionFolder is the answer of CreateFunctionFolder.
type FunctionFolder struct {
	Path []string `shamir:"created_function_folder"`
	// Created are the folders that were not there before.
	Created []string `shamir:"created"`
}

// Databases is the answer of ListDatabases.
type Databases struct {
	Databases []string `shamir:"databases"`
}

// Repos is the answer of ListRepos.
type Repos struct {
	Repos []string `shamir:"repos"`
}

// Tables is the answer of ListTables.
type Tables struct {
	Tables []string `shamir:"tables"`
	Repo   string   `shamir:"repo"`
}

// Names is the answer of the two operations on the field names of a repository, which only the
// client itself sends.
type Names struct {
	// Incarnation names the dictionary that the server has in memory now. It is another one after
	// a restart too, so it does not tell one repository from the next one: see Repo.LineageID.
	Incarnation []byte `shamir:"incarnation"`
	// Epoch: every name with a number up to this one was there when the server answered.
	Epoch uint64 `shamir:"epoch"`
	// Entries are pairs of the number and the name, Mappings pairs of the name that was
	// registered and its number.
	Entries  [][2]any       `shamir:"entries"`
	Mappings [][2]any       `shamir:"mappings"`
	Rest     map[string]any `shamir:",rest"`
}
