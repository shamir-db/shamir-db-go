// Package admin builds what the operator of a server asks for: users, groups and rights,
// replication, backup and export, what is running, login keys and sessions, and the log, the
// audit log and the metrics of the server.
//
//	orders := admin.Table("shop", "main", "orders")
//	request := query.ExecuteRequest("shop", query.NewBatch().
//		Add("mode", admin.Chmod(orders, 0o770).Confirm()).
//		Add("group", admin.Chgrp(orders, 3).Confirm()))
//
// Most of it stands in a batch like the operations of package query, and what is said there
// holds here: a step gives a new value and leaves the old one as it was; the first mistake
// is remembered and comes back from Named with its place as a *query.Error; %v shows what
// a builder is and none of the values in it, so no password gets into a log, also not when
// the builder is a field of a struct that is printed. What is no operation of a batch is a
// Request of this package, by a function whose name ends so.
//
// An operation takes effect at once and is not undone with the batch around it.
//
// # Confirmation
//
// The server refuses an operation that gives or takes rights, or that destroys something,
// with the code `hmac_required`, unless it is confirmed. Each of them has the step Confirm,
// and none is confirmed by itself. The client that sends the request puts the tag of its
// session in this place. A request that goes through mcp-jack keeps the word that Named
// writes, and the server replaces it.
//
// # Who may do it
//
// Users, rights, replication, backup and what is running are for a superuser, with few
// exceptions that are named where they are.
package admin

import (
	"fmt"

	"github.com/shamir-db/shamir-db-go/internal/named/draft"
	"github.com/shamir-db/shamir-db-go/internal/named/form"
)

// operation is what every builder of an operation has.
type operation struct{ made draft.Object }

// Format shows what the operation does and to what, and none of the values.
func (op operation) Format(state fmt.State, _ rune) { op.made.Show(state) }

// Operation is for the packages of this module.
func (op operation) Operation() form.Part { return op.made.Part() }

// Op is an operation without further steps.
type Op struct{ operation }

func newOp(call string, members ...string) draft.Object {
	return draft.Operation("admin.Op", call, members...)
}

// flagged is an operation that has nothing to say but its name.
func flagged(call, member string) Op {
	return Op{operation{newOp(call, member).Set(member, true)}}
}

// GatedOp is an operation that the server does only when it is confirmed.
type GatedOp struct{ operation }

func newGated(call string, members ...string) draft.Object {
	return draft.Operation("admin.GatedOp", call, append(members, "hmac")...)
}

// Confirm says that the operation is meant, see the package comment.
func (op GatedOp) Confirm() GatedOp {
	op.made = confirmed(op.made)
	return op
}

func confirmed(made draft.Object) draft.Object { return made.Set("hmac", draft.Confirmed) }

// CreateUserOp is the operation that CreateUser makes. It needs Confirm.
type CreateUserOp struct{ operation }

// CreateUser makes a user with a password. It needs Confirm. A user reads and writes
// nothing until somebody gives him rights, see Chmod.
func CreateUser(name, password string) CreateUserOp {
	made := draft.Operation("admin.CreateUserOp", "CreateUser", "create_user", "password", "roles", "database", "hmac")
	made = made.Named("create_user", name, "a user").Put("password", secret(password), "password")
	return CreateUserOp{operation{made.Set("roles", []any{})}}
}

// secret takes a password. A refusal never shows it.
func secret(password string) form.Part {
	part := form.Part{Tree: password, Err: form.Text(password)}
	if password == "" {
		part.Err = form.Refuse("the password is empty")
	}
	return part
}

// Roles gives the user labels, which mean something to the application and not to the
// server. `superuser` and `replicator` are none of them: see GrantSuperuserRequest and
// GrantReplicatorRequest.
func (op CreateUserOp) Roles(roles ...string) CreateUserOp {
	op.made = op.made.Append("roles", labels(roles), "Roles")
	return op
}

func labels(roles []string) form.Part {
	part := draft.Names(roles, "a role")
	for i, role := range roles {
		if err := label(role).Err; part.Err == nil && err != nil {
			part.Err = form.In(err, form.Item("name", i))
		}
	}
	return part
}

// The roles that are rights.
const (
	superuser  = "superuser"
	replicator = "replicator"
)

// label takes a role that is a label. The two others are rights of their own: as labels they
// would be there and give nothing, or a user would be made without them.
func label(role string) form.Part {
	part := draft.Name(role, "a role")
	switch role {
	case superuser:
		part.Err = form.Refuse("superuser is no label but a right: GrantSuperuserRequest gives it, RevokeSuperuserRequest takes it")
	case replicator:
		part.Err = form.Refuse("replicator is no label but a right: GrantReplicatorRequest gives it, RevokeReplicatorRequest takes it")
	}
	return part
}

