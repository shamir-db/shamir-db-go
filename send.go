package shamir

import (
	"context"
	"errors"
	"fmt"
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
	"github.com/shamir-db/shamir-db-go/value"
)

// sent is what a request leaves for its reply, and for the pages and pushes that follow it.
type sent struct {
	plan *naming.Plan
	// scope has the dictionaries that the request has declared.
	scope *dictionary.Scope
	link  *link.Link
	// session is that of the link, see Client.sessionOf.
	session uint64
}

// answer is the reply to a request. With an error it may have the reply that refuses.
type answer struct {
	sent
	reply *naming.Reply
}

// carrier takes the body of a request to the server and gives that of the reply. The request
// was written for the link in s, and body belongs to the carrier.
type carrier func(ctx context.Context, s sent, body []byte) ([]byte, error)

// run sends a request until it is answered or trying again is of no use. Every error is an
// *Error.
func (c *Client) run(ctx context.Context, request *named.Request, form naming.Form) (answer, error) {
	if err := sendable(request); err != nil {
		return answer{}, err
	}
	return c.runBy(ctx, request, form, func(ctx context.Context, s sent, body []byte) ([]byte, error) {
		switch endOf(request, s.link.Session().Account()) {
		case endsSession:
			return c.exchange.DoEnding(ctx, s.link, body, func(reply []byte) bool { return s.isAnswered(reply, "sessions_ended") })
		case mayEndSession:
			return c.exchange.DoDoubting(ctx, s.link, body, s.mayHaveApplied)
		}
		return c.exchange.Do(ctx, s.link, body)
	})
}

// runBy is run for a request that belongs to a link or a session, or whose reply matters also
// when nobody waits for it any more. The caller has asked sendable where that is needed.
func (c *Client) runBy(ctx context.Context, request *named.Request, form naming.Form, by carrier) (answer, error) {
	ctx, cancel := c.bounded(ctx, request)
	defer cancel()
	effects := outcome.Of(request)
	for try := 0; ; try++ {
		got, err := c.send(ctx, request, effects, form, by)
		var failure *Error
		if err == nil || !errors.As(err, &failure) || !failure.Retryable || failure.Outcome != NotApplied || try >= c.limits.Retries {
			return got, err
		}
		if pause(ctx, try) != nil {
			return got, err
		}
	}
}

// sendable refuses what the server takes and this client can not carry out, and a read that the
// server is certain to refuse in the middle of its batch.
func sendable(request *named.Request) error {
	created := createdBy(request)
	if page := request.Get("query", "pagination"); request.Op() == "create_cursor" && page != nil {
		if mode, _ := tree.Get(page, "mode"); mode != any("None") {
			return invalid("a cursor gives all rows, page by page, and the server would ignore the limit, the offset or the page of its query", nil)
		}
	}
	for name := range request.Entries() {
		if name == "subscribe" {
			return invalid("a subscription is made by Client.Subscribe: here nobody would read what the server sends", nil)
		}
	}
	for _, repo := range request.Wanted() {
		isNamed := func(field named.WantedField) bool { return field.Use != named.Wish }
		if created[repo.Repo] && slices.ContainsFunc(repo.Fields, isNamed) {
			return invalid(fmt.Sprintf("the batch makes the repository %q itself, or gives its name to another one, so the numbers of its field names are not known yet: "+
				"do that in a batch before", repo.Repo), nil)
		}
	}
	return afterAnIndex(request)
}

// createdBy are the repositories that a request makes, or renames to. What the client knows
// under such a name belongs to another one, which the same batch may drop.
func createdBy(request *named.Request) map[string]bool {
	created := map[string]bool{}
	for name, operation := range request.Entries() {
		switch name {
		case "create_repo":
			created[textOf(operation, name)] = true
		case "rename_repo":
			created[textOf(operation, "to")] = true
		}
	}
	return created
}

func textOf(operation value.Object, name string) string {
	member, _ := tree.Get(operation, name)
	text, _ := tree.TextOf(member)
	return text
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
	if own := ownTime(request); own > 0 {
		limit = max(limit, own+margin)
	}
	return context.WithTimeout(ctx, limit)
}

// ownTime is the time that a batch asks for itself, or 0.
func ownTime(request *named.Request) time.Duration {
	// The server gives an hour at most.
	const longest = 3600
	var seconds uint64
	switch view, _ := tree.Look(request.Get("batch", "limits", "max_execution_time_secs"), nil); view.Kind {
	case tree.Int:
		seconds = uint64(max(view.Int, 0))
	case tree.Uint:
		seconds = view.Uint
	}
	return time.Duration(min(seconds, longest)) * time.Second
}

// send sends a request once, and once more when the server has refused the dictionaries that
// it declares: then nothing of it has run.
func (c *Client) send(ctx context.Context, request *named.Request, effects outcome.Effects, form naming.Form, by carrier) (answer, error) {
	c.retire(request)
	// Whatever becomes of the request, what it drops or renames is not trusted after it.
	defer c.retire(request)
	first, err := c.once(ctx, request, effects, form, by)
	c.forgetStale(first, err)
	var failure *Error
	if first.scope == nil || len(request.Wanted()) == 0 || !errors.As(err, &failure) ||
		failure.Code != ErrDictionaryMismatch || failure.Outcome != NotApplied {
		return first, err
	}
	second, again := c.once(ctx, request, effects, form, by)
	c.forgetStale(second, again)
	if errors.Is(again, ErrTransactionNotFound) {
		// The first refusal has ended the transaction, because its repository is gone.
		return first, err
	}
	return second, again
}

