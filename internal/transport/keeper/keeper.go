// Package keeper keeps one link to a server: it opens it when somebody asks, and
// after a loss continues the session or logs in again.
package keeper

import (
	"context"
	"errors"
	"math/rand/v2"
	"slices"
	"sync"
	"time"

	"github.com/shamir-db/shamir-db-go/internal/session/fault"
	"github.com/shamir-db/shamir-db-go/internal/session/login"
	"github.com/shamir-db/shamir-db-go/internal/transport/link"
)

// DefaultAttempts is how many connections one reconnect tries, with pauses that
// add up to about two minutes.
const DefaultAttempts = 10

// DefaultLogOut is how long Close waits for the server to end the session.
const DefaultLogOut = 2 * time.Second

const (
	// firstAttempts is the bound before there was a link: a server that says nothing
	// may throttle, or refuse for ever what this program is asked to do.
	firstAttempts = 3
	// maxResumes is how many times a session is continued on a server that ends the
	// exchange before its first word. It may be throttling, or it may have forgotten
	// the session: then only a login helps.
	maxResumes = 3
	// idleLimit is when the server ends a session that makes no request. After it
	// one try is enough.
	idleLimit = 15 * time.Minute
	// forgetful is longer than the 5 minutes after which the server forgets how many
	// wrong passwords it got.
	forgetful = 6 * time.Minute
)

// Config says how the link is kept.
type Config struct {
	Link link.Config
	// Credentials log in: the first time, and when the session can not be
	// continued. The keeper does not wipe them. SetCredentials replaces them.
	Credentials link.Credentials
	// Attempts bounds one reconnect; DefaultAttempts when zero.
	Attempts int
	// LogOut bounds the logout in Close; DefaultLogOut when zero.
	LogOut time.Duration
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
	with    link.Credentials
	// version counts the credentials, so that a refusal is never held against newer
	// ones. refused is why with is not sent again.
	version uint64
	refused *RefusedError
	// unanswered says that with was sent once and the connection broke before an
	// answer.
	unanswered bool
	// former clear the credentials that were replaced while an attempt may use them.
	former []func()

	// Only the attempt at work uses what follows, and Close after it.

	// opened says that there was a link once.
	opened bool
	// state continues the session of the last link, which the server has accepted a
	// request of last at accepted.
	state    *login.ResumeState
	accepted time.Time
	// leaving are the links whose last requests may still be answered.
	leaving []*link.Link
}

// attempt is the opening of one link. All who ask meanwhile wait for the same.
type attempt struct {
	done chan struct{}
	link *link.Link
	err  error
	// refused says that err is a refusal of the credentials version.
	refused bool
	version uint64

	mu   sync.Mutex
	last error
}

// RefusedError is what Link returns while it does not send the password. Err, a
// *link.OpenError, is how it was refused.
type RefusedError struct {
	Err error
	// Again is when Link will send it once more. It is zero when only SetCredentials
	// helps.
	Again time.Time
}

// Error describes the refusal and when a new try is possible.
func (e *RefusedError) Error() string {
	if e.Again.IsZero() {
		return e.Err.Error() + "; the password is not sent again before other credentials are set"
	}
	return e.Err.Error() + "; nobody knows whether the server took the password: a new try is possible at " +
		e.Again.Format(time.RFC3339) + ", or with other credentials"
}

// Unwrap returns the refusal.
func (e *RefusedError) Unwrap() error { return e.Err }

