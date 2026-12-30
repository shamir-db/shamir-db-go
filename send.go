package shamir

import (
	"context"
	"errors"
	"math/rand/v2"
	"slices"
	"strings"
	"time"

	"github.com/shamir-db/shamir-db-go/internal/ids/dictionary"
	"github.com/shamir-db/shamir-db-go/internal/ids/naming"
	"github.com/shamir-db/shamir-db-go/internal/ids/outcome"
	"github.com/shamir-db/shamir-db-go/internal/named"
	"github.com/shamir-db/shamir-db-go/internal/named/tree"
	"github.com/shamir-db/shamir-db-go/internal/session/crypto"
	"github.com/shamir-db/shamir-db-go/internal/transport/link"
)

// sent is what a request leaves for its reply, and for the pages and pushes that follow it.
type sent struct {
	plan *naming.Plan
	// scope has the dictionaries that the request has declared.
	scope *dictionary.Scope
	link  *link.Link
}

// answer is the reply to a request. With an error it may have the reply that refuses.
type answer struct {
	sent
	reply *naming.Reply
}

// run sends a request until it is answered or trying again is of no use. Every error is an
// *Error.
func (c *Client) run(ctx context.Context, request *named.Request, form naming.Form) (answer, error) {
	ctx, cancel := c.bounded(ctx, request)
	defer cancel()
	effects := outcome.Of(request)
	for try := 0; ; try++ {
		got, err := c.send(ctx, request, effects, form)
		var failure *Error
		if err == nil || !errors.As(err, &failure) || !failure.Retryable || failure.Outcome != NotApplied || try >= c.limits.Retries {
			return got, err
		}
		if pause(ctx, try) != nil {
			return got, err
		}
	}
}

