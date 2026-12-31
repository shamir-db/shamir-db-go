// Package exchange keeps the connection of a client at work: it asks a keeper for links,
// notices one that is dead, and holds what the server sends for subscriptions until somebody
// takes it. It knows no types of requests but the ping.
package exchange

import (
	"bytes"
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"time"

	"github.com/shamir-db/shamir-db-go/internal/session/fault"
	"github.com/shamir-db/shamir-db-go/internal/transport/keeper"
	"github.com/shamir-db/shamir-db-go/internal/transport/link"
)

// Defaults of Config.
const (
	// DefaultQuiet is much less than the time after which the server ends a connection
	// or a session that is idle.
	DefaultQuiet = time.Minute
	// DefaultAnswer is how long the server may take for a ping.
	DefaultAnswer = 20 * time.Second
)

const (
	// idle is when a session gets a ping although the server has sent something: pushes
	// are no requests, and the server ends a session that makes none for 15 minutes.
	idle = 5 * time.Minute
	// logOut is the time of the logout in Close when its context has no deadline, and
	// leastLogOut what it has in any case.
	logOut      = 5 * time.Second
	leastLogOut = 2 * time.Second
)

// Config says how the connection is kept.
type Config struct {
	Keeper keeper.Config
	// Ping is the body of a ping.
	Ping []byte
	// Quiet is how long the server may say nothing before it gets a ping, DefaultQuiet
	// when zero. A negative one sends none. Answer is how long it may take to answer.
	Quiet  time.Duration
	Answer time.Duration
	// Opened hears of each new link before anybody gets it.
	Opened func(l *link.Link)

	// Now and Sleep are for tests: a clock, and a wait on it.
	Now   func() time.Time
	Sleep func(ctx context.Context, d time.Duration) error
}

// Exchange sends requests over the link of a keeper. It is for many goroutines.
type Exchange struct {
	config Config
	keeper *keeper.Keeper
	pushes *Pushes

	ctx    context.Context
	cancel context.CancelFunc
	watch  sync.WaitGroup

	mu sync.Mutex
	// current is the last link that Link has given.
	current *link.Link
	// linked is closed when there is a current link.
	linked chan struct{}
	// silent is the last link that was given up because the server was silent.
	silent *link.Link
}

// CodeSilent is the code of a connection that was given up because the server did not
// answer.
const CodeSilent = "no_answer"

// New returns an exchange that has not connected yet.
func New(c Config) (*Exchange, error) {
	if c.Quiet == 0 {
		c.Quiet = DefaultQuiet
	}
	if c.Answer <= 0 {
		c.Answer = DefaultAnswer
	}
	if c.Now == nil {
		c.Now = time.Now
	}
	if c.Sleep == nil {
		c.Sleep = sleep
	}
	x := &Exchange{config: c, pushes: newPushes(), linked: make(chan struct{})}
	c.Keeper.Link.Push = x.pushes.deliver
	var err error
	if x.keeper, err = keeper.New(c.Keeper); err != nil {
		return nil, err
	}
	x.ctx, x.cancel = context.WithCancel(context.Background())
	if c.Quiet > 0 {
		x.watch.Go(x.keepAlive)
	}
	return x, nil
}

