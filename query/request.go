package query

import (
	"fmt"

	"github.com/shamir-db/shamir-db-go/internal/named"
	"github.com/shamir-db/shamir-db-go/internal/named/form"
	"github.com/shamir-db/shamir-db-go/internal/named/tree"
	"github.com/shamir-db/shamir-db-go/value"
)

// Error is a mistake in a request that was not sent.
type Error struct {
	// Place leads to the mistake from the outermost call, in calls, parameters and names
	// of the caller: `operation "adults": Where: field "age": Gte`.
	Place string
	// Reason says what is wrong there.
	Reason string
}

func (e *Error) Error() string {
	if e.Place == "" {
		return "query: " + e.Reason
	}
	return "query: " + e.Place + ": " + e.Reason
}

// languageVersion is the version of the query language that this package speaks.
const languageVersion = 5

// Request is a whole request to a database, ready for the client that sends it. It does
// not change, so it may be sent several times and by many goroutines.
type Request struct {
	part form.Part
	// op and db are what a log may show.
	op, db string
}

// newRequest makes a request; db is empty for one that has no database.
func newRequest(op, db string, fill func(o *form.Object)) Request {
	var o form.Object
	o.Set("op", op)
	fill(&o)
	return Request{part: o.Part(), op: op, db: db}
}

// inDatabase adds the version of the language and the database.
func inDatabase(o *form.Object, db string) {
	o.Fail(form.In(form.Name(db, "the database"), "db"))
	o.Set("query_version", int64(languageVersion))
	o.Set("db", db)
}

// ExecuteRequest is the request that runs a batch in a database.
func ExecuteRequest(db string, batch Batch) Request {
	return newRequest("execute", db, func(o *form.Object) {
		inDatabase(o, db)
		o.Put("batch", batch.body())
	})
}

// CreateCursorRequest is the request that opens a cursor, which keeps one view of the
// table on the server and hands it out page by page. Its reply is the first page, of at
// most pageSize records.
//
// The cursor makes the pages itself, so the query has no Limit, Offset, Page or After. It
// reads the moment in which it was opened, so AsOf, History, WithVersion and Explain are
// refused too.
func CreateCursorRequest(db string, query Query, pageSize uint32) Request {
	return newRequest("create_cursor", db, func(o *form.Object) {
		inDatabase(o, db)
		part := query.Operation()
		if part.Err == nil {
			part.Err = query.forCursor()
		}
		o.Put("query", part, "query")
		if pageSize == 0 {
			o.Fail(form.In(form.Refuse("a page has at least one record"), "pageSize"))
		}
		o.Set("page_size", uint64(pageSize))
	})
}

// FetchNextRequest is the request for the next page of a cursor. A pageSize of 0 keeps
// that of CreateCursorRequest.
func FetchNextRequest(cursor uint64, pageSize uint32) Request {
	return newRequest("fetch_next", "", func(o *form.Object) {
		o.Set("cursor_id", cursor)
		if pageSize > 0 {
			o.Set("page_size", uint64(pageSize))
		}
	})
}

// CancelCursorRequest is the request that closes a cursor. One that is closed already is
// no error.
func CancelCursorRequest(cursor uint64) Request {
	return newRequest("cancel_cursor", "", func(o *form.Object) { o.Set("cursor_id", cursor) })
}

// Format shows the name of the request and its database, and none of the values.
func (r Request) Format(state fmt.State, _ rune) {
	about := fmt.Sprintf("op: %q", r.op)
	if r.db != "" {
		about += ", db: " + tree.Quote(r.db)
	}
	form.Show(state, "query.Request", about)
}

// Named gives the request as JSON text with names, the form that the other clients and
// tools of ShamirDB read too. An error is an *Error: the first mistake of the builders,
// or a reference that leads nowhere.
func (r Request) Named() ([]byte, error) {
	if _, err := r.lower(); err != nil {
		return nil, err
	}
	text, err := tree.Write(r.part.Tree)
	return text, r.explain(err)
}

func init() {
	form.Lower = func(request any) (*named.Request, error) {
		r, isRequest := request.(Request)
		if !isRequest {
			return nil, r.explain(form.Refuse("a value of the Go type %T is no request", request))
		}
		return r.lower()
	}
}

func (r Request) lower() (*named.Request, error) {
	if r.part.Err != nil {
		return nil, r.explain(r.part.Err)
	}
	root, _ := r.part.Tree.(value.Object)
	if root == nil {
		return nil, r.explain(form.Refuse("the request is empty: a variable of the type Request was never set"))
	}
	request, err := named.New(root)
	return request, r.explain(err)
}

// explain gives a mistake to the caller.
func (r Request) explain(err error) error {
	if err == nil {
		return nil
	}
	place, reason := form.Explain(r.part.Tree, err)
	return &Error{Place: place, Reason: reason}
}
