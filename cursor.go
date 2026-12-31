package shamir

import (
	"context"
	"errors"
	"fmt"
	"iter"
	"sync/atomic"

	"github.com/shamir-db/shamir-db-go/internal/ids/naming"
	"github.com/shamir-db/shamir-db-go/internal/transport/link"
	"github.com/shamir-db/shamir-db-go/query"
)

// CursorOption changes a cursor of Client.Cursor: PageSize.
type CursorOption func(*cursorSettings)

type cursorSettings struct{ pageSize uint32 }

// defaultPage is a page of small records in one frame of the network, more or less.
const defaultPage = 500

// PageSize is how many records the server sends at once, 500 by default. The server takes
// 10,000 at most. A page has to fit into an answer, which holds 16 MiB: a larger one breaks the
// connection.
func PageSize(records uint32) CursorOption {
	return func(s *cursorSettings) { s.pageSize = records }
}

// Cursor gives the rows of a query page by page. All of them are those of the moment in which
// it was opened, whatever is written meanwhile. SetPageSize changes the size requested for later
// pages; it does not change the first page, which Cursor has already fetched.
//
// The server ends a cursor that asks for no page for a minute, and each one after 10 minutes,
// and allows 16 at once.
//
// What a page costs it depends on the query. Without OrderBy, GroupBy, Distinct, CountTotal and
// aggregates it goes on behind the last record. With OrderBy of one field that has a ddl.Sorted
// index, and without Where, it reads only the page, until somebody writes what changes the index.
// For every other cursor it reads the whole table for each page.
type Cursor struct {
	client *Client
	// link is the one that has brought the last page.
	link    *link.Link
	session uint64
	id      uint64
	first   *Result
	// more: the server has the cursor still. It changes only in the loop, or in Close before
	// one has begun.
	more bool
	// pageSize changes the size of future pages; the first page is already read.
	pageSize atomic.Uint32
	// used: somebody has begun to read or has closed it.
	used atomic.Bool
}

// Cursor opens a cursor for a query and gets its first page. The query has no Limit, Offset,
// Page or After: the server would ignore them, so they are refused here. It reads the present
// moment, so AsOf and History are refused too.
//
//	cursor, err := client.Cursor(ctx, "app", query.From("users").OrderBy(query.Field("name").Asc()))
//	if err != nil {
//		return err
//	}
//	for row, err := range cursor.Rows(ctx) {
//		if err != nil {
//			return err
//		}
//		...
//	}
//
// The function Rows gives values of a type of your own.
func (c *Client) Cursor(ctx context.Context, db string, read query.Query, options ...CursorOption) (*Cursor, error) {
	settings := cursorSettings{pageSize: defaultPage}
	for _, option := range options {
		if option != nil {
			option(&settings)
		}
	}
	lowered, err := lower(query.CreateCursorRequest(db, read, settings.pageSize))
	if err != nil {
		return nil, err
	}
	// giveUp ends the cursor of a page that nobody gets. Its number is all that is needed.
	giveUp := func(ctx context.Context, s sent, page []byte) {
		if opened, err := s.plan.Open(page); err == nil {
			unwanted := &Cursor{client: c, link: s.link, session: s.session}
			unwanted.id, unwanted.more = opened.Page()
			_ = unwanted.end(ctx)
		}
	}
	unread := func(context.Context) {}
	got, err := c.runBy(ctx, lowered, naming.Values, func(ctx context.Context, s sent, body []byte) ([]byte, error) {
		page, err := c.exchange.DoLate(ctx, s.link, body, func(page []byte, err error) {
			if err == nil {
				giveUp(context.Background(), s, page)
			}
		})
		unread = func(ctx context.Context) { giveUp(ctx, s, page) }
		return page, err
	})
	if err != nil {
		// Mostly there is no page. But when its rows can not be named, there is a cursor.
		unread(ctx)
		return nil, storesNothing(err)
	}
	page := replyOf(got.reply, lowered, got.scope)
	if page.Page == nil {
		return nil, &Error{Code: ErrProtocol, Message: "the server has answered with a " + page.Kind + " and no page", Outcome: NotApplied}
	}
	cur := &Cursor{client: c, link: got.link, session: got.session, id: page.Cursor, first: page.Page, more: page.More}
	cur.pageSize.Store(settings.pageSize)
	return cur, nil
}

