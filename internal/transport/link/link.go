// Package link is one connection with a session: it opens the channel, logs in or
// continues a session, writes signed requests, and hands the replies to those who
// asked. It sends nothing twice and knows no names, no types of requests and no
// reconnect; package keeper has the last one.
package link

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/shamir-db/shamir-db-go/internal/session/fault"
	"github.com/shamir-db/shamir-db-go/internal/session/frame"
	"github.com/shamir-db/shamir-db-go/internal/session/login"
	"github.com/shamir-db/shamir-db-go/internal/transport/channel"
)

// Link is one connection with a session. It is for many goroutines. Two
// goroutines of its own read and write; both are gone when Close returns, and
// also when the connection has ended by itself.
type Link struct {
	channel channel.Channel
	session *login.Session
	resumed bool
	push    func(frame.Push)

	writeTimeout time.Duration
	farewell     time.Duration

	// slots has one element for every request the server may be working on.
	slots chan struct{}
	// queue is not buffered: what it took, the writer has.
	queue chan *request
	// over is closed when the link ends, gone when its goroutines have left.
	over chan struct{}
	gone chan struct{}
	// wrote is closed when the writer has left.
	wrote chan struct{}

	mu      sync.Mutex
	waiting map[uint32]*request
	lastID  uint32
	err     error
}

// request waits for its reply. One that nobody waits for any more stays until the
// reply comes: its number is in use, and the server still works on it.
type request struct {
	id    uint32
	body  []byte
	reply chan reply
}

type reply struct {
	body []byte
	err  error
}

// Outcome says what is known about a request without a reply.
type Outcome uint8

const (
	// Unknown: the server may have carried the request out, or may still do so.
	Unknown Outcome = iota
	// NotApplied: the server did not carry the request out and never will.
	NotApplied
)

// String names the outcome.
func (o Outcome) String() string {
	if o == NotApplied {
		return "not applied"
	}
	return "outcome unknown"
}

// RequestError is why a request has no reply.
type RequestError struct {
	Outcome Outcome
	Err     error
}

// Error describes the cause and the outcome.
func (e *RequestError) Error() string { return e.Err.Error() + " (" + e.Outcome.String() + ")" }

// Unwrap returns the cause.
func (e *RequestError) Unwrap() error { return e.Err }

// CodeClosed is the code of ErrClosed.
const CodeClosed = "closed"

// ErrClosed says that this program has closed the link.
var ErrClosed error = fault.New(fault.Local, CodeClosed, "", "the connection was closed by this program")

func start(c Config, ch channel.Channel, session *login.Session, resumed bool) *Link {
	l := &Link{
		channel: ch, session: session, resumed: resumed, push: c.Push,
		writeTimeout: c.WriteTimeout, farewell: c.Farewell,
		slots: make(chan struct{}, c.InFlight), queue: make(chan *request),
		over: make(chan struct{}), gone: make(chan struct{}), wrote: make(chan struct{}),
		waiting: map[uint32]*request{},
	}
	go l.write()
	go l.read()
	return l
}

// Session is the session of the link: its account, the version of the query
// language, the dictionaries, the key for the tags of destructive operations and
// the preparation of a password change or of a new login key. Requests go through
// Do, never through its Send. Its secrets are gone once the link has ended.
func (l *Link) Session() *login.Session { return l.session }

// Resumed reports whether the link continues an earlier session. Else it has a new
// one, and nothing is left of the open transactions and cursors of the last.
func (l *Link) Resumed() bool { return l.resumed }

// Over is closed when the link has ended, for whatever reason.
func (l *Link) Over() <-chan struct{} { return l.over }

// Err is why the link has ended, ErrClosed after Close, and nil while it works.
func (l *Link) Err() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.err
}

// Do sends body as one request and returns the body of its reply. It waits while
// the server works on as many requests as it takes at once. body belongs to the
// link from now on, whatever Do returns, and is cleared: it may hold a password.
// Every error is a *RequestError. When ctx ends after the request was given to the
// connection, the request goes on without its caller.
func (l *Link) Do(ctx context.Context, body []byte) ([]byte, error) {
	given := false
	defer func() {
		if !given {
			clear(body)
		}
	}()
	if err := ctx.Err(); err != nil {
		return nil, notApplied(canceled(err))
	}
	select {
	case l.slots <- struct{}{}:
	case <-l.over:
		return nil, notApplied(l.Err())
	case <-ctx.Done():
		return nil, notApplied(canceled(ctx.Err()))
	}
	r, err := l.register(body)
	if err != nil {
		return nil, notApplied(err)
	}
	select {
	case l.queue <- r:
		given = true
	case <-l.over:
		return nil, notApplied(l.Err())
	case <-ctx.Done():
		l.take(r.id)
		return nil, notApplied(canceled(ctx.Err()))
	}
	select {
	case got := <-r.reply:
		return got.body, got.err
	case <-ctx.Done():
	}
	// A reply that is there counts more than a deadline that has passed.
	select {
	case got := <-r.reply:
		return got.body, got.err
	default:
		return nil, &RequestError{Outcome: Unknown, Err: canceled(ctx.Err())}
	}
}