// pause waits before another try: from a tenth of a second to five, of which chance takes up
// to half away, so that those who were refused together do not come back together.
func pause(ctx context.Context, try int) error {
	const first, longest = 100 * time.Millisecond, 5 * time.Second
	whole := longest
	if try < 6 {
		whole = min(whole, first<<try)
	}
	timer := time.NewTimer(whole - rand.N(whole/2))
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// longOperations are run by the server to their end, whatever the limits of a batch say.
var longOperations = strings.Fields("create_index rename_index rename_table set_table_schema add_schema_rule " +
	"remove_schema_rule purge_history create_function alter_function check_function create_validator")

func isLong(operations []named.Operation) bool {
	return slices.ContainsFunc(operations, func(op named.Operation) bool {
		return slices.Contains(longOperations, op.Name) || isLong(op.Operations) ||
			op.Name == "application_schema" && op.Detail == "apply_application_schema_migration"
	})
}

// bounded gives a request without a deadline the one of the client.
func (c *Client) bounded(ctx context.Context, request *named.Request) (context.Context, context.CancelFunc) {
	limit := c.limits.Request
	if _, has := ctx.Deadline(); has || limit < 0 || limit == 0 && isLong(request.Operations()) {
		return ctx, func() {}
	}
	if limit == 0 {
		limit = defaultRequest
	}
	return context.WithTimeout(ctx, limit)
}

// send sends a request once, and once more when the server has refused the dictionaries that
// it declares: then nothing of it has run.
func (c *Client) send(ctx context.Context, request *named.Request, effects outcome.Effects, form naming.Form) (answer, error) {
	c.retire(request)
	// Whatever becomes of the request, what it drops or renames is not trusted after it.
	defer c.retire(request)
	first, err := c.once(ctx, request, effects, form)
	var failure *Error
	if err == nil || first.scope == nil || len(request.Wanted()) == 0 || !errors.As(err, &failure) ||
		failure.Code != ErrDictionaryMismatch || failure.Outcome != NotApplied {
		return first, err
	}
	c.names.Forget(first.scope)
	second, again := c.once(ctx, request, effects, form)
	if errors.Is(again, ErrTransactionNotFound) {
		// The first refusal has ended the transaction, because its repository is gone.
		return first, err
	}
	return second, again
}

// once sends a request once and names the reply.
func (c *Client) once(ctx context.Context, request *named.Request, effects outcome.Effects, form naming.Form) (answer, error) {
	var got answer
	if c.isClosed() {
		return got, errClosed()
	}
	fail := func(err error) (answer, error) { return got, failed(err, effects, NotApplied) }
	// First, because its session may bring dictionaries.
	if _, err := c.exchange.Link(ctx); err != nil {
		return fail(err)
	}
	db, _ := request.DB()
	scope, err := c.names.Resolve(ctx, db, request.Wanted())
	if err != nil {
		return fail(err)
	}
	// Learning takes a while, and the link may be another one by now.
	l, err := c.exchange.Link(ctx)
	if err != nil {
		return fail(err)
	}
	// The tags belong to the session of the link that the request goes over.
	signed, err := request.Confirm(tagger(func() crypto.Secret { return l.Session().Identity() }))
	if err != nil {
		return fail(err)
	}
	encoded, err := signed.Encode(scope.Names())
	if err != nil {
		return fail(err)
	}
	got.sent = sent{plan: naming.NewPlan(request, encoded.Repos), scope: scope, link: l}
	cursor, opened := c.cursorOf(request)
	if opened != nil {
		got.plan, got.scope = opened.plan.Next(request), opened.scope
	}
	body, err := c.exchange.Do(ctx, l, encoded.Body)
	if err != nil {
		return fail(err)
	}
	reply, err := c.name(ctx, body, got.sent, form)
	if err != nil {
		return got, err
	}
	got.reply = reply
	if reply.Refusal != nil {
		return got, refusalOf(reply.Refusal)
	}
	c.keepCursor(cursor, got)
	return got, nil
}

// name reads the reply to a request and gives it its names. By then the request has run, and
// the error says so.
func (c *Client) name(ctx context.Context, body []byte, s sent, form naming.Form) (*naming.Reply, error) {
	opened, err := s.plan.Open(body)
	left := outcomeOf(opened.Outcome)
	unreadable := func(err error) error {
		return &Error{Code: ErrProtocol, Message: "the reply can not be read: " + err.Error(), Outcome: left, Err: err}
	}
	if err != nil {
		return nil, unreadable(err)
	}
	reply, err := opened.Named(s.scope, form, false)
	var unnamed *naming.Unnamed
	if errors.As(err, &unnamed) {
		learned := c.names.Read(ctx, s.scope, unnamed.IDs)
		reply, err = opened.Named(s.scope, form, true)
		if errors.As(err, &unnamed) && learned != nil {
			return nil, failed(learned, outcome.Effects{}, left)
		}
	}
	if err != nil {
		return nil, unreadable(err)
	}
	return reply, nil
}

// cursorOf finds the request that has opened the cursor of a `fetch_next`. A `cancel_cursor`
// ends it here too.
func (c *Client) cursorOf(request *named.Request) (id uint64, opened *sent) {
	op := request.Op()
	if op != "fetch_next" && op != "cancel_cursor" {
		return 0, nil
	}
	// A text may write a large number as a tag; what is no number was refused before.
	switch view, _ := tree.Look(request.Get("cursor_id"), nil); view.Kind {
	case tree.Int:
		id = uint64(view.Int)
	case tree.Uint:
		id = view.Uint
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if op == "cancel_cursor" {
		delete(c.cursors, id)
		return id, nil
	}
	return id, c.cursors[id]
}

// maxCursors bounds the cursors that nobody reads to their end or cancels. The server allows
// far fewer.
const maxCursors = 1 << 12

// keepCursor remembers how the rows of a cursor are named, as long as there are more.
func (c *Client) keepCursor(id uint64, got answer) {
	if got.reply.Kind != "cursor_page" {
		return
	}
	if id == 0 {
		id = unsigned(got.reply.Get("cursor_id"))
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if got.reply.Get("has_more") != true {
		delete(c.cursors, id)
	} else if len(c.cursors) < maxCursors {
		c.cursors[id] = &got.sent
	}
}

// retire gives up the dictionaries that the operations of a request end or replace: another
// repository of the same name has other ids.
func (c *Client) retire(request *named.Request) {
	db, _ := request.DB()
	for name, operation := range request.Entries() {
		var subject, to string
		switch name {
		case "create_db", "drop_db", "rename_db", "create_repo", "drop_repo", "rename_repo":
			for _, member := range operation {
				switch text, _ := member.Value.(string); member.Name {
				case name:
					subject = text
				case "to":
					to = text
				}
			}
		default:
			continue
		}
		for _, gone := range []string{subject, to} {
			switch {
			case gone == "":
			case strings.HasSuffix(name, "_db"):
				c.names.ForgetRepo(gone, "")
			default:
				c.names.ForgetRepo(db, gone)
			}
		}
	}
}

// control sends the requests of the dictionaries.
func (c *Client) control(ctx context.Context, request *named.Request) (reply any, refused string, err error) {
	effects := outcome.Of(request)
	l, err := c.exchange.Link(ctx)
	if err != nil {
		return nil, "", failed(err, effects, NotApplied)
	}
	encoded, err := request.Encode(nil)
	if err != nil {
		return nil, "", failed(err, effects, NotApplied)
	}
	body, err := c.exchange.Do(ctx, l, encoded.Body)
	if err != nil {
		return nil, "", failed(err, effects, NotApplied)
	}
	opened, err := naming.NewPlan(request, nil).Open(body)
	if err != nil {
		return nil, "", failed(err, effects, NotApplied)
	}
	if refusal := opened.Refusal(); refusal != nil {
		failure := refusalOf(refusal)
		if failure.Code == ErrPermissionDenied {
			// The operation is one of the client, not of the user, who has no access to the
			// names.
			failure.Code = ErrAccessDenied
		}
		return nil, string(failure.Code), failure
	}
	return opened.Tree(), "", nil
}