// Rows gives the rows, once: a second loop gets an error. The next page is asked for when the
// rows of the last one are through. The end of the loop, however it comes, closes the cursor.
//
// An error is the last thing that the loop gets, and rows are missing after it; but one case
// goes on: records that the server could not read are told as an ErrDecode behind the others of
// their page. When the connection breaks between two pages, the cursor goes on if the session
// does. A page that was asked for just then ends the loop, also when the server never got the
// request, unless Limits.Retries lets the client ask again for such a one.
func (cur *Cursor) Rows(ctx context.Context) iter.Seq2[Row, error] {
	return func(yield func(Row, error) bool) {
		if !cur.used.CompareAndSwap(false, true) {
			yield(Row{}, invalid("the rows of a cursor are given once, and it was read or closed before: open another one", nil))
			return
		}
		page := cur.first
		cur.first = nil
		defer cur.end(ctx)
		for {
			for _, row := range page.Rows {
				if !yield(row, nil) {
					return
				}
			}
			if err := corruptIn(page); err != nil && !yield(Row{}, err) {
				return
			}
			if !cur.more {
				return
			}
			var err error
			if page, err = cur.next(ctx); err != nil {
				yield(Row{}, err)
				return
			}
		}
	}
}

// Rows gives the rows of a cursor as values of a type, see Decode. A row that does not fit is
// an error, after which the loop may go on:
//
//	for user, err := range shamir.Rows[User](ctx, cursor) {
//		...
//	}
func Rows[T any](ctx context.Context, cursor *Cursor) iter.Seq2[T, error] {
	return func(yield func(T, error) bool) {
		for row, err := range cursor.Rows(ctx) {
			var value T
			if err == nil {
				value, err = Decode[T](row)
			}
			if !yield(value, err) {
				return
			}
		}
	}
}

// corruptIn is the error of the records that a page lacks, or nil.
func corruptIn(page *Result) error {
	if len(page.Corrupt) == 0 {
		return nil
	}
	first := page.Corrupt[0]
	return &Error{Code: ErrDecode, Outcome: Applied, Message: fmt.Sprintf("the server could not read %d records of this page and has left them out, "+
		"the first of them is %s in the table %q", len(page.Corrupt), first.ID, first.Table)}
}

// next gets the next page.
func (cur *Cursor) next(ctx context.Context) (*Result, error) {
	pageSize := cur.pageSize.Load()
	lowered, err := lower(query.FetchNextRequest(cur.id, pageSize))
	if err != nil {
		return nil, err
	}
	got, err := cur.client.runBy(ctx, lowered, naming.Values, cur.inSession)
	var failure *Error
	if errors.As(err, &failure) {
		// The server may have given this page away, and the one after it would leave a gap.
		// So the cursor ends here, and no other try helps.
		failure.Retryable = false
		if failure.Code == ErrCursorNotFound || failure.Code == ErrCursorExpired {
			cur.more = false
		}
		return nil, storesNothing(err)
	}
	reply := replyOf(got.reply, lowered, got.scope)
	if reply.Page == nil || reply.Cursor != cur.id {
		return nil, &Error{Code: ErrProtocol, Message: "the server has answered with another thing than a page of the cursor", Outcome: NotApplied}
	}
	cur.link, cur.more = got.link, reply.More
	return reply.Page, nil
}

// inSession refuses to ask another session: a cursor of the same number there is another one.
func (cur *Cursor) inSession(ctx context.Context, s sent, body []byte) ([]byte, error) {
	// Without a session the link is over, and Do says so.
	if s.session != 0 && s.session != cur.session {
		clear(body)
		return nil, &Error{Code: ErrCursorNotFound, Outcome: NotApplied, Message: "the session of the cursor has ended with its connection, " +
			"and the rows that are left with it: open another cursor"}
	}
	return cur.client.exchange.Do(ctx, s.link, body)
}

// end closes the cursor on the server, when it is still there. Without a connection nothing is
// sent: the server ends it by itself.
func (cur *Cursor) end(ctx context.Context) error {
	if !cur.more {
		return nil
	}
	cur.more = false
	cur.client.dropCursor(cur.id, cur.session)
	lowered, err := lower(query.CancelCursorRequest(cur.id))
	if err != nil || isOver(cur.link) {
		return err
	}
	ctx, cancel := forEnding(ctx)
	defer cancel()
	return storesNothing(cur.client.undo(ctx, cur.link, lowered, nil))
}

// SetPageSize changes how many records the next page request asks for. The first page, and
// any page already received, is unchanged. A zero size is refused; the server takes at most
// 10,000 records per page and a page still has to fit in one answer.
func (cur *Cursor) SetPageSize(records uint32) error {
	if records == 0 {
		return invalid("a page has at least one record", nil)
	}
	cur.pageSize.Store(records)
	return nil
}

// Close ends a cursor that nobody has begun to read; the end of a loop over its rows does the
// same. A second Close does nothing. An error says that the server did not confirm the end: it
// ends the cursor by itself after a minute.
func (cur *Cursor) Close(ctx context.Context) error {
	if !cur.used.CompareAndSwap(false, true) {
		return nil
	}
	cur.first = nil
	return cur.end(ctx)
}