// register gives the request a number that no other one has.
func (l *Link) register(body []byte) (*request, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.err != nil {
		return nil, l.err
	}
	for {
		l.lastID++
		if _, used := l.waiting[l.lastID]; !used {
			break
		}
	}
	r := &request{id: l.lastID, body: body, reply: make(chan reply, 1)}
	l.waiting[r.id] = r
	return r, nil
}

// take removes a request and makes room for another one.
func (l *Link) take(id uint32) *request {
	l.mu.Lock()
	defer l.mu.Unlock()
	r := l.waiting[id]
	if r != nil {
		delete(l.waiting, id)
		<-l.slots
	}
	return r
}

// Close ends the link and waits for its goroutines. The session stays on the
// server until it runs out; a resume state taken before can continue it.
func (l *Link) Close() {
	l.end(ErrClosed)
	<-l.gone
}

// EndSession is Close after a logout or a password change: the session is over,
// and no resume state of it works any more.
func (l *Link) EndSession() {
	l.Close()
	l.session.End()
}

// end is the one way to the end of a link; only its first call counts. What was
// given to the connection has an unknown outcome.
func (l *Link) end(err error) {
	l.mu.Lock()
	if l.err != nil {
		l.mu.Unlock()
		return
	}
	l.err = err
	waiting := l.waiting
	l.waiting = nil
	close(l.over)
	l.mu.Unlock()
	for _, r := range waiting {
		r.reply <- reply{err: &RequestError{Outcome: Unknown, Err: err}}
	}
	farewell := l.farewell
	if err != ErrClosed {
		farewell = 0
	}
	l.channel.Close(farewell)
}

func notApplied(err error) error { return &RequestError{Outcome: NotApplied, Err: err} }

// read is the goroutine that reads. It is the last to leave.
func (l *Link) read() {
	defer close(l.gone)
	for {
		payload, err := l.channel.Read(context.Background(), frame.MaxAfterLogin)
		if err == nil {
			err = l.handle(payload)
		}
		if err != nil {
			l.end(err)
			break
		}
	}
	<-l.wrote
	// Nobody sends any more. A resume state keeps its own copy of the secrets.
	l.session.Wipe()
}

// handle gives one frame of the server to whom it is for.
func (l *Link) handle(payload []byte) error {
	got, err := frame.ReadReply(payload)
	switch {
	case err != nil:
		return err
	case got.Push != nil:
		if l.push != nil {
			l.push(*got.Push)
		}
		return nil
	case !got.ID.Set:
		// It answers some request, and nobody can say which: that one would wait
		// for ever.
		if got.Refusal != nil {
			return got.Refusal.Err()
		}
		return fault.New(fault.Protocol, fault.CodeMismatch, "reply", "the server sent a reply without the number of its request")
	}
	r := l.take(got.ID.Value)
	if r == nil {
		if err := l.Err(); err != nil {
			return err
		}
		return fault.New(fault.Protocol, fault.CodeMismatch, "reply", "the server answered a request that does not wait")
	}
	if got.Refusal == nil {
		r.reply <- reply{body: got.Response.Body}
		return nil
	}
	refusal := got.Refusal.Err()
	switch got.Refusal.Code {
	case codeRateLimited:
		r.reply <- reply{err: notApplied(refusal)}
		return nil
	case codeSessionExpired, codeSessionInvalidated:
		// The server closes now, and what else waits gets no reply. First the end:
		// who hears of it asks for another link, and Invalidated waits for a request
		// that is being written.
		l.end(refusal)
		r.reply <- reply{err: notApplied(refusal)}
		l.session.Invalidated()
		return refusal
	}
	r.reply <- reply{err: &RequestError{Outcome: Unknown, Err: refusal}}
	return nil
}

// Codes with which the server refuses a request before it looks at its body.
const (
	codeRateLimited        = "rate_limited"
	codeSessionExpired     = "session_expired"
	codeSessionInvalidated = "session_invalidated"
)

// bytesPerSecond is the slowest connection a large request still waits for. The
// server gives its replies the same.
const bytesPerSecond = 128 << 10

// write is the goroutine that writes.
func (l *Link) write() {
	defer close(l.wrote)
	for {
		select {
		case <-l.over:
			return
		case r := <-l.queue:
			if err := l.send(r); err != nil {
				l.end(err)
				return
			}
		}
	}
}

// send writes one request. An error ends the link.
func (l *Link) send(r *request) error {
	defer clear(r.body)
	limit := l.writeTimeout + time.Duration(len(r.body)/bytesPerSecond)*time.Second
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	defer cancel()
	begun := false
	err := l.session.Send(r.id, r.body, func(payload []byte) error {
		begun = true
		return l.channel.Write(ctx, payload)
	})
	if err == nil {
		return nil
	}
	if begun {
		// Its outcome is unknown, like that of the others.
		return err
	}
	if waiting := l.take(r.id); waiting != nil {
		waiting.reply <- reply{err: notApplied(err)}
	}
	if errors.Is(err, fault.ErrTooLarge) {
		return nil
	}
	return err
}
