// Package link is one connection with a session: it opens the channel, logs in or
// continues a session, writes signed requests, and hands the replies to those who
// asked. It sends a request a second time only when the server has refused it for the
// number of requests, unread. It knows no names, no types of requests and no
// reconnect; package keeper has the last one.
package link

import (
	"context"
	"errors"
	"net"
	"sync"
	"sync/atomic"
	"time"

	"github.com/shamir-db/shamir-db-go/internal/session/fault"
	"github.com/shamir-db/shamir-db-go/internal/session/frame"
	"github.com/shamir-db/shamir-db-go/internal/session/login"
	"github.com/shamir-db/shamir-db-go/internal/transport/address"
	"github.com/shamir-db/shamir-db-go/internal/transport/channel"
)

// Link is one connection with a session. It is for many goroutines. Two
// goroutines of its own read and write; both are gone when Close returns, and
// also when the connection has ended by itself.
type Link struct {
	channel channel.Channel
	session *login.Session
	resumed bool
	config  Config

	// slots has one element for every request the server may be working on. kept is one
	// more place, for a ping or a logout: a link full of long requests is alive and can be
	// left all the same.
	slots, kept chan struct{}
	// queue is not buffered: what it took, the writer has.
	queue chan *request
	// over is closed when the link takes no more requests, gone when its goroutines
	// have left.
	over chan struct{}
	gone chan struct{}
	// wrote is closed when the writer has left.
	wrote chan struct{}
	// late counts those who hear a reply that nobody waits for, and who ends a pause.
	late sync.WaitGroup

	// sessionOver says that the session has ended with the link.
	sessionOver atomic.Bool
	// lastRead and lastAccepted retain the monotonic clock of Config.Now.
	timestampMu  sync.RWMutex
	lastRead     time.Time
	lastAccepted time.Time
	// rested counts the pauses that are over.
	rested atomic.Uint64

	mu      sync.Mutex
	waiting map[uint32]*request
	lastID  uint32
	// err is the first cause of the end.
	err error
	// unsure is set while doubts requests may have ended the session, see DoDoubting. It is
	// closed when that is known.
	unsure chan struct{}
	doubts int
	pace   pace
}

// request waits for its reply. One that nobody waits for any more stays until the
// reply comes: its number is in use, and the server still works on it.
type request struct {
	id    uint32
	body  *content
	reply chan reply
	// place is where it stands, slots or kept.
	place chan struct{}
	heard hearing
	// sent is its round, see pace.
	sent uint64
	// left: nobody waits for it any more. The mutex of the link is for it.
	left bool
}

type reply struct {
	body []byte
	err  error
	// again: err is the refusal of a request that still has its place and is to be sent again.
	// cut: the link has ended before a reply.
	again, cut bool
}

// content is the body of a request. It may hold a password, so it is cleared by the last of those
// who hold it: the caller, who may have to send it again, and the writer.
type content struct {
	bytes   []byte
	holders atomic.Int32
}

func (c *content) hold() { c.holders.Add(1) }

func (c *content) drop() {
	if c.holders.Add(-1) == 0 {
		clear(c.bytes)
	}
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
	// Refusal is set when the request was waiting because the server had too many of them: it is
	// the last word of the server about that, and Err is what has ended the waiting.
	Refusal error
	// UnderWay: only its caller has gone, and the reply may still come. When the request was one
	// of DoLate, late is told of it, unless the link ends before.
	UnderWay bool
}

// Error describes the cause and the outcome.
func (e *RequestError) Error() string {
	text := e.Err.Error() + " (" + e.Outcome.String() + ")"
	if e.Refusal != nil {
		text += "; before that: " + e.Refusal.Error()
	}
	return text
}

// Unwrap returns the cause.
func (e *RequestError) Unwrap() error { return e.Err }

// CodeClosed is the code of ErrClosed.
const CodeClosed = "closed"

