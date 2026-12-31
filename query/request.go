package query

import (
	"fmt"
	"time"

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

// VisibilityWait is when a committed version has to be visible to every new reader.
// Its zero value is invalid; use StrictVisibility or BoundedVisibility.
type VisibilityWait struct {
	mode    string
	timeout time.Duration
}

// StrictVisibility waits until every new reader sees the committed version.
func StrictVisibility() VisibilityWait { return VisibilityWait{mode: "strict"} }

// BoundedVisibility waits for at most limit, in whole milliseconds. A commit is still
// successful when the limit is reached; its transaction reports that visibility is pending.
func BoundedVisibility(limit time.Duration) VisibilityWait {
	return VisibilityWait{mode: "bounded", timeout: limit}
}

func (wait VisibilityWait) part() form.Part {
	switch wait.mode {
	case "strict":
		return form.Part{Tree: value.Object{{Name: "mode", Value: "strict"}}}
	case "bounded":
		if wait.timeout < 0 || wait.timeout%time.Millisecond != 0 {
			return form.Part{Err: form.In(form.Refuse("%s is not a number of whole milliseconds", wait.timeout), "BoundedVisibility")}
		}
		return form.Part{Tree: value.Object{
			{Name: "mode", Value: "bounded"},
			{Name: "timeout_ms", Value: uint64(wait.timeout / time.Millisecond)},
		}}
	default:
		return form.Part{Err: form.Refuse("the wait is empty: use StrictVisibility or BoundedVisibility")}
	}
}

// BeginRequest opens a transaction in repo. Without an isolation argument the server's
// default is used; otherwise exactly one of Snapshot, Serializable or Pessimistic is written.
func BeginRequest(db, repo string, isolation ...Isolation) Request {
	return Request{form.NewRequest("tx_begin", func(o *form.Object) {
		o.Version()
		o.Database(db)
		o.Put("repo", form.Part{Tree: repo, Err: form.Name(repo, "a repository")}, "repo")
		switch {
		case len(isolation) > 1:
			o.Fail(form.Refuse("at most one isolation level is given"))
		case len(isolation) == 1:
			switch isolation[0] {
			case Snapshot, Serializable, Pessimistic:
				o.Set("isolation", string(isolation[0]))
			default:
				o.Fail(form.In(form.Refuse("%q is not one of snapshot, serializable, pessimistic", isolation[0]), "isolation"))
			}
		}
	})}
}

// ExecuteInRequest runs a batch in an open transaction. Its aliases and operations are
// checked in the same way as ExecuteRequest.
func ExecuteInRequest(db string, txHandle uint64, batch Batch) Request {
	return Request{form.NewRequest("tx_execute", func(o *form.Object) {
		o.Version()
		o.Database(db)
		o.Set("tx_handle", txHandle)
		o.Put("batch", batch.body())
	})}
}

// CommitRequest commits an open transaction. An optional visibility wait asks the server
// to wait for new readers; without one, the server's default applies.
func CommitRequest(db string, txHandle uint64, visibility ...VisibilityWait) Request {
	return Request{form.NewRequest("tx_commit", func(o *form.Object) {
		o.Version()
		o.Database(db)
		o.Set("tx_handle", txHandle)
		if len(visibility) > 1 {
			o.Fail(form.Refuse("at most one visibility wait is given"))
		} else if len(visibility) == 1 {
			o.Put("visibility_wait", visibility[0].part(), "VisibilityWait")
		}
	})}
}

// RollbackRequest gives an open transaction up.
func RollbackRequest(db string, txHandle uint64) Request {
	return Request{form.NewRequest("tx_rollback", func(o *form.Object) {
		o.Database(db)
		o.Set("tx_handle", txHandle)
	})}
}

// WaitVisibleRequest asks the server to wait until version is visible to every new reader.
// Exactly one visibility wait is required.
func WaitVisibleRequest(db, repo string, version uint64, visibility ...VisibilityWait) Request {
	return Request{form.NewRequest("wait_for_visibility", func(o *form.Object) {
		o.Version()
		o.Database(db)
		o.Put("repo", form.Part{Tree: repo, Err: form.Name(repo, "a repository")}, "repo")
		o.Set("version", version)
		switch len(visibility) {
		case 0:
			o.Fail(form.Refuse("one visibility wait is required"))
		case 1:
			o.Put("visibility_wait", visibility[0].part(), "VisibilityWait")
		default:
			o.Fail(form.Refuse("exactly one visibility wait is required"))
		}
	})}
}

// PingRequest checks whether the server is reachable.
func PingRequest() Request { return Request{form.NewRequest("ping", func(*form.Object) {})} }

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
