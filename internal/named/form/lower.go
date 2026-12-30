package form

import (
	"errors"
	"fmt"
	"reflect"
	"strings"

	"github.com/shamir-db/shamir-db-go/internal/named"
	"github.com/shamir-db/shamir-db-go/internal/named/tree"
	"github.com/shamir-db/shamir-db-go/value"
)

// languageVersion is the version of the query language that this module speaks.
const languageVersion = 5

// Request is the body of a whole request. The public type of a package has it as its only
// field:
//
//	type Request struct{ body form.Request }
//
//	func (r Request) Named() ([]byte, error)          { return r.body.Named(refuse) }
//	func (r Request) Format(state fmt.State, _ rune) { r.body.Show(state, "admin.Request") }
//	func refuse(place, reason string) error           { return &query.Error{Place: place, Reason: reason} }
//	func init()                                       { form.Register(refuse, func(r Request) form.Request { return r.body }) }
type Request struct {
	part Hidden[Part]
	// op and db are what a log may show.
	op, db string
}

// NewRequest makes a request with this name. fill adds its members in their order; those
// that Version and Database add stand first.
func NewRequest(op string, fill func(o *Object)) Request {
	var o Object
	o.Set("op", op)
	fill(&o)
	db, _ := memberOf(o.members, "db").(string)
	return Request{part: Hide(o.Part()), op: op, db: db}
}

func (r Request) given() Part {
	if r.part.IsEmpty() {
		return Part{Err: Refuse("the request is empty: a variable of the type Request was never set")}
	}
	return r.part.Get()
}

// Version adds the version of the query language, for a request that has one.
func (o *Object) Version() { o.Set("query_version", int64(languageVersion)) }

// Database adds the database of a request.
func (o *Object) Database(name string) {
	o.Put("db", Part{Tree: name, Err: Name(name, "the database")}, "db")
}

// Refusal makes the public error of a package: where the mistake is and what is wrong.
type Refusal func(place, reason string) error

// Show writes the request for a log: its name and its database, and none of its values.
func (r Request) Show(state fmt.State, name string) {
	about := fmt.Sprintf("op: %q", r.op)
	if r.db != "" {
		about += ", db: " + tree.Quote(r.db)
	}
	Show(state, name, about)
}

// Lower gives the request to the client, without a way through text.
func (r Request) Lower(refuse Refusal) (*named.Request, error) {
	part := r.given()
	root, _ := part.Tree.(value.Object)
	err := part.Err
	var lowered *named.Request
	if err == nil {
		lowered, err = named.New(root)
	}
	if err != nil {
		return nil, r.explain(err, refuse)
	}
	return lowered, nil
}

// Named gives the JSON text of the request.
func (r Request) Named(refuse Refusal) ([]byte, error) {
	if _, err := r.Lower(refuse); err != nil {
		return nil, err
	}
	text, err := tree.Write(r.given().Tree)
	if err != nil {
		return nil, r.explain(err, refuse)
	}
	return text, nil
}

// explain says where a mistake is and what is wrong. A refusal of package named is placed
// in the words that a builder has for the same place of the request.
func (r Request) explain(err error, refuse Refusal) error {
	var mistake *Mistake
	var refused *named.Error
	switch {
	case errors.As(err, &mistake):
		return refuse(strings.Join(mistake.Steps, ": "), mistake.Reason)
	case errors.As(err, &refused):
		return refuse(strings.Join(words(r.given().Tree, refused.Path), ": "), refused.Message)
	}
	return refuse("", err.Error())
}

// lowerings are the public types of requests. They are registered while the program
// starts and only read afterwards.
var lowerings = map[reflect.Type]func(request any) (*named.Request, error){}

// Register tells how a public type of request is lowered. The package of the type calls
// it once, in its init: a method would show the caller what only this module can use.
func Register[Public any](refuse Refusal, body func(Public) Request) {
	lowerings[reflect.TypeFor[Public]()] = func(request any) (*named.Request, error) {
		return body(request.(Public)).Lower(refuse)
	}
}

// IsRegistered reports whether Lower knows the type of a request.
func IsRegistered(request any) bool {
	_, known := lowerings[reflect.TypeOf(request)]
	return known
}

// Lower gives the client what it sends for a request of any public package.
func Lower(request any) (*named.Request, error) {
	lower, known := lowerings[reflect.TypeOf(request)]
	if !known {
		return nil, Refuse("a value of the Go type %T is no request", request)
	}
	return lower(request)
}
