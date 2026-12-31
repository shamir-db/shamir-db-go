// Package named reads the named form of a request: field names instead of ids, labels
// and aliases instead of slots. It makes of it the numeric MessagePack that the server
// reads.
//
//	Parse(text), New(tree)    the form is checked, no name is resolved yet
//	Request.Wanted            the field names of each repository, to read or to register
//	Request.Encode(names)     the bytes, and the scope table that they have
//
// The form is that of the server repository (NAMED_FORM.md beside its Rust crate
// shamir-query-named), and this package refuses what the crate refuses, in the same
// place. A request that the server would refuse never gets past the first step, so no
// name is registered for it. The package has no dictionary and does no I/O: the caller
// resolves the names between the two steps. A request is JSON text, or a tree of Go
// values that was never text; see package value and the package tree here. The numbers
// and defaults come from package schema, as those of the numeric codec do.
//
// The other half of the form are the replies: package naming turns the ids and slots of a
// decoded one back into names, labels and aliases. Request.Operations and Encoded.Repos
// keep what a request has numbered for them.
package named

import (
	"errors"
	"fmt"
	"iter"
	"slices"

	"github.com/shamir-db/shamir-db-go/internal/msgpack"
	"github.com/shamir-db/shamir-db-go/internal/named/lower"
	"github.com/shamir-db/shamir-db-go/internal/named/tree"
	"github.com/shamir-db/shamir-db-go/internal/wire"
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

// maxRepos is how many repositories one request declares at most.
const maxRepos = 1000

// Operation is what a request has numbered in one of its operations.
type Operation = lower.Operation

// Request is a request that the server takes and whose names have no ids yet. It does
// not change, so several dictionaries may be tried on it, also at once.
type Request struct {
	root any
	// repos are the repositories to declare.
	repos      []string
	readsOnly  bool
	wanted     Wanted
	operations []Operation
}

// Encoded is a request as it is sent.
type Encoded struct {
	Body []byte
	// Repos is the scope table of the body: the place of a repository in it is its
	// slot, by which a fault or a reflected field names it. A repository without a
	// dictionary is not in it.
	Repos []string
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
	if err := checkRepos(request.repos); err != nil {
		return nil, err
	}
	// The same walk as that of Encode, so none of them sees a form the other does not.
	// Its ids are made up, all else is what will be sent.
	names := &collector{repos: map[string]*asked{}}
	for _, repo := range request.repos {
		names.repo(repo)
	}
	lowered, err := lower.Request(root, names, request.repos, request.readsOnly)
	if err == nil {
		err = checkLowered(lowered.Tree)
	}
	if err == nil {
		err = checkRepos(names.order)
	}
	if err != nil {
		return nil, err
	}
	request.repos = names.order
	for _, repo := range names.order {
		request.wanted = append(request.wanted, WantedRepo{Repo: repo, Fields: names.repos[repo].fields})
	}
	request.operations, err = lower.Operations(root)
	return request, err
}

func checkRepos(repos []string) error {
	if len(repos) > maxRepos {
		return atRoot(KindLimit, "a request addresses at most %d repositories", maxRepos)
	}
	return nil
}

// atRoot is a refusal of the whole request.
func atRoot(kind Kind, format string, args ...any) error {
	return (*tree.Place)(nil).Fail(kind, format, args...)
}

// checkLowered refuses what the walk has no rule for and the server would refuse. The
// numeric form has numbers instead of names, so the place is the whole request.
func checkLowered(request any) error {
	if _, err := msgpack.Measure(request, wire.RequestLimits()); err != nil {
		return atRoot(KindLimit, "the server refuses this request: %v", err)
	}
	err := wire.Check("DbRequest", request)
	var refusal *wire.Refusal
	switch {
	case err == nil:
		return nil
	case !errors.As(err, &refusal):
		return atRoot(KindInternal, "%v", err)
	case refusal.Limit:
		return atRoot(KindLimit, "the server refuses this request: %v", err)
	}
	return atRoot(KindShape, "the server refuses this request: %v", err)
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

// Format shows the name of the request and its database, whatever the verb is: the
// values may be passwords and signatures, and a log is no place for them.
func (request Request) Format(state fmt.State, _ rune) {
	db, ok := request.DB()
	if !ok {
		_, _ = fmt.Fprintf(state, "named.Request{op: %q}", request.Op())
		return
	}
	_, _ = fmt.Fprintf(state, "named.Request{op: %q, db: %q}", request.Op(), tree.Clip(db))
}

// Get gives a value of the request by the names that lead to it from its root, or nil. The
// caller must not change it.
func (request *Request) Get(path ...string) any {
	node := request.root
	for _, name := range path {
		node, _ = tree.Get(node, name)
	}
	return node
}

// Entries are the operations of a batch with their names, those inside of nested bodies
// after the one that holds the body. The caller must not change them.
func (request *Request) Entries() iter.Seq2[string, value.Object] {
	return func(yield func(string, value.Object) bool) {
		eachEntry(request.Get("batch", "queries"), request.operations, yield)
	}
}

func eachEntry(queries any, operations []Operation, yield func(string, value.Object) bool) bool {
	entries, _ := queries.(value.Object)
	for slot, entry := range entries {
		operation, isObject := entry.Value.(value.Object)
		if !isObject || slot >= len(operations) {
			continue
		}
		name := operations[slot].Name
		if !yield(name, operation) {
			return false
		}
		if name != "batch" && name != "for_each" {
			continue
		}
		body, _ := tree.Get(operation, name)
		inner, _ := tree.Get(body, "queries")
		if !eachEntry(inner, operations[slot].Operations, yield) {
			return false
		}
	}
	return true
}

// Confirmed stands in the member `hmac` of an operation that its author has confirmed. The
// server wants a tag there that belongs to the session, so whoever sends the request puts
// it in the place of this word.
const Confirmed = "confirm"

// Confirm gives the request with a tag in the place of every Confirmed. tag makes one for
// an operation of a batch in the database db, or for a request that is no batch and has no
// database. When nothing is confirmed, it is the same request.
func (request *Request) Confirm(tag func(db string, operation value.Object) (string, error)) (*Request, error) {
	root, _ := request.root.(value.Object)
	db, _ := request.DB()
	c := confirmer{db: db, tag: tag}
	confirmed, err := c.operation(root)
	if err == nil && confirmed == nil {
		confirmed, err = c.inside(root, "batch")
	}
	if err != nil || confirmed == nil {
		return request, err
	}
	signed := *request
	signed.root = confirmed
	return &signed, nil
}

// confirmer puts tags into copies: a request does not change. Its methods give nil for what
// needs none.
type confirmer struct {
	db  string
	tag func(db string, operation value.Object) (string, error)
}

func (c confirmer) operation(operation value.Object) (value.Object, error) {
	at := slices.IndexFunc(operation, func(member value.Member) bool {
		return member.Name == "hmac" && member.Value == any(Confirmed)
	})
	if at < 0 {
		return nil, nil
	}
	tag, err := c.tag(c.db, operation)
	if err != nil {
		return nil, err
	}
	return replaced(operation, at, tag), nil
}

// inside confirms the operations of the body that a member of around holds.
func (c confirmer) inside(around value.Object, name string) (value.Object, error) {
	at := slices.IndexFunc(around, func(member value.Member) bool { return member.Name == name })
	if at < 0 {
		return nil, nil
	}
	body, _ := around[at].Value.(value.Object)
	list := slices.IndexFunc(body, func(member value.Member) bool { return member.Name == "queries" })
	if list < 0 {
		return nil, nil
	}
	entries, _ := body[list].Value.(value.Object)
	var signed value.Object
	for slot, entry := range entries {
		operation, _ := entry.Value.(value.Object)
		confirmed, err := c.operation(operation)
		for _, holder := range []string{"batch", "for_each"} {
			if err == nil && confirmed == nil {
				confirmed, err = c.inside(operation, holder)
			}
		}
		if err != nil {
			return nil, err
		}
		if confirmed == nil {
			continue
		}
		if signed == nil {
			signed = slices.Clone(entries)
		}
		signed[slot].Value = confirmed
	}
	if signed == nil {
		return nil, nil
	}
	return replaced(around, at, replaced(body, list, signed)), nil
}

func replaced(object value.Object, at int, with any) value.Object {
	object = slices.Clone(object)
	object[at].Value = with
	return object
}

// Wanted are the names that the request needs. The caller must not change them.
func (request *Request) Wanted() Wanted { return request.wanted }

// Operations are the operations of the request by their slots, or the one read of a
// cursor or of a record. The caller must not change them.
func (request *Request) Operations() []Operation { return request.operations }

// Encode writes the request with the ids of these dictionaries.
func (request *Request) Encode(names Names) (Encoded, error) {
	lowered, err := lower.Request(request.root, newLookup(names, request.wanted), request.repos, request.readsOnly)
	if err != nil {
		return Encoded{}, err
	}
	body, err := msgpack.EncodeWithin(lowered.Tree, wire.RequestLimits())
	if err != nil {
		return Encoded{}, atRoot(KindLimit, "the server refuses this request: %v", err)
	}
	return Encoded{Body: body, Repos: lowered.Repos}, nil
}