// Database notes the database that the user belongs to. It gives him no rights there, and
// its owner none over him: over the network only a superuser makes and manages users.
func (op CreateUserOp) Database(name string) CreateUserOp {
	op.made = op.made.Put("database", draft.Name(name, "a database"), "Database")
	return op
}

// Confirm says that the operation is meant, see the package comment.
func (op CreateUserOp) Confirm() CreateUserOp {
	op.made = confirmed(op.made)
	return op
}

// DropOp removes something that may be missing.
type DropOp struct{ operation }

// IfExists makes it no error that there is none; the reply says which it was.
func (op DropOp) IfExists() DropOp {
	op.made = op.made.Set("if_exists", true)
	return op
}

// Confirm says that the operation is meant, see the package comment.
func (op DropOp) Confirm() DropOp {
	op.made = confirmed(op.made)
	return op
}

// DropUser removes a user. It needs Confirm. One that owns something stays: Chown gives
// that to somebody else first.
func DropUser(name string) DropOp {
	made := draft.Operation("admin.DropOp", "DropUser", "drop_user", "hmac", "if_exists")
	return DropOp{operation{made.Named("drop_user", name, "a user")}}
}

// ListUsers lists the users of the server with their numbers, which Chown and the groups take.
func ListUsers() Op { return Op{operation{newOp("ListUsers", "list").Set("list", "users")}} }

// GrantRole gives a user a label, see CreateUserOp.Roles. It needs Confirm.
func GrantRole(role, user string) GatedOp {
	return roleOp("GrantRole", "grant_role", role, user, label(role).Err)
}

// RevokeRole takes a label from a user. It needs Confirm. It also takes the label
// `replicator`, which other clients can give and which means nothing: the right of this name
// stays until RevokeReplicatorRequest.
func RevokeRole(role, user string) GatedOp {
	var err error
	if role != replicator {
		err = label(role).Err
	}
	return roleOp("RevokeRole", "revoke_role", role, user, err)
}

func roleOp(call, member, role, user string, err error) GatedOp {
	made := newGated(call, member, "user").Named(member, role, "a role").Note(err)
	return GatedOp{operation{made.Put("user", draft.Name(user, "a user"), "user")}}
}

// Group names a group of users.
type Group struct {
	part form.Part
	// about is the name or the number.
	about string
}

// GroupNamed is the group of this name.
func GroupNamed(name string) Group {
	part := draft.Part("admin.Group", "name").Put("name", draft.Name(name, "a group")).Part()
	return Group{part: part, about: form.Quote("name", name)}
}

// GroupWithID is the group of this number, which the reply to CreateGroup has. It keeps
// the number when it is renamed.
func GroupWithID(id uint64) Group {
	part := draft.Part("admin.Group", "id").Set("id", id).Part()
	return Group{part: part, about: fmt.Sprintf("id %d", id)}
}

// Format shows the name or the number.
func (g Group) Format(state fmt.State, _ rune) { form.Show(state, "admin.Group", g.about) }

func (g Group) given() form.Part {
	if g.about == "" {
		return form.Part{Err: form.Refuse("it is empty: it is made by GroupNamed or GroupWithID")}
	}
	return g.part
}

// CreateGroup makes a group without members. It needs Confirm. The reply has its number,
// which Chgrp takes.
func CreateGroup(name string) GatedOp {
	return GatedOp{operation{newGated("CreateGroup", "create_group").Named("create_group", name, "a group")}}
}

// DropGroup removes a group. It needs Confirm.
func DropGroup(group Group) DropOp {
	made := draft.Operation("admin.DropOp", "DropGroup", "drop_group", "if_exists", "hmac")
	return DropOp{operation{made.Put("drop_group", group.given(), "group")}}
}

// RenameGroup gives a group another name. It needs Confirm. Members and rights stay.
func RenameGroup(group Group, to string) GatedOp {
	made := newGated("RenameGroup", "rename_group", "to").Put("rename_group", group.given(), "group")
	return GatedOp{operation{made.Put("to", draft.Name(to, "a group"), "to")}}
}

// AddGroupMember adds a user to a group. It needs Confirm. The user is given by his
// number, which AccessTree and ListUsers have: names are not taken here.
func AddGroupMember(group Group, user uint64) GatedOp {
	return memberOp("AddGroupMember", "add_group_member", group, user)
}

// RemoveGroupMember takes a user out of a group, see AddGroupMember. It needs Confirm.
func RemoveGroupMember(group Group, user uint64) GatedOp {
	return memberOp("RemoveGroupMember", "remove_group_member", group, user)
}

func memberOp(call, member string, group Group, user uint64) GatedOp {
	made := newGated(call, member, "user").Put(member, group.given(), "group")
	return GatedOp{operation{made.Set("user", user)}}
}
