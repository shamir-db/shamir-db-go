// Package keeper keeps one link to a server: it opens it when somebody asks, and
// after a loss continues the session or logs in again.
package keeper

import (
	"context"
	"errors"
	"math/rand/v2"
	"sync"
	"time"

	"github.com/shamir-db/shamir-db-go/internal/session/fault"
	"github.com/shamir-db/shamir-db-go/internal/session/login"
	"github.com/shamir-db/shamir-db-go/internal/transport/link"
)

// DefaultAttempts is how many connections one reconnect tries, with pauses that
// add up to about two minutes.
const DefaultAttempts = 10

// maxResumes is how many times a session is continued on a server that ends the
// exchange before its first word. It may be throttling, or it may have forgotten
// the session: then only a login helps.
const maxResumes = 3

// Config says how the link is kept.
type Config struct {
	Link link.Config
	// Credentials log in: the first time, and when the session can not be
	// continued. The keeper does not wipe them.
	Credentials link.Credentials
	// Attempts bounds one reconnect; DefaultAttempts when zero.
	Attempts int
	// Pace is shared by keepers that connect to the same server. Nil is one of
	// its own.
	Pace *Pace

	// Now, Sleep and Chance are for tests: a clock, a wait on that clock, and a
	// number from 0 to below 1. Nil is the real one.
	Now    func() time.Time
	Sleep  func(ctx context.Context, d time.Duration) error
	Chance func() float64
}

// Keeper has at most one link and opens at most one at a time. It is for many
// goroutines.
type Keeper struct {
	config Config
	// ctx ends the attempt at work when the keeper is closed.
	ctx    context.Context
	cancel context.CancelFunc
	work   sync.WaitGroup

	closing sync.Once

	mu      sync.Mutex
	closed  bool
	current *link.Link
	attempt *attempt
	// opened says that there was a link once.
	opened bool

	// state continues the session of the last link. Only the attempt at work uses it.
	state *login.ResumeState
}

// attempt is the opening of one link. All who ask meanwhile wait for the same.
type attempt struct {
	done chan struct{}
	link *link.Link
	err  error

	mu   sync.Mutex
	last error
}

