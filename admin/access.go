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

// Database is a database. Whoever works with something in it needs `r` and `x` here.
func Database(name string) Resource { return resource("database", draft.Name(name, "a database")) }

// Repo is a repository of a database. Whoever works with one of its tables needs `x` here.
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

// FunctionFolder is a folder of functions, by its path: FunctionFolder("reports/daily"). The
// place of all functions is FunctionNamespace.
func FunctionFolder(path string) Resource { return resource("function_folder", draft.Folder(path)) }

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

// modeBits are those that the server reads: that of the owner's rights and three times
// `rwx`. The two between them have no meaning, and a number from 512 to 1023 has one of
// them: 750, which was meant to be 0o750.
const modeBits = 0o4777

// Chmod says what the owner, the group and everybody else may do: 0o750 is everything,
// reading and passing through, nothing. It needs Confirm. A new object is 0o700.
//
// To work with a table a user also needs the bit `x` on its database and repository. The
// bit 0o4000 of a function runs it with the rights of its owner.
func Chmod(resource Resource, mode uint16) GatedOp {
	made := newGated("Chmod", "chmod", "mode").Put("chmod", resource.part(), "resource").Set("mode", uint64(mode))
	if mode&^modeBits != 0 {
		made = made.Note(form.Refuse("%d is 0o%o, which has bits without a meaning: a mode is an octal number and begins with 0o", mode, mode), "mode")
	}
	return GatedOp{operation{made}}
}

// Chown gives something to another owner, by the number of the user, see AddGroupMember.
// It needs Confirm.
func Chown(resource Resource, owner uint64) GatedOp {
	op := chown("Chown", resource, owner)
	if owner == systemOwner {
		op.made = op.made.Note(form.Refuse("0 is no user but the system: ChownSystem gives something to it"), "owner")
	}
	return op
}

// ChownSystem gives something to the system: then only a superuser can manage it. It needs
// Confirm.
func ChownSystem(resource Resource) GatedOp { return chown("ChownSystem", resource, systemOwner) }

// systemOwner is the number that no user has.
const systemOwner = 0

func chown(call string, resource Resource, owner uint64) GatedOp {
	made := newGated(call, "chown", "owner").Put("chown", resource.part(), "resource")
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
