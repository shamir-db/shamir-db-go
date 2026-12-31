package shamir

import (
	"context"
	"errors"
	"fmt"

	"github.com/shamir-db/shamir-db-go/internal/ids/naming"
	"github.com/shamir-db/shamir-db-go/internal/ids/outcome"
	"github.com/shamir-db/shamir-db-go/internal/named"
	"github.com/shamir-db/shamir-db-go/internal/named/form"
	"github.com/shamir-db/shamir-db-go/query"
)

// Request is a whole request: a query.Request or that of another package of builders, or a
// NamedJSON.
type Request interface {
	// Named gives the request as JSON text with names, the form that the other clients and
	// tools of ShamirDB read too.
	Named() ([]byte, error)
}

// NamedJSON is a request that is written as text, see NAMED_FORM.md of the server. Its field
// names are looked up and registered like those of a builder. It is not a restricted or
// read-only form: it can request every operation allowed to the logged-in user, and
// `"hmac": "confirm"` confirms an operation that destroys something or gives rights. Do not
// send NamedJSON made by an untrusted source unless that source is trusted to exercise all of
// the user's rights.
type NamedJSON string

// Named gives the text as it is. It is read, and refused, when it is sent.
func (text NamedJSON) Named() ([]byte, error) { return []byte(text), nil }

// Format shows how long the text is, whatever the verb is: a log is no place for the values
// in it. string(text) gives them.
func (text NamedJSON) Format(state fmt.State, _ rune) {
	_, _ = fmt.Fprintf(state, "shamir.NamedJSON(%d bytes)", len(text))
}

// lower reads a request without a way through text where it is one of this module.
func lower(request Request) (*named.Request, error) {
	if request == nil {
		return nil, invalid("the request is nil", nil)
	}
	if form.IsRegistered(request) {
		lowered, err := form.Lower(request)
		if err != nil {
			return nil, unbuilt(err)
		}
		return lowered, nil
	}
	text, err := request.Named()
	if err != nil {
		return nil, unbuilt(err)
	}
	lowered, err := named.Parse(text)
	if err != nil {
		return nil, failed(err, outcome.Effects{}, NotApplied)
	}
	return lowered, nil
}

// unbuilt is the error of a request whose builder has found a mistake.
func unbuilt(err error) *Error {
	failure := invalid(err.Error(), err)
	var mistake *query.Error
	if errors.As(err, &mistake) {
		failure.Place, failure.Message = mistake.Place, mistake.Reason
	}
	return failure
}

// Do sends a request and gives its reply. A request that the server refuses, and a
// transaction that it does not commit, is an *Error, never a reply.
//
// The end of ctx ends the waiting, not the work: the protocol has no word for "cancel this
// request". What the server has begun it carries out, so the outcome of a write is unknown
// then, and the request keeps its place among Limits.Requests until the server has answered.
// An operator can end a batch by the number that the list of activities shows. A ctx without a
// deadline gets the one of Limits.Request.
//
// When the session sends more requests than the server takes in a second, some of them wait a
// moment, as long as their ctx lets them. A request that was only waiting when it ended is
// NotApplied, and errors.Is finds ErrRateLimited.
//
// The client learns the ids of the field names by itself. A request that only reads never
// makes new names; one that writes registers those that are new, under the rights of the
// user, and they stay although the write is refused afterwards. One read registers names: a
// full history (query.Query.History without Select) needs `_version` and `_ts`, under which
// the server puts the number and the time of each version. When the user may not register
// them, the read goes on, and Result.Unnumbered says so.
//
// A subscription is refused: Client.Subscribe makes one, and gives something to read it with.
func (c *Client) Do(ctx context.Context, request Request) (*Reply, error) {
	lowered, err := lower(request)
	if err != nil {
		return nil, err
	}
	got, err := c.run(ctx, lowered, naming.Values)
	if err != nil {
		return nil, uncommittedYet(lowered, err)
	}
	return replyOf(got.reply, lowered, got.scope), nil
}

// uncommittedYet corrects the error of a batch of a transaction: its writes are not in effect
// because the server has carried it out. Only what is administrative is.
func uncommittedYet(request *named.Request, err error) error {
	var failure *Error
	if request.Op() != "tx_execute" || !errors.As(err, &failure) || failure.Outcome != Applied {
		return err
	}
	if effects := outcome.Of(request); !effects.Administers() || effects.Writes() {
		failure.Outcome = OutcomeUnknown
	}
	return err
}

// maxText bounds the named text of a reply. The server sends at most 16 MiB of numbers.
const maxText = 128 << 20

// DoNamed sends a request that is written as named JSON and gives the reply as named JSON,
// for programs that pass both on. It can request every operation allowed to the logged-in user;
// it is not read-only or a permissions boundary. In particular, `"hmac": "confirm"` is honored
// and the client supplies the session's confirmation tag, including for operations that destroy
// something or give rights. Do not pass untrusted request text to DoNamed. When the server has
// refused the request, there is an *Error, and the text is the reply of the kind `error` that
// says the same. In a full history that the user may not register the names for, see Do, the
// versions lack `_version` and `_ts`.
func (c *Client) DoNamed(ctx context.Context, request []byte) ([]byte, error) {
	lowered, err := lower(NamedJSON(request))
	if err != nil {
		return nil, err
	}
	got, err := c.run(ctx, lowered, naming.Tree)
	err = uncommittedYet(lowered, err)
	if got.reply == nil {
		return nil, err
	}
	text, tooLarge := got.reply.Text(maxText)
	if tooLarge != nil && err == nil {
		return nil, uncommittedYet(lowered, &Error{Code: ErrResultTooLarge, Message: tooLarge.Error(), Outcome: Applied, Err: tooLarge})
	}
	return text, err
}

// Execute runs a batch in a database and gives the results by their aliases. The operations
// on the work of the server itself, such as the list of activities, stand alone in their
// batch and have a reply of their own kind: they are for Run or Do.
func (c *Client) Execute(ctx context.Context, db string, batch query.Batch) (*Results, error) {
	reply, err := c.Do(ctx, query.ExecuteRequest(db, batch))
	if err != nil {
		return nil, err
	}
	if reply.Results == nil {
		return nil, &Error{Code: ErrProtocol, Message: "the reply is a " + reply.Kind + " and no batch: use Run or Do", Outcome: Applied}
	}
	return reply.Results, nil
}

// alone is the alias of the operation of Run.
const alone = "result"

// Run runs one operation in a database.
func (c *Client) Run(ctx context.Context, db string, op query.Operation) (*Result, error) {
	reply, err := c.Do(ctx, query.ExecuteRequest(db, query.NewBatch().Add(alone, op)))
	if err != nil {
		return nil, err
	}
	if reply.Results == nil {
		// Operations on the server itself have a reply of their own kind.
		return &Result{Alias: alone, Receipt: reply.Members, Unread: reply.Unread}, nil
	}
	result := reply.Results.Get(alone)
	if result == nil {
		return nil, &Error{Code: ErrProtocol, Message: "the server has left out the result of the operation", Outcome: Applied}
	}
	return result, nil
}

// Fetch runs one operation and decodes its result, see Decode. What is no part of the rows,
// such as the members of a newer server or the good rows beside corrupt ones, is in the Result
// of Run:
//
//	adults, err := shamir.Fetch[[]User](ctx, client, "app", query.From("users").Where(...))
func Fetch[T any](ctx context.Context, c *Client, db string, op query.Operation) (T, error) {
	result, err := c.Run(ctx, db, op)
	if err != nil {
		var none T
		return none, err
	}
	return Decode[T](result)
}