func sleep(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Pushes are what the server sends for subscriptions.
func (x *Exchange) Pushes() *Pushes { return x.pushes }

// Link returns the link at work, or opens one.
func (x *Exchange) Link(ctx context.Context) (*link.Link, error) {
	l, err := x.keeper.Link(ctx)
	if err != nil {
		return nil, err
	}
	x.mu.Lock()
	defer x.mu.Unlock()
	select {
	case <-l.Over():
		// Another one may be there already. This one refuses the request.
		return l, nil
	default:
	}
	if l != x.current {
		// Under the mutex: whoever gets the link has what came with it.
		if x.config.Opened != nil {
			x.config.Opened(l)
		}
		if x.current == nil {
			close(x.linked)
		}
		x.current = l
	}
	return l, nil
}

// Current is the last link that was given, or nil.
func (x *Exchange) Current() *link.Link {
	x.mu.Lock()
	defer x.mu.Unlock()
	return x.current
}

// Do sends body over l and gives the body of the reply. Every error is a
// *link.RequestError. body belongs to the link from now on.
func (x *Exchange) Do(ctx context.Context, l *link.Link, body []byte) ([]byte, error) {
	reply, err := l.Do(ctx, body)
	return reply, x.explain(l, err)
}

// DoLate is Do for a request whose reply matters also when nobody waits for it any more, see
// link.Link.DoLate.
func (x *Exchange) DoLate(ctx context.Context, l *link.Link, body []byte, late func(reply []byte, err error)) ([]byte, error) {
	reply, err := l.DoLate(ctx, body, late)
	return reply, x.explain(l, err)
}

// DoEnding is Do for a request that may end the session, see link.Link.DoEnding.
func (x *Exchange) DoEnding(ctx context.Context, l *link.Link, body []byte, ends func(reply []byte) bool) ([]byte, error) {
	reply, err := l.DoEnding(ctx, body, ends)
	return reply, x.explain(l, err)
}

// DoDoubting is Do for a request that may end the session without a word about it, see
// link.Link.DoDoubting. The ping has the time of every other one.
func (x *Exchange) DoDoubting(ctx context.Context, l *link.Link, body []byte, doubts func(reply []byte) bool) ([]byte, error) {
	reply, err := l.DoDoubting(ctx, body, bytes.Clone(x.config.Ping), x.config.Answer, doubts)
	return reply, x.explain(l, err)
}

// Subscribe is Do for a request that subscribes. The pushes of l are kept from now on, also
// before the reply is read: with the reply comes settle, to be called when every granted
// subscription was taken from Pushes. When ctx ends before the reply is there, late gets it once
// it comes, as in DoLate, to give up what the server has granted; its pushes are thrown away.
func (x *Exchange) Subscribe(ctx context.Context, l *link.Link, body []byte, late func(reply []byte, err error)) (reply []byte, settle func(), err error) {
	settle = x.pushes.expect(l)
	if reply, err = l.DoLate(ctx, body, late); err != nil {
		settle()
		return nil, nil, x.explain(l, err)
	}
	return reply, settle, nil
}

// explain says of a link that was given up for its silence that this was the cause.
func (x *Exchange) explain(l *link.Link, err error) error {
	var failed *link.RequestError
	if err == nil || !errors.Is(err, link.ErrClosed) || !errors.As(err, &failed) || !x.wasSilent(l) {
		return err
	}
	return &link.RequestError{Outcome: failed.Outcome, Refusal: failed.Refusal, Err: fault.New(fault.Transport, CodeSilent, "",
		"the connection was given up: the server did not answer a ping")}
}

func (x *Exchange) wasSilent(l *link.Link) bool {
	x.mu.Lock()
	defer x.mu.Unlock()
	return x.silent == l
}

// SetCredentials replaces the credentials for the next login. former clears those from before,
// see keeper.Keeper.SetCredentials.
func (x *Exchange) SetCredentials(with link.Credentials, former ...func()) error {
	return x.keeper.SetCredentials(with, former...)
}

// Try asks the server whether it takes these credentials, see keeper.Keeper.Try.
func (x *Exchange) Try(ctx context.Context, with link.Credentials) error {
	return x.keeper.Try(ctx, with)
}

// Close logs out and ends the link and everything that New has started. Requests at work get
// an unknown outcome. The error says that the server may keep the session until it runs out.
//
// The logout has the time of ctx, but 2 seconds in any case, also when ctx has ended already
// or ends meanwhile, and 5 seconds at most when ctx has no deadline.
func (x *Exchange) Close(ctx context.Context) error {
	x.cancel()
	x.watch.Wait()
	var err error
	if l := x.Current(); l != nil {
		select {
		case <-l.Over():
		default:
			own, cancel := forLogOut(ctx)
			defer cancel()
			err = l.LogOut(own)
		}
	}
	x.keeper.Close()
	return err
}

// forLogOut is the context of a logout, see Close.
func forLogOut(ctx context.Context) (context.Context, context.CancelFunc) {
	least, limit := time.Now().Add(leastLogOut), logOut
	if deadline, bounded := ctx.Deadline(); bounded {
		limit = max(leastLogOut, time.Until(deadline))
	}
	own, cancel := context.WithTimeout(context.WithoutCancel(ctx), limit)
	// Cancelled is not the same as past its deadline. The timer needs no goroutine, and when
	// it is too late it does nothing.
	stop := context.AfterFunc(ctx, func() { time.AfterFunc(time.Until(least), cancel) })
	return own, func() {
		stop()
		cancel()
	}
}

// keepAlive is the goroutine that looks after the links.
func (x *Exchange) keepAlive() {
	select {
	case <-x.linked:
	case <-x.ctx.Done():
		return
	}
	for {
		l := x.Current()
		select {
		case <-l.Over():
			// Nobody has asked for another one yet.
			if x.config.Sleep(x.ctx, x.config.Quiet) != nil {
				return
			}
			continue
		default:
		}
		if wait := x.due(l); wait > 0 {
			if x.config.Sleep(x.ctx, wait) != nil {
				return
			}
			continue
		}
		if !x.ping(l) {
			x.giveUp(l)
		}
		if x.ctx.Err() != nil {
			return
		}
	}
}

// due is how long it is until the next ping.
func (x *Exchange) due(l *link.Link) time.Duration {
	now := x.config.Now()
	return min(x.config.Quiet-now.Sub(l.LastRead()), idle-now.Sub(l.LastAccepted()))
}

// ping reports whether the server is there.
func (x *Exchange) ping(l *link.Link) bool {
	before := l.LastRead()
	ctx, cancel := context.WithCancel(x.ctx)
	var isLate atomic.Bool
	var timer sync.WaitGroup
	timer.Go(func() {
		if x.config.Sleep(ctx, x.config.Answer) == nil {
			isLate.Store(true)
			cancel()
		}
	})
	// The link takes the body.
	_, err := l.Ping(ctx, bytes.Clone(x.config.Ping))
	cancel()
	timer.Wait()
	if err == nil || !isLate.Load() {
		// It has answered, the link has ended by itself, or the client is closed.
		return true
	}
	// A server that is slow and speaks is there. When the last ping still waits for its
	// answer, there was no place for this one.
	return !l.LastRead().Equal(before)
}

func (x *Exchange) giveUp(l *link.Link) {
	x.mu.Lock()
	x.silent = l
	x.mu.Unlock()
	l.Close()
}
