// Package named reads the named form of a request: field names instead of ids, labels
// and aliases instead of slots. It makes of it the numeric MessagePack that the server
// reads.
//
//	Parse(text), New(tree)    the form is checked, no name is resolved yet
//	Request.Wanted            the field names of each repository, to read or to register
//	Request.Encode(names)     the bytes, with the scope table of the dictionaries
//
// The form is that of the server repository (NAMED_FORM.md beside its Rust crate
// shamir-query-named), and this package refuses what the crate refuses, in the same
// place. It has no dictionary and does no I/O: the caller resolves the names between
// the two steps. A request is JSON text, or a tree of Go values that was never text;
// see package value and the package tree here. The numbers and defaults come from
// package schema, as those of the numeric codec do.
//
// Replies are the other half of the form and still to come: a decoded reply with its
// ids and slots turned back into names, labels and aliases. They need the slots that a
// request has given to its labels, so a Request will keep them.
package named

import (
	"github.com/shamir-db/shamir-db-go/internal/named/lower"
	"github.com/shamir-db/shamir-db-go/internal/named/tree"
	"github.com/shamir-db/shamir-db-go/value"
)

// Error is a refusal: its kind, the place and what is wrong there.
type Error = tree.Error

// Kind is the class of a refusal.
type Kind = tree.Kind

// The classes of a refusal.
const (
	KindJSON     = tree.KindJSON
	KindLimit    = tree.KindLimit
	KindShape    = tree.KindShape
	KindName     = tree.KindName
	KindInternal = tree.KindInternal
)

// Request is a request whose form is right and whose names have no ids yet. It does not
// change, so several dictionaries may be tried on it, also at once.
type Request struct {
	root any
	// repos are the repositories of the scope table.
	repos     []string
	readsOnly bool
	wanted    Wanted
}

// Parse reads the JSON text of one request. Every error is an *Error.
func Parse(text []byte) (*Request, error) {
	root, err := tree.Parse(text)
	if err != nil {
		return nil, err
	}
	return newRequest(root)
}

// New reads a request from Go values: value.Object for an object, []any or value.List
// for an array, and the types of package value for what JSON writes as a tag. The tree
// must not change while the request is in use.
func New(root value.Object) (*Request, error) {
	if err := tree.Check(root); err != nil {
		return nil, err
	}
	return newRequest(root)
}

func newRequest(root any) (*Request, error) {
	request := &Request{root: root, repos: lower.Repositories(root), readsOnly: lower.ReadsOnly(root)}
	// The same walk as that of Encode, so none of them sees a form the other does not.
	names := &collector{repos: map[string]*asked{}}
	for _, repo := range request.repos {
		names.repo(repo)
	}
	if _, err := lower.Request(root, names, request.repos, request.readsOnly); err != nil {
		return nil, err
	}
	request.repos = names.order
	for _, repo := range names.order {
		request.wanted = append(request.wanted, WantedRepo{Repo: repo, Fields: names.repos[repo].fields})
	}
	return request, nil
}

// Op is the name of the request: `execute`, `ping`.
func (request *Request) Op() string {
	op, _ := tree.Get(request.root, "op")
	name, _ := op.(string)
	return name
}

// DB is the database of the repositories, if the request has one.
func (request *Request) DB() (name string, ok bool) {
	db, _ := tree.Get(request.root, "db")
	name, ok = db.(string)
	return name, ok
}

// Wanted are the names that the request needs. The caller must not change them.
func (request *Request) Wanted() Wanted { return request.wanted }

// Encode writes the request with the ids of these dictionaries.
func (request *Request) Encode(names Names) ([]byte, error) {
	lowered, err := lower.Request(request.root, lookup(names), request.repos, request.readsOnly)
	if err != nil {
		return nil, err
	}
	return lower.Encode(lowered)
}