// ErrClosed says that this program has closed the link.
var ErrClosed error = fault.New(fault.Local, CodeClosed, "", "the connection was closed by this program")

// errEnded is why a link takes no more requests after DoEnding. Another session helps.
var errEnded error = fault.New(fault.Refused, fault.CodePrimaryLogin, "request", "a request of this program has ended the session, and the next one opens another")

// errUnsettled is why a link ends when the ping of DoDoubting has no answer.
var errUnsettled error = fault.New(fault.Transport, fault.CodeIO, "", "the connection was given up: the server did not answer a ping after a request that may have ended the session")

func start(c Config, ch channel.Channel, session *login.Session, resumed bool) *Link {
	l := &Link{
		channel: ch, session: session, resumed: resumed, config: c,
		slots: make(chan struct{}, c.InFlight-1), kept: make(chan struct{}, 1), queue: make(chan *request),
		over: make(chan struct{}), gone: make(chan struct{}), wrote: make(chan struct{}),
		waiting: map[uint32]*request{},
	}
	now := c.Now()
	l.lastRead = now
	l.lastAccepted = now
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

// Over is closed when the link takes no more requests, for whatever reason. After
// the end of the session, requests that were sent before may still be answered.
func (l *Link) Over() <-chan struct{} { return l.over }

// Gone is closed when the goroutines of the link have left.
func (l *Link) Gone() <-chan struct{} { return l.gone }

// SessionOver reports that the session has ended with the link: the server said
// so, or it was logged out. Nothing can continue it.
func (l *Link) SessionOver() bool { return l.sessionOver.Load() }

// LastRead is when the last frame of the server came. A link that waits for a long
// request is alive as long as others are answered.
func (l *Link) LastRead() time.Time {
	l.timestampMu.RLock()
	defer l.timestampMu.RUnlock()
	return l.lastRead
}

func (l *Link) setLastRead(at time.Time) {
	l.timestampMu.Lock()
	l.lastRead = at
	l.timestampMu.Unlock()
}

// LastAccepted is when the server last answered a request, or opened the session:
// it ends a session that has made none for 15 minutes. One that it has refused for the number
// of requests counts too.
func (l *Link) LastAccepted() time.Time {
	l.timestampMu.RLock()
	defer l.timestampMu.RUnlock()
	return l.lastAccepted
}

func (l *Link) setLastAccepted(at time.Time) {
	l.timestampMu.Lock()
	l.lastAccepted = at
	l.timestampMu.Unlock()
}

// Err is the first cause of the end, ErrClosed after Close, and nil while the link
// takes requests.
func (l *Link) Err() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.err
}

// Do sends body as one request and returns the body of its reply. It waits while
// the server works on as many requests as it takes at once.
//
// When the server refuses a request because the session has sent too many in a short
// time, it has not looked at it. Then all requests of the link wait for a tenth of a
// second, and those that were refused are sent again before any other. The pause grows up
// to a second as long as no answer shows that the server takes some. Only ctx bounds how
// often that is done, see RequestError.Refusal.
//
// Do takes body: it belongs to the link from now on, whatever Do returns, and is
// cleared, because it may hold a password. Whoever tries again after NotApplied
// makes a new one. Every error is a *RequestError.
//
// When ctx ends after the request was given to the connection, the request goes on
// without its caller. It keeps its place among those the server works on until its
// reply comes or the link ends: when the server answers none of them, a link full
// of such requests takes no other, and only Close helps.
func (l *Link) Do(ctx context.Context, body []byte) ([]byte, error) {
	return l.do(ctx, l.slots, body, hearing{})
}

// hearing is what a request does with its reply beside handing it to its caller.
type hearing struct {
	// late gets it when nobody waits any more, or why there is none. ends and doubts look at it:
	// whether it has ended the session, or may have.
	late         func(reply []byte, err error)
	ends, doubts func(reply []byte) bool
	// ping settles a doubt, and answer is how long that may take.
	ping   []byte
	answer time.Duration
	// once: a refusal for the number of requests is an answer like another one.
	once bool
}

