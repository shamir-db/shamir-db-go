package admin

import (
	"fmt"

	"github.com/shamir-db/shamir-db-go/internal/named/draft"
	"github.com/shamir-db/shamir-db-go/internal/named/form"
	"github.com/shamir-db/shamir-db-go/value"
)

// Resource is something that has an owner, a group and a mode.
type Resource struct {
	kind string
	tree any
	err  error
}

func resource(kind string, part form.Part) Resource {
	return Resource{kind: kind, tree: value.Object{{Name: kind, Value: part.Tree}}, err: part.Err}
}

// Database is a database.
func Database(name string) Resource { return resource("database", draft.Name(name, "a database")) }

// Repo is a repository of a database.
func Repo(db, name string) Resource {
	return resource("store", place([]string{"a database", "a repository"}, db, name))
}

// Table is a table of a repository.
func Table(db, repo, name string) Resource {
	return resource("table", place([]string{"a database", "a repository", "a table"}, db, repo, name))
}

// place takes the names that lead to something; whats say whose each of them is.
func place(whats []string, names ...string) form.Part {
	list := make([]any, len(names))
	for i, name := range names {
		if err := form.Name(name, whats[i]); err != nil {
			return form.Part{Err: err}
		}
		list[i] = name
	}
	return form.Part{Tree: list}
}

// Function is a stored function, by its whole name: `reports/daily/sum`.
func Function(name string) Resource { return resource("function", draft.Name(name, "a function")) }

// FunctionFolder is a folder of functions, by the names that lead to it:
// FunctionFolder("reports", "daily").
func FunctionFolder(path ...string) Resource {
	part := draft.Names(path, "a folder")
	if len(path) == 0 {
		part.Err = form.Refuse("a folder has at least one name: the place of all functions is FunctionNamespace")
	}
	return resource("function_folder", part)
}

// FunctionNamespace is the place of all functions: who may write there may make some.
func FunctionNamespace() Resource {
	return resource("function_namespace", form.Part{Tree: true})
}

// Compiler is the compiler of the language `shamir`: who may execute it may store
// functions from their source.
func Compiler() Resource { return resource("compiler", form.Part{Tree: true}) }

// Format shows which kind of resource it is.
func (r Resource) Format(state fmt.State, _ rune) { form.Show(state, "admin.Resource", r.kind) }

func (r Resource) part() form.Part {
	if r.kind == "" {
		return form.Part{Err: form.Refuse("it is empty: it is made by Database, Repo, Table, Function, FunctionFolder, FunctionNamespace or Compiler")}
	}
	return form.Part{Tree: r.tree, Err: r.err}
}

// maxMode has all bits of a mode: that of the owner's rights and three times `rwx`.
const maxMode = 0o7777

// Chmod says what the owner, the group and everybody else may do: 0o750 is everything,
// reading and passing through, nothing. It needs Confirm. A new object is 0o700.
//
// To work with a table a user also needs the bit `x` on its database and repository. The
// bit 0o4000 of a function runs it with the rights of its owner.
func Chmod(resource Resource, mode uint16) GatedOp {
	made := newGated("Chmod", "chmod", "mode").Put("chmod", resource.part(), "resource").Set("mode", uint64(mode))
	if mode > maxMode {
		made = made.Note(form.Refuse("it is at most 0o7777, not 0o%o: a mode is an octal number and begins with 0o", mode), "mode")
	}
	return GatedOp{operation{made}}
}

// Chown gives something to another owner, by the number of the user, see AddGroupMember.
// It needs Confirm.
func Chown(resource Resource, owner uint64) GatedOp {
	made := newGated("Chown", "chown", "owner").Put("chown", resource.part(), "resource")
	return GatedOp{operation{made.Set("owner", owner)}}
}

// Chgrp gives something to a group, by its number. It needs Confirm.
func Chgrp(resource Resource, group uint64) GatedOp { return chgrp("Chgrp", resource, group) }

// ChgrpNone takes the group of something away. It needs Confirm.
func ChgrpNone(resource Resource) GatedOp { return chgrp("ChgrpNone", resource, nil) }

func chgrp(call string, resource Resource, group any) GatedOp {
	made := newGated(call, "chgrp", "group").Put("chgrp", resource.part(), "resource")
	return GatedOp{operation{made.Set("group", group)}}
}

// AccessTreeOp shows owners, groups and modes.
type AccessTreeOp struct{ operation }

// AccessTree shows the owner, the group and the mode of every database, repository and
// table, and all functions, users and groups with their numbers.
func AccessTree() AccessTreeOp {
	made := draft.Operation("admin.AccessTreeOp", "AccessTree", "access_tree", "depth", "db")
	return AccessTreeOp{operation{made.Set("access_tree", true)}}
}

// Database shows only this database, beside functions, users and groups.
func (op AccessTreeOp) Database(name string) AccessTreeOp {
	op.made = op.made.Put("db", draft.Name(name, "a database"), "Database")
	return op
}

// Depth ends the tree early: 1 are the databases, 2 the repositories, 3 the tables, which
// is what it does by itself.
func (op AccessTreeOp) Depth(levels uint32) AccessTreeOp {
	op.made = op.made.Set("depth", uint64(levels))
	return op
}
