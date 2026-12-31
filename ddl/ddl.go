// Package ddl builds the operations that say where data lives and what it looks like:
// databases, repositories, tables, indexes, schema rules, history, and the functions and
// validators that run beside them.
//
//	email := query.Field("email")
//	request := query.ExecuteRequest("shop", query.NewBatch().
//		Add("users", ddl.CreateTable("users").Schema(ddl.Rule(email, ddl.String).Required())).
//		Add("by_email", ddl.CreateIndex("users", "by_email", ddl.Unique(email)), query.DependsOn("users")))
//
// They stand in a batch like the operations of package query, and what is said there
// holds here: a step gives a new value and leaves the old one as it was; the first mistake
// is remembered, and Request.Named returns it with its place as a *query.Error; %v shows
// what a builder is and none of the values in it.
//
// # When it takes effect
//
// An operation of this package takes effect at once. It is not undone with the batch
// around it, not even with a transactional one. Nothing leads from one to the next either,
// so an operation that needs an earlier one says so with query.DependsOn.
//
// # Confirmation
//
// The server refuses an operation that destroys something, with the code `hmac_required`,
// unless it is confirmed. Each of them has the step Confirm, and none is confirmed by
// itself:
//
//	ddl.DropTable("drafts").Confirm()
//
// The client that sends the request puts the tag of its session in this place. A request
// that goes through mcp-jack keeps the word that Named writes, and the server replaces it.
//
// The rules of a table are an exception: SetTableSchema, ClearTableSchema and
// RemoveSchemaRule take them away without being confirmed.
//
// # Who may do it
//
// Over the network almost everything here is refused to anybody but a superuser, whatever
// Chmod and Chown of package admin have given. Another user may
//
//   - use the operations whose names begin with List, but for ListValidatorsOf, and
//     DescribeTable and GetTableSchema of a table that he may read,
//   - change the schema rules of a table that he owns,
//   - use CreateFunction and CheckFunction with a Source, when he may execute
//     admin.Compiler, but without NetGrants and SecretGrants,
//   - apply a migration to a database that he owns, which may also make tables and indexes,
//     see package migration.
//
// # Migrations
//
// Most operations on tables, indexes, schema rules, functions and validators are also the
// steps of a migration of an application, see package migration. Those that remove a table,
// an index, a function or a validator are not, nor is BindValidator.
package ddl

import (
	"fmt"

	"github.com/shamir-db/shamir-db-go/internal/named/draft"
	"github.com/shamir-db/shamir-db-go/internal/named/form"
)

// mainRepo is the repository of what names none.
const mainRepo = "main"

// operation is what every builder of an operation has.
type operation struct{ made draft.Object }

// Format shows what the operation does and to what, and none of the values.
func (op operation) Format(state fmt.State, _ rune) { op.made.Show(state) }

// Operation is for the packages of this module.
func (op operation) Operation() form.Part { return op.made.Part() }

// step marks an operation that may stand in a migration.
type step struct{}

// MigrationStep is for the packages of this module.
func (step) MigrationStep() {}

// Op is an operation without further steps.
type Op struct{ operation }

func newOp(call string, members ...string) draft.Object {
	return draft.Operation("ddl.Op", call, members...)
}

// renamed gives something another name.
func renamed(call, member, from, to, what string) Op {
	made := newOp(call, member, "to").Named(member, from, what)
	return Op{operation{made.Put("to", draft.Name(to, what), "to")}}
}

// ScopedOp is an operation in the repository `main`, or in another one by its step Repo.
type ScopedOp struct{ operation }

func newScoped(call string, members ...string) draft.Object {
	return draft.Operation("ddl.ScopedOp", call, members...).Set("repo", mainRepo)
}

// Repo chooses the repository.
func (op ScopedOp) Repo(name string) ScopedOp {
	op.made = inRepo(op.made, name)
	return op
}

func inRepo(made draft.Object, name string) draft.Object {
	return made.Put("repo", draft.Name(name, "a repository"), "Repo")
}

// CreateDatabaseOp is the operation that CreateDatabase makes.
type CreateDatabaseOp struct{ operation }

// CreateDatabase makes an empty database: a repository comes next, see CreateRepo.
func CreateDatabase(name string) CreateDatabaseOp {
	made := draft.Operation("ddl.CreateDatabaseOp", "CreateDatabase", "create_db", "if_not_exists")
	return CreateDatabaseOp{operation{made.Named("create_db", name, "a database")}}
}

// IfNotExists makes it no error that there is one already; the reply says which it was.
func (op CreateDatabaseOp) IfNotExists() CreateDatabaseOp {
	op.made = op.made.Set("if_not_exists", true)
	return op
}

// DropDatabaseOp is the operation that DropDatabase makes. It needs Confirm.
type DropDatabaseOp struct{ operation }

// DropDatabase removes a database. It needs Confirm, and Cascade when it still has
// repositories.
func DropDatabase(name string) DropDatabaseOp {
	made := draft.Operation("ddl.DropDatabaseOp", "DropDatabase", "drop_db", "hmac", "cascade", "if_exists")
	return DropDatabaseOp{operation{made.Named("drop_db", name, "a database")}}
}

// Cascade removes everything in the database too.
func (op DropDatabaseOp) Cascade() DropDatabaseOp {
	op.made = op.made.Set("cascade", true)
	return op
}

// IfExists makes it no error that there is none; the reply says which it was.
func (op DropDatabaseOp) IfExists() DropDatabaseOp {
	op.made = op.made.Set("if_exists", true)
	return op
}

// Confirm says that the operation is meant, see the package comment.
func (op DropDatabaseOp) Confirm() DropDatabaseOp {
	op.made = op.made.Set("hmac", draft.Confirmed)
	return op
}

// RenameDatabase gives a database another name. Its data stays where it is.
func RenameDatabase(from, to string) Op {
	return renamed("RenameDatabase", "rename_db", from, to, "a database")
}

// ListDatabases lists the databases of the server.
func ListDatabases() Op {
	return Op{operation{newOp("ListDatabases", "list").Set("list", "databases")}}
}

// ListRepos lists the repositories of the database.
func ListRepos() Op { return Op{operation{newOp("ListRepos", "list").Set("list", "repos")}} }

// ListTables lists the tables of a repository.
func ListTables() ScopedOp {
	return ScopedOp{operation{newScoped("ListTables", "list", "repo").Set("list", "tables")}}
}

// ListIndexes lists the indexes of a table.
func ListIndexes(table string) ScopedOp {
	made := newScoped("ListIndexes", "list", "table", "repo").Set("list", "indexes")
	return ScopedOp{operation{made.Named("table", table, "a table")}}
}