// DoLate is Do for a request whose reply matters also when nobody waits for it any more, which
// RequestError.UnderWay says: late gets it then, on a goroutine of its own. When the server has
// refused the request, late gets the *RequestError that Do would have given; it is not sent again.
// Only when the link ends before, late is not called. late must not call Close, LogOut or
// EndSession of l.
func (l *Link) DoLate(ctx context.Context, body []byte, late func(reply []byte, err error)) ([]byte, error) {
	return l.do(ctx, l.slots, body, hearing{late: late})
}

// DoEnding is Do for a request that may end the session. ends looks at the reply, also when
// nobody waits for it any more, and when it says so the link takes no more requests, before
// the caller hears of it: the server does not read them. Those that it has taken are still
// answered. ends runs on the goroutine that reads the connection, see Config.Push.
func (l *Link) DoEnding(ctx context.Context, body []byte, ends func(reply []byte) bool) ([]byte, error) {
	return l.do(ctx, l.slots, body, hearing{ends: ends})
}

// DoDoubting is Do for a request that may end the session without a word about it: the server
// reads nothing more then, and closes the connection after a while. When doubts says of the
// reply that this can be so, the link takes no other request before the server has answered
// ping, and the caller hears of the reply only then. Without an answer within the time for it
// the link ends: a server that is there but silent would keep all who wait for ever. ping
// belongs to the link from now on; doubts runs where ends of DoEnding does.
func (l *Link) DoDoubting(ctx context.Context, body, ping []byte, answer time.Duration, doubts func(reply []byte) bool) ([]byte, error) {
	return l.do(ctx, l.slots, body, hearing{doubts: doubts, ping: ping, answer: answer})
}

// Unsure is nil, or it is closed once it is known whether the session still lives, see
// DoDoubting.
func (l *Link) Unsure() <-chan struct{} {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.unsure
}

// doubt holds all requests back until the server has answered a ping or the link is over. It
// runs on the goroutine that reads.
func (l *Link) doubt(ping []byte, answer time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.unsure == nil {
		l.unsure = make(chan struct{})
	}
	l.doubts++
	l.late.Go(func() {
		ctx, cancel := context.WithTimeout(context.Background(), answer)
		defer cancel()
		if _, err := l.Ping(ctx, ping); err != nil && ctx.Err() != nil {
			// Whoever comes next tries to continue the session, which tells whether it lives.
			l.end(errUnsettled)
		}
		l.mu.Lock()
		defer l.mu.Unlock()
		if l.doubts--; l.doubts == 0 {
			close(l.unsure)
			l.unsure = nil
		}
	})
}

// Ping is Do for a request that the server answers at once. It has a place of its own, so
// only a ping without an answer keeps it waiting, no pause. It asks whether the server and the
// session are there, and a refusal for the number of requests says so too, so it is not sent
// again then.
func (l *Link) Ping(ctx context.Context, body []byte) ([]byte, error) {
	return l.do(ctx, l.kept, body, hearing{once: true})
}