// stale are the refusals after which the dictionaries of a request are not trusted: one of
// them is gone, by a restart of the server too, or does not have an id that the server knows.
var stale = []Code{ErrDictionaryMismatch, "unknown_field_id", "repository_replaced", ErrUnknownRepo, ErrUnknownDatabase}

// forgetStale gives up the dictionaries of a request that was refused for them, whatever
// else is left of it. Otherwise every later request would declare them again.
func (c *Client) forgetStale(got answer, err error) {
	is := func(code Code) bool { return errors.Is(err, code) }
	if err != nil && got.scope != nil && slices.ContainsFunc(stale, is) {
		c.names.Forget(got.scope)
	}
}

// once sends a request once and names the reply.
func (c *Client) once(ctx context.Context, request *named.Request, effects outcome.Effects, form naming.Form, by carrier) (answer, error) {
	var got answer
	if c.isClosed() {
		return got, errClosed()
	}
	fail := func(err error) (answer, error) { return got, failed(err, effects, NotApplied) }
	// First, because its session may bring dictionaries.
	l, err := c.exchange.Link(ctx)
	if err != nil {
		return fail(err)
	}
	db, _ := request.DB()
	created := createdBy(request)
	wanted := slices.DeleteFunc(slices.Clone(request.Wanted()), func(repo named.WantedRepo) bool { return created[repo.Repo] })
	rested := l.Rested()
	scope, err := c.names.Resolve(ctx, db, wanted)
	if err != nil {
		failure := failed(err, effects, NotApplied)
		if ctx.Err() != nil && l.Refused(rested) != nil {
			holdCanceledNameFailure(failure)
		}
		return got, failure
	}
	// Learning takes a while, and the link may be another one by now.
	if l, err = c.exchange.Link(ctx); err != nil {
		return fail(err)
	}
	// A confirmed request can ask the session for its identity. Do not do so once nobody
	// waits for this request any more.
	if err := ctx.Err(); err != nil {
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
	got.sent = sent{plan: naming.NewPlan(request, encoded.Repos), scope: scope, link: l, session: c.sessionOf(l)}
	cursor, isCursor := cursorOf(request)
	var body []byte
	// Without a session the link is over, and Do says so: that is no word about the cursor.
	if isCursor && got.session != 0 {
		opened := c.openedBy(cursor, got.session)
		switch {
		case opened != nil:
			got.plan, got.scope = opened.plan.Next(request), opened.scope
		case request.Op() == "cancel_cursor":
			// It is closed already, or the number is that of an earlier session and may be
			// another cursor in this one. So the client gives the answer of the server.
			clear(encoded.Body)
			if body, err = naming.CursorClosed(cursor); err != nil {
				return fail(err)
			}
		default:
			clear(encoded.Body)
			return got, &Error{Code: ErrCursorNotFound, Message: fmt.Sprintf("the session has no cursor %d: it was read to its end, "+
				"cancelled, not used for too long, or opened in an earlier session", cursor), Outcome: NotApplied}
		}
	}
	if body == nil {
		if body, err = by(ctx, got.sent, encoded.Body); err != nil {
			return fail(err)
		}
	}
	reply, err := c.name(ctx, body, got.sent, form)
	if err != nil {
		return got, err
	}
	got.reply = reply
	if reply.Refusal != nil {
		err := refusalOf(reply.Refusal)
		if isCursor && (err.Code == ErrCursorNotFound || err.Code == ErrCursorExpired) {
			c.dropCursor(cursor, got.session)
		}
		return got, err
	}
	if request.Op() == "cancel_cursor" {
		c.dropCursor(cursor, got.session)
	}
	c.keepCursor(cursor, got)
	return got, nil
}

func holdCanceledNameFailure(failure *Error) {
	if failure.Code == ErrCanceled {
		failure.held()
	}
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

// cursorOf is the cursor that a `fetch_next` or a `cancel_cursor` names.
func cursorOf(request *named.Request) (id uint64, isCursor bool) {
	if op := request.Op(); op != "fetch_next" && op != "cancel_cursor" {
		return 0, false
	}
	// A text may write a large number as a tag; what is no number was refused before.
	switch view, _ := tree.Look(request.Get("cursor_id"), nil); view.Kind {
	case tree.Int:
		id = uint64(view.Int)
	case tree.Uint:
		id = view.Uint
	}
	return id, true
}

// openedBy is the request of this session that has opened a cursor, or nil. The numbers
// begin anew when the server does, so the cursor of an earlier session may have the number
// of another one now.
func (c *Client) openedBy(id, session uint64) *sent {
	c.mu.Lock()
	defer c.mu.Unlock()
	if opened := c.cursors.get(id); opened != nil && opened.session == session {
		return opened
	}
	return nil
}

func (c *Client) dropCursor(id, session uint64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if opened := c.cursors.get(id); opened != nil && opened.session == session {
		c.cursors.drop(id)
	}
}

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
	switch {
	case got.session != c.begun:
		// Another session has begun meanwhile.
	case got.reply.Get("has_more") != true:
		c.cursors.drop(id)
	default:
		c.cursors.keep(id, &got.sent)
	}
}

// retire gives up the dictionaries that the operations of a request end or replace: another
// repository of the same name has other ids.
func (c *Client) retire(request *named.Request) {
	db, _ := request.DB()
	for name, operation := range request.Entries() {
		switch name {
		case "create_db", "drop_db", "rename_db", "create_repo", "drop_repo", "rename_repo":
		default:
			continue
		}
		for _, gone := range []string{textOf(operation, name), textOf(operation, "to")} {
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
