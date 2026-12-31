package query

import (
	"fmt"

	"github.com/shamir-db/shamir-db-go/internal/named/form"
	"github.com/shamir-db/shamir-db-go/value"
)

// Error is a mistake in a request that was not sent.
type Error struct {
	// Place leads to the mistake from the outermost call, in calls, parameters and names
	// of the caller: `operation "adults": Where: field "age": Gte`.
	Place string
	// Reason says what is wrong there. It never quotes a value of the caller.
	Reason string
}

// Error gives the place and the reason.
func (e *Error) Error() string {
	if e.Place == "" {
		return "query: " + e.Reason
	}
	return "query: " + e.Place + ": " + e.Reason
}

func refuse(place, reason string) error { return &Error{Place: place, Reason: reason} }

// Request is a whole request to a database, ready for the client that sends it. It does
// not change, so it may be sent several times and by many goroutines.
type Request struct{ body form.Request }

func init() { form.Register(refuse, func(r Request) form.Request { return r.body }) }

// Format shows the name of the request and its database, and none of the values.
func (r Request) Format(state fmt.State, _ rune) { r.body.Show(state, "query.Request") }

// Named gives the request as JSON text with names, the form that the other clients and
// tools of ShamirDB read too. An error is an *Error: the first mistake of the builders,
// or a reference that leads nowhere.
func (r Request) Named() ([]byte, error) { return r.body.Named(refuse) }

// ExecuteRequest is the request that runs a batch in a database.
func ExecuteRequest(db string, batch Batch) Request {
	return Request{form.NewRequest("execute", func(o *form.Object) {
		o.Version()
		o.Database(db)
		o.Put("batch", batch.body())
	})}
}

// GetRecordRequest is the request for one record of a table by its id, without a batch.
func GetRecordRequest(db, repo, table string, id value.RecordID) Request {
	return Request{form.NewRequest("get_record", func(o *form.Object) {
		o.Database(db)
		o.Put("repo", form.Part{Tree: repo, Err: form.Name(repo, "a repository")}, "repo")
		o.Put("table", form.Part{Tree: table, Err: form.Name(table, "a table")}, "table")
		o.Set("key", id[:])
	})}
}

// CreateCursorRequest is the request that opens a cursor, which keeps one view of the
// table on the server and hands it out page by page. Its reply is the first page, of at
// most pageSize records.
//
// The cursor makes the pages itself, so the query has no Limit, Offset, Page or After. It
// reads the moment in which it was opened, so AsOf, History, WithVersion and Explain are
// refused too.
func CreateCursorRequest(db string, query Query, pageSize uint32) Request {
	return Request{form.NewRequest("create_cursor", func(o *form.Object) {
		o.Version()
		o.Database(db)
		part := query.Operation()
		if part.Err == nil {
			part.Err = query.forCursor()
		}
		o.Put("query", part, "query")
		if pageSize == 0 {
			o.Fail(form.In(form.Refuse("a page has at least one record"), "pageSize"))
		}
		o.Set("page_size", uint64(pageSize))
	})}
}

// FetchNextRequest is the request for the next page of a cursor. A pageSize of 0 keeps
// that of CreateCursorRequest.
func FetchNextRequest(cursor uint64, pageSize uint32) Request {
	return Request{form.NewRequest("fetch_next", func(o *form.Object) {
		o.Set("cursor_id", cursor)
		if pageSize > 0 {
			o.Set("page_size", uint64(pageSize))
		}
	})}
}

// CancelCursorRequest is the request that closes a cursor. One that is closed already is
// no error.
func CancelCursorRequest(cursor uint64) Request {
	return Request{form.NewRequest("cancel_cursor", func(o *form.Object) { o.Set("cursor_id", cursor) })}
}
