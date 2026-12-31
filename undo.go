package shamir

import (
	"context"
	"errors"
	"time"

	"github.com/shamir-db/shamir-db-go/internal/ids/naming"
	"github.com/shamir-db/shamir-db-go/internal/ids/outcome"
	"github.com/shamir-db/shamir-db-go/internal/named"
	"github.com/shamir-db/shamir-db-go/internal/named/form"
	"github.com/shamir-db/shamir-db-go/internal/transport/link"
	"github.com/shamir-db/shamir-db-go/query"
)

// Times of a request that ends something, see forEnding.
const (
	ending      = 5 * time.Second
	leastEnding = 2 * time.Second
)

// forEnding is the context of a request that ends a transaction, a cursor or a subscription.
// It has the time of ctx, but 2 seconds in any case: mostly the end of ctx is why something is
// ended. Without a deadline it is 5 seconds.
func forEnding(ctx context.Context) (context.Context, context.CancelFunc) {
	least, limit := time.Now().Add(leastEnding), ending
	if deadline, bounded := ctx.Deadline(); bounded {
		limit = max(leastEnding, time.Until(deadline))
	}
	own, cancel := context.WithTimeout(context.WithoutCancel(ctx), limit)
	stop := context.AfterFunc(ctx, func() { time.AfterFunc(time.Until(least), cancel) })
	return own, func() {
		stop()
		cancel()
	}
}

// built makes a request that no public package has a builder for.
func built(op string, fill func(o *form.Object)) (*named.Request, error) {
	lowered, err := form.NewRequest(op, fill).Lower(func(place, reason string) error {
		return &query.Error{Place: place, Reason: reason}
	})
	if err != nil {
		return nil, unbuilt(err)
	}
	return lowered, nil
}

// undo ends something over the link that it belongs to. late may be nil; it runs when the
// answer comes and ctx has ended before, with an error when the server has not even looked at the
// request, or has failed over it.
func (c *Client) undo(ctx context.Context, l *link.Link, request *named.Request, late func(err error)) error {
	effects := outcome.Of(request)
	encoded, err := request.Encode(nil)
	if err != nil {
		return failed(err, effects, NotApplied)
	}
	body, err := c.exchange.DoLate(ctx, l, encoded.Body, func(_ []byte, err error) {
		if late != nil {
			late(err)
		}
	})
	if err != nil {
		return failed(err, effects, NotApplied)
	}
	opened, err := naming.NewPlan(request, nil).Open(body)
	if err != nil {
		return failed(err, effects, NotApplied)
	}
	if refusal := opened.Refusal(); refusal != nil {
		return refusalOf(refusal)
	}
	return nil
}

// late names a reply that nobody waits for any more. It asks the server for no names: whoever
// calls it may keep Close waiting.
func (s sent) late(reply []byte) (*naming.Reply, error) {
	opened, err := s.plan.Open(reply)
	if err != nil {
		return nil, err
	}
	return opened.Named(s.scope, naming.Values, true)
}

// isUnclear reports whether nobody knows if the server has carried out a request, or still will.
func isUnclear(err error) bool {
	var request *link.RequestError
	return errors.As(err, &request) && request.Outcome == link.Unknown
}

// isUnderWay reports whether only the caller of a request has gone: then whoever hears its answer
// late is told how it ends.
func isUnderWay(err error) bool {
	var request *link.RequestError
	return errors.As(err, &request) && request.UnderWay
}

// storesNothing is the error of a request that changes no data whatever becomes of it.
func storesNothing(err error) error {
	var failure *Error
	if errors.As(err, &failure) && failure.Outcome == OutcomeUnknown {
		failure.Outcome = NotApplied
	}
	return err
}

// changesNothing is the error of a request before which nothing can be in effect: also a reply
// that says the server has carried it out.
func changesNothing(err error) error {
	var failure *Error
	if errors.As(err, &failure) {
		failure.Outcome = NotApplied
	}
	return err
}

// isOver reports whether a link takes no more requests.
func isOver(l *link.Link) bool {
	select {
	case <-l.Over():
		return true
	default:
		return false
	}
}