func (l *Link) do(ctx context.Context, place chan struct{}, body []byte, heard hearing) ([]byte, error) {
	held := &content{bytes: body}
	held.hold()
	defer held.drop()
	if err := ctx.Err(); err != nil {
		return nil, notApplied(canceled(err))
	}
	since := l.Rested()
	// refusal is the last one of the server that had too many requests. isBack: this one was
	// refused and is not on its way again, so all others wait for it.
	var refusal error
	isBack := false
	goesOn := func() {
		if isBack {
			isBack = false
			l.goesOn()
		}
	}
	defer goesOn()
	unsent := func(err error) error { return &RequestError{Outcome: NotApplied, Err: err, Refusal: refusal} }
	givenUp := func() error {
		if refusal == nil {
			// It may have waited for a pause that others have caused.
			refusal = l.Refused(since)
		}
		return unsent(canceled(ctx.Err()))
	}
	select {
	case place <- struct{}{}:
	case <-l.over:
		return nil, unsent(l.Err())
	case <-ctx.Done():
		return nil, givenUp()
	}
	// From here on the place is that of this call, but for a request that is under way.
	for {
		if ctx.Err() != nil {
			<-place
			return nil, givenUp()
		}
		r, wait, err := l.register(held, place, heard, isBack)
		switch {
		case err != nil:
			<-place
			return nil, unsent(err)
		case r == nil:
			select {
			case <-wait:
			case <-l.over:
			case <-ctx.Done():
			}
			continue
		}
		held.hold()
		select {
		case l.queue <- r:
		case <-l.over:
			held.drop()
			l.withdraw(r)
			return nil, unsent(l.Err())
		case <-ctx.Done():
			held.drop()
			l.withdraw(r)
			return nil, givenUp()
		}
		goesOn()
		var got reply
		select {
		case got = <-r.reply:
		case <-ctx.Done():
			if l.leave(r) {
				return nil, &RequestError{Outcome: Unknown, Err: canceled(ctx.Err()), UnderWay: true}
			}
			// A reply that is there counts more than a deadline that has passed.
			got = <-r.reply
		}
		if got.again {
			refusal, isBack = got.err, true
			continue
		}
		if unsure := l.Unsure(); heard.doubts != nil && unsure != nil {
			select {
			case <-unsure:
			case <-ctx.Done():
			}
		}
		return got.body, got.err
	}
}

// Rested counts the pauses of the link that are over, see Refused.
func (l *Link) Rested() uint64 { return l.rested.Load() }

// Refused tells why somebody may have waited who has seen so many pauses end before: it is the
// last refusal for the number of requests, or nil when there was no pause since.
func (l *Link) Refused(rested uint64) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.pace.pauses == rested {
		return nil
	}
	return l.pace.refusal
}

// goesOn lets the others go when this was the last refused request that was to be sent again.
func (l *Link) goesOn() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.pace.goesOn()
}

// leave gives up a request that the server may work on. It is false when the reply is there, or
// just being handed over.
func (l *Link) leave(r *request) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.waiting[r.id] != r {
		return false
	}
	r.left = true
	if r.heard.late != nil && l.err == nil {
		// Otherwise what the reply grants ends with the session.
		l.late.Go(func() {
			if got := <-r.reply; !got.cut {
				r.heard.late(got.body, got.err)
			}
		})
	}
	return true
}

// register gives the request a number that no other one has. A ping and a logout get one at once,
// unless they were refused before, which isBack says. The others wait while it is not known
// whether the session still lives, during a pause, and after it for those that were refused.
func (l *Link) register(body *content, place chan struct{}, heard hearing, isBack bool) (r *request, wait <-chan struct{}, err error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	switch isKept := place == l.kept; {
	case l.err != nil:
		return nil, nil, l.err
	case l.unsure != nil && !isKept:
		return nil, l.unsure, nil
	case l.pace.calm != nil && (!isKept || isBack):
		return nil, l.pace.calm, nil
	case l.pace.turn != nil && !isKept && !isBack:
		return nil, l.pace.turn, nil
	}
	for {
		l.lastID++
		if _, used := l.waiting[l.lastID]; !used {
			break
		}
	}
	r = &request{id: l.lastID, body: body, reply: make(chan reply, 1), place: place, heard: heard, sent: l.pace.pauses}
	l.waiting[r.id] = r
	return r, nil, nil
}

// withdraw takes a request back that the writer has not got.
func (l *Link) withdraw(r *request) {
	l.take(r.id, false)
	if err := l.Err(); err != nil && l.sessionOver.Load() && l.idle() {
		// The reader waits for replies to others, and there are none.
		l.end(err)
	}
}