// New returns a keeper that has not connected yet.
func New(c Config) (*Keeper, error) {
	if c.Credentials == nil || c.Attempts < 0 {
		return nil, fault.New(fault.Local, fault.CodeInput, "connect", "credentials are missing or a limit is negative")
	}
	if c.Attempts == 0 {
		c.Attempts = DefaultAttempts
	}
	if c.Pace == nil {
		c.Pace = NewPace()
	}
	if c.Now == nil {
		c.Now = time.Now
	}
	if c.Sleep == nil {
		c.Sleep = sleep
	}
	if c.Chance == nil {
		c.Chance = rand.Float64
	}
	k := &Keeper{config: c}
	k.ctx, k.cancel = context.WithCancel(context.Background())
	return k, nil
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

// Link returns a link at work. Without one it waits until one is open: the
// opening belongs to the keeper and goes on when ctx ends, so that a caller with
// little time leaves something to the next. A link that was lost is not replaced
// before somebody asks.
//
// The first link of a keeper is tried again only when the server throttles: an
// address nobody answers at is an error at once. After a loss everything a pause
// can heal is tried again. A refused password, a changed server and a faulty
// configuration never are.
func (k *Keeper) Link(ctx context.Context) (*link.Link, error) {
	k.mu.Lock()
	if k.closed {
		k.mu.Unlock()
		return nil, link.ErrClosed
	}
	if k.current != nil {
		select {
		case <-k.current.Over():
		default:
			defer k.mu.Unlock()
			return k.current, nil
		}
	}
	a := k.attempt
	if a == nil {
		a = &attempt{done: make(chan struct{})}
		k.attempt = a
		k.work.Add(1)
		go k.run(a, k.current)
	}
	k.mu.Unlock()
	select {
	case <-a.done:
		return a.link, a.err
	case <-ctx.Done():
		return nil, a.givenUp(ctx.Err())
	}
}

// Close ends the link and the attempt at work, and waits for both. The session
// stays on the server until it runs out: log out first to end it.
func (k *Keeper) Close() {
	k.mu.Lock()
	k.closed = true
	k.mu.Unlock()
	k.cancel()
	k.work.Wait()
	// Nobody starts an attempt any more.
	k.closing.Do(func() {
		if k.current != nil {
			k.current.Close()
		}
		k.giveUpSession()
	})
}

// run is the goroutine of one attempt.
func (k *Keeper) run(a *attempt, old *link.Link) {
	defer k.work.Done()
	if old != nil {
		// It has ended; its goroutines leave, and with them its secrets.
		old.Close()
		if _, err := old.Session().ResumeState(); err != nil {
			// The server has said that the session is over.
			k.giveUpSession()
		}
	}
	a.link, a.err = k.open(a)
	k.mu.Lock()
	k.current, k.attempt = a.link, nil
	k.opened = k.opened || a.err == nil
	k.mu.Unlock()
	close(a.done)
}

// open tries until a link is there or trying again is of no use.
func (k *Keeper) open(a *attempt) (*link.Link, error) {
	var last error
	resumes := 0
	for try := range k.config.Attempts {
		if err := k.pause(try); err != nil {
			return nil, link.ErrClosed
		}
		if k.state != nil {
			l, err := link.Resume(k.ctx, k.config.Link, k.state)
			switch {
			case err == nil:
				return k.keep(l), nil
			case k.ctx.Err() != nil:
				return nil, link.ErrClosed
			case stageOf(err) == link.StageOpen && healing(err):
				// No server, so no word about the session.
				a.note(err)
				last = err
				continue
			case stageOf(err) == link.StageSilent && unanswered(err) && resumes+1 < maxResumes:
				resumes++
				a.note(err)
				last = err
				continue
			}
			// Everything else ends here: the login that follows checks the server
			// anew, before it proves anything.
			a.note(err)
			k.giveUpSession()
			if err := k.config.Pace.wait(k.ctx, k.config.Now(), k.config.Sleep); err != nil {
				return nil, link.ErrClosed
			}
		}
		l, err := link.Open(k.ctx, k.config.Link, k.config.Credentials)
		if err == nil {
			return k.keep(l), nil
		}
		if k.ctx.Err() != nil {
			return nil, link.ErrClosed
		}
		a.note(err)
		last = err
		if !k.again(err) {
			return nil, err
		}
	}
	return nil, last
}

// again reports whether another login after a pause may succeed.
func (k *Keeper) again(err error) bool {
	if stageOf(err) == link.StageSilent {
		// The server throttles without a word, or has locked the account for a while.
		return unanswered(err)
	}
	return k.opened && healing(err)
}

// healing are the faults of the network.
func healing(err error) bool { return errors.Is(err, fault.ErrTransport) }

// unanswered are the ways in which a server says nothing: it closed, or the
// connection broke.
func unanswered(err error) bool {
	return healing(err) || errors.Is(err, fault.ErrLoginRefused) || errors.Is(err, fault.ErrReconnectRefused)
}

func stageOf(err error) link.Stage {
	var opening *link.OpenError
	if errors.As(err, &opening) {
		return opening.Stage
	}
	return 0
}

// keep remembers how to continue the session of l.
func (k *Keeper) keep(l *link.Link) *link.Link {
	// An error means that the session is over already: then a login follows.
	k.state, _ = l.Session().ResumeState()
	return l
}

func (k *Keeper) giveUpSession() {
	if k.state != nil {
		k.state.Forget()
		k.state = nil
	}
}

// pause waits before the connection number try of an attempt.
func (k *Keeper) pause(try int) error {
	if try > 0 {
		if err := k.config.Sleep(k.ctx, backoff(try, k.config.Chance())); err != nil {
			return err
		}
	}
	return k.config.Pace.wait(k.ctx, k.config.Now(), k.config.Sleep)
}

// note keeps the newest failure for those who stop waiting.
func (a *attempt) note(err error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.last = err
}

// givenUp tells a caller whose time is over what the attempt met so far.
func (a *attempt) givenUp(cause error) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	detail := "there is no connection yet"
	if a.last != nil {
		detail += "; the last try failed: " + a.last.Error()
	}
	return fault.Wrap(fault.Local, fault.CodeCanceled, "connect", detail, cause)
}