// New returns a keeper that has not connected yet.
func New(c Config) (*Keeper, error) {
	if c.Credentials == nil || c.Attempts < 0 || c.LogOut < 0 {
		return nil, fault.New(fault.Local, fault.CodeInput, "connect", "credentials are missing or a limit is negative")
	}
	if c.Attempts == 0 {
		c.Attempts = DefaultAttempts
	}
	if c.LogOut == 0 {
		c.LogOut = DefaultLogOut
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
	k := &Keeper{config: c, with: c.Credentials}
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
// The first link of a keeper is tried again only when the server says nothing, and
// a few times: an address nobody answers at is an error at once. After a loss
// everything a pause can heal is tried again. A changed server and a faulty
// configuration never are.
//
// A password is sent until the server refuses it, once: the server counts wrong
// ones and locks the account, for everybody in the same network. From then on Link
// returns a *RefusedError without a connection, until SetCredentials. When the
// connection broke after the password was sent, or its time was over, before the
// server had said anything, nobody knows whether it was a refusal: then Link sends
// the password once more, but not before the server has forgotten its count, 6
// minutes later. RefusedError.Again says when.
//
// A server that dies closes TCP without TLS and local connections like one that
// refuses: there, only SetCredentials helps, also with the same password.
//
// A refused key is an error too, but it is sent again at the next call: the server
// does not count it, and it refuses so an account whose sessions are all at work.
func (k *Keeper) Link(ctx context.Context) (*link.Link, error) {
	for {
		k.mu.Lock()
		if k.closed {
			k.mu.Unlock()
			return nil, link.ErrClosed
		}
		if k.current != nil {
			select {
			case <-k.current.Over():
			default:
				unsure := k.current.Unsure()
				if unsure == nil {
					defer k.mu.Unlock()
					return k.current, nil
				}
				k.mu.Unlock()
				select {
				case <-unsure:
					continue
				case <-ctx.Done():
					return nil, fault.Wrap(fault.Local, fault.CodeCanceled, "connect",
						"it is not known yet whether the session still lives", ctx.Err())
				}
			}
		}
		a := k.attempt
		if a == nil && k.refused != nil {
			if k.refused.Again.IsZero() || k.config.Now().Before(k.refused.Again) {
				defer k.mu.Unlock()
				return nil, k.refused
			}
			k.refused = nil
		}
		if a == nil {
			a = &attempt{done: make(chan struct{})}
			k.attempt = a
			k.work.Add(1)
			go k.run(a, k.current)
		}
		k.mu.Unlock()
		select {
		case <-a.done:
			if !k.outdated(a) {
				return a.link, a.err
			}
		case <-ctx.Done():
			return nil, a.givenUp(ctx.Err())
		}
	}
}

// outdated reports that a was refused credentials that others have replaced.
func (k *Keeper) outdated(a *attempt) bool {
	k.mu.Lock()
	defer k.mu.Unlock()
	return a.refused && a.version != k.version
}

// SetCredentials replaces the credentials, for example after a password change. A
// link at work goes on. An attempt at work uses them from its next login on. former
// clears those from before: it is called when no login can use them any more, and not at
// all when there is an error.
func (k *Keeper) SetCredentials(with link.Credentials, former ...func()) error {
	if with == nil {
		return fault.New(fault.Local, fault.CodeInput, "connect", "credentials are missing")
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	k.with, k.refused, k.unanswered = with, nil, false
	k.version++
	k.former = append(k.former, former...)
	if k.attempt == nil {
		k.clearFormer()
	}
	return nil
}

// clearFormer clears the credentials that others have replaced. It needs the mutex, and no
// attempt is at work.
func (k *Keeper) clearFormer() {
	for _, wipe := range k.former {
		wipe()
	}
	k.former = nil
}

// Try asks the server whether it takes these credentials: it logs in with them over a
// connection of its own and ends that session at once. The link at work and the credentials of
// the keeper stay. Refused tells whether an error is the answer; the server counts it like
// every wrong password.
func (k *Keeper) Try(ctx context.Context, with link.Credentials) error {
	k.mu.Lock()
	if k.closed {
		k.mu.Unlock()
		return link.ErrClosed
	}
	k.work.Add(1)
	k.mu.Unlock()
	defer k.work.Done()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := context.AfterFunc(k.ctx, cancel)
	defer stop()
	if err := k.config.Pace.wait(ctx, k.config.Now(), k.config.Sleep); err != nil {
		return err
	}
	l, err := link.Open(ctx, k.config.Link, with)
	if err != nil {
		return err
	}
	soon, end := context.WithTimeout(context.Background(), k.config.LogOut)
	defer end()
	_ = l.LogOut(soon)
	return nil
}

// Refused reports whether the server has looked at a password and refused it. Any other error
// says nothing about the password.
func Refused(err error) bool { return spent(err) && !healing(err) }

func (k *Keeper) credentials() (with link.Credentials, version uint64) {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.with, k.version
}

// refuse remembers that the credentials version were refused with err, and returns
// what Link says from now on. It returns nil when there are newer ones.
func (k *Keeper) refuse(a *attempt, version uint64, err error) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.version != version {
		return nil
	}
	refused := &RefusedError{Err: err}
	if healing(err) && !k.unanswered {
		k.unanswered = true
		refused.Again = k.config.Now().Add(forgetful)
	}
	k.refused = refused
	a.refused, a.version = true, version
	return refused
}

// Close logs out, ends the link and the attempt at work, and waits for both. The
// session of a link that was lost before stays on the server until it runs out.
func (k *Keeper) Close() {
	k.mu.Lock()
	k.closed = true
	k.mu.Unlock()
	k.cancel()
	k.work.Wait()
	// Nobody starts an attempt any more.
	k.closing.Do(func() {
		if k.current != nil {
			// Without it the session would keep one of the 16 places of the account. A
			// link that is over refuses at once.
			soon, cancel := context.WithTimeout(context.Background(), k.config.LogOut)
			defer cancel()
			_ = k.current.LogOut(soon)
		}
		for _, l := range k.leaving {
			l.Close()
		}
		k.giveUpSession()
	})
}

// run is the goroutine of one attempt.
func (k *Keeper) run(a *attempt, old *link.Link) {
	defer k.work.Done()
	if old != nil {
		k.leave(old)
	}
	a.link, a.err = k.open(a)
	k.opened = k.opened || a.err == nil
	k.mu.Lock()
	k.current, k.attempt = a.link, nil
	k.clearFormer()
	if a.err == nil {
		k.unanswered = false
	}
	k.mu.Unlock()
	close(a.done)
}

// leave parts with a link that is over. It is not closed: the server may still
// answer what it had taken before the end of the session.
func (k *Keeper) leave(old *link.Link) {
	k.accepted = old.LastAccepted()
	if _, err := old.Session().ResumeState(); err != nil || old.SessionOver() {
		k.giveUpSession()
	}
	k.leaving = append(slices.DeleteFunc(k.leaving, func(l *link.Link) bool {
		select {
		case <-l.Gone():
			return true
		default:
			return false
		}
	}), old)
}

// open tries until a link is there or trying again is of no use.
func (k *Keeper) open(a *attempt) (*link.Link, error) {
	attempts, resumes := k.config.Attempts, maxResumes
	if !k.opened {
		attempts = min(attempts, firstAttempts)
	}
	if k.config.Now().Sub(k.accepted) > idleLimit {
		resumes = 1
	}
	var last error
	for try := range attempts {
		if err := k.pause(try); err != nil {
			return nil, link.ErrClosed
		}
		if k.state != nil {
			l, err := link.Resume(k.ctx, k.config.Link, k.state)
			if err == nil {
				return k.keep(l), nil
			}
			if k.ctx.Err() != nil {
				return nil, link.ErrClosed
			}
			a.note(err)
			last = err
			switch stage := stageOf(err); {
			case stage == link.StageOpen:
				// No server, or something else at its address: no word about the session.
				if !healing(err) {
					return nil, err
				}
				continue
			case stage <= link.StageAnswered && unanswered(err):
				if resumes--; resumes > 0 {
					continue
				}
			}
			// The login that follows checks the server anew, before it proves anything.
			k.giveUpSession()
			if err := k.config.Pace.wait(k.ctx, k.config.Now(), k.config.Sleep); err != nil {
				return nil, link.ErrClosed
			}
		}
		l, err := k.logIn(a)
		if err == nil {
			return k.keep(l), nil
		}
		last = err
		if !k.again(err) {
			return nil, err
		}
	}
	return nil, last
}

// logIn sends the credentials there are, and when those are refused and others were
// set meanwhile, the others.
func (k *Keeper) logIn(a *attempt) (*link.Link, error) {
	for {
		with, version := k.credentials()
		l, err := link.Open(k.ctx, k.config.Link, with)
		if err == nil {
			return l, nil
		}
		if k.ctx.Err() != nil {
			return nil, link.ErrClosed
		}
		a.note(err)
		if !spent(err) {
			return nil, err
		}
		if refused := k.refuse(a, version, err); refused != nil {
			return nil, refused
		}
		if err := k.config.Pace.wait(k.ctx, k.config.Now(), k.config.Sleep); err != nil {
			return nil, link.ErrClosed
		}
	}
}

// again reports whether another login after a pause may succeed.
func (k *Keeper) again(err error) bool {
	if spent(err) || errors.Is(err, link.ErrClosed) {
		return false
	}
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

// spent reports whether the credentials must not be sent again.
func spent(err error) bool {
	var opening *link.OpenError
	return errors.As(err, &opening) && opening.Spent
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
	var before time.Duration
	switch {
	case try > 0:
		before = backoff(try, k.config.Chance())
	case k.opened:
		before = time.Duration(k.config.Chance() * float64(longestScatter))
	}
	if before > 0 {
		if err := k.config.Sleep(k.ctx, before); err != nil {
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