// take removes a request and makes room for another one. answered: the server has let it pass.
func (l *Link) take(id uint32, answered bool) *request {
	l.mu.Lock()
	defer l.mu.Unlock()
	r := l.waiting[id]
	if r != nil {
		delete(l.waiting, id)
		<-r.place
		if answered {
			l.pace.taken(r.sent)
		}
	}
	return r
}

// refuse gives a request back to its caller, with its place, because the server had too many, and
// keeps the link quiet for a while. It is false when there is no such request. It runs on the
// goroutine that reads.
func (l *Link) refuse(id uint32, refusal error) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	r := l.waiting[id]
	if r == nil {
		return false
	}
	delete(l.waiting, id)
	// The server has looked for the session first, and noted that it is in use.
	l.setLastAccepted(l.LastRead())
	if length := l.pace.refused(r.sent, refusal); length > 0 {
		l.late.Go(func() {
			select {
			case <-l.config.After(length):
			case <-l.over:
			}
			l.mu.Lock()
			defer l.mu.Unlock()
			l.pace.goOn()
			l.rested.Add(1)
		})
	}
	if r.left || r.heard.once {
		<-r.place
		r.reply <- reply{err: notApplied(refusal)}
		return true
	}
	l.pace.comesBack()
	r.reply <- reply{err: refusal, again: true}
	return true
}

// Close ends the link and waits for its goroutines. The session stays on the
// server until it runs out; a resume state taken before can continue it.
func (l *Link) Close() {
	l.end(ErrClosed)
	<-l.gone
	l.late.Wait()
}

// EndSession is Close after a logout or a password change: the session is over,
// and no resume state of it works any more.
func (l *Link) EndSession() {
	// First, for those who see the link end and would continue the session.
	l.sessionOver.Store(true)
	l.Close()
	l.session.End()
}

// LogOut ends the session on the server and then the link, whatever comes of the
// request. ctx should end soon. After an error the server may keep the session
// until it runs out. It does not wait for the end of a pause, see Do, unless it was
// refused itself.
func (l *Link) LogOut(ctx context.Context) error {
	body, err := frame.LogoutRequest()
	if err == nil {
		_, err = l.do(ctx, l.kept, body, hearing{})
	}
	l.EndSession()
	return err
}

// stop refuses all further requests. The first cause stays. It needs the mutex.
func (l *Link) stop(err error) {
	if l.err == nil {
		l.err = err
		close(l.over)
	}
}

// retire is what the end of the session means: no more requests, but those the
// server has taken are still answered.
func (l *Link) retire(refusal error) {
	l.sessionOver.Store(true)
	l.mu.Lock()
	defer l.mu.Unlock()
	l.stop(refusal)
}

// end closes the connection. What waits for a reply has an unknown outcome.
func (l *Link) end(err error) {
	l.mu.Lock()
	l.stop(err)
	first, waiting := l.err, l.waiting
	l.waiting = nil
	l.mu.Unlock()
	for _, r := range waiting {
		r.reply <- reply{err: &RequestError{Outcome: Unknown, Err: first}, cut: true}
	}
	farewell := time.Duration(0)
	if err == ErrClosed {
		farewell = l.config.Farewell
	}
	l.channel.Close(farewell)
}

// idle reports whether no request waits.
func (l *Link) idle() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.waiting) == 0
}

func notApplied(err error) error { return &RequestError{Outcome: NotApplied, Err: err} }

// read is the goroutine that reads. It is the last to leave.
func (l *Link) read() {
	defer close(l.gone)
	ctx, retired := context.Background(), false
	for {
		payload, err := l.channel.Read(ctx, frame.MaxAfterLogin)
		if err == nil {
			l.setLastRead(l.config.Now())
			err = l.handle(payload)
		}
		if err == nil && l.sessionOver.Load() {
			if l.idle() {
				err = l.Err()
			} else if !retired {
				retired = true
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, l.config.Linger)
				defer cancel()
			}
		}
		if err != nil {
			l.end(err)
			break
		}
	}
	<-l.wrote
	// Nobody sends any more. A resume state keeps its own copy of the secrets, unless
	// the session is over.
	if l.sessionOver.Load() {
		l.session.Invalidated()
	} else {
		l.session.Wipe()
	}
}

// handle gives one frame of the server to whom it is for.
func (l *Link) handle(payload []byte) error {
	got, err := frame.ReadReply(payload)
	switch {
	case err != nil:
		return err
	case got.Push != nil:
		if l.config.Push != nil {
			l.config.Push(l, *got.Push)
		}
		return nil
	case !got.ID.Set:
		// It answers some request, and nobody can say which: that one would wait
		// for ever.
		if got.Refusal != nil {
			return got.Refusal.Err()
		}
		return fault.New(fault.Protocol, fault.CodeMismatch, "reply", "the server sent a reply without the number of its request")
	case got.Refusal != nil && got.Refusal.Code == codeRateLimited && l.refuse(got.ID.Value, got.Refusal.Err()):
		return nil
	}
	r := l.take(got.ID.Value, got.Refusal == nil)
	if r == nil {
		if err := l.Err(); err != nil {
			return err
		}
		return fault.New(fault.Protocol, fault.CodeMismatch, "reply", "the server answered a request that does not wait")
	}
	if got.Refusal == nil {
		l.setLastAccepted(l.LastRead())
		switch heard := r.heard; {
		case heard.ends != nil && heard.ends(got.Response.Body):
			l.retire(errEnded)
		case heard.doubts != nil && heard.doubts(got.Response.Body):
			l.doubt(heard.ping, heard.answer)
		}
		r.reply <- reply{body: got.Response.Body}
		return nil
	}
	refusal := got.Refusal.Err()
	switch got.Refusal.Code {
	case codeSessionExpired, codeSessionInvalidated:
		// Only this request is refused. Others may be at work, the one that has ended
		// the session among them: the server answers them before it closes. First
		// the word about the end, because who hears of it asks for another link.
		l.retire(refusal)
		r.reply <- reply{err: notApplied(refusal)}
	default:
		r.reply <- reply{err: &RequestError{Outcome: Unknown, Err: refusal}}
	}
	return nil
}

// Codes with which the server refuses a request before it looks at its body.
const (
	codeRateLimited        = "rate_limited"
	codeSessionExpired     = "session_expired"
	codeSessionInvalidated = "session_invalidated"
)

// bytesPerSecond is the slowest WebSocket a large request still waits for. The
// server gives its replies the same. On the other transports it ends a request
// that is not there after 30 seconds, so more time would not help.
const bytesPerSecond = 128 << 10

// write is the goroutine that writes.
func (l *Link) write() {
	defer close(l.wrote)
	for {
		select {
		case <-l.over:
			return
		case r := <-l.queue:
			err := l.send(r)
			if errors.Is(err, net.ErrClosed) {
				// The connection has ended for the reader, which knows why. It may still have the
				// last replies in front of it.
				limit := time.NewTimer(l.config.Linger)
				defer limit.Stop()
				select {
				case <-l.over:
				case <-limit.C:
					l.end(err)
				}
				return
			}
			if err != nil {
				l.end(err)
				return
			}
		}
	}
}

// send writes one request. An error ends the link.
func (l *Link) send(r *request) error {
	defer r.body.drop()
	body := r.body.bytes
	limit := l.config.WriteTimeout
	if l.config.Endpoint.Kind() == address.WebSocket {
		limit += time.Duration(len(body)/bytesPerSecond) * time.Second
	}
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	defer cancel()
	begun := false
	err := l.session.Send(r.id, body, func(payload []byte) error {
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
	if waiting := l.take(r.id, false); waiting != nil {
		waiting.reply <- reply{err: notApplied(err)}
	}
	if errors.Is(err, fault.ErrTooLarge) {
		return nil
	}
	return err
}
