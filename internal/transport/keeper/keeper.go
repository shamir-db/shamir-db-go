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
	// ones. refused is why with must not be sent again.
	version uint64
	refused error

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

	mu   sync.Mutex
	last error
}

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
// Credentials are sent until the server refuses them, once: from then on Link
// returns that refusal without a connection, until SetCredentials. For a password
// anything else than its acceptance is a refusal, also a connection that broke or
// a deadline that passed after the password was sent: the server counts wrong ones
// and locks the account.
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
	if a == nil && k.refused != nil {
		defer k.mu.Unlock()
		return nil, k.refused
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
		return a.link, a.err
	case <-ctx.Done():
		return nil, a.givenUp(ctx.Err())
	}
}

// SetCredentials replaces the credentials, for example after a password change. A
// link at work goes on. An attempt at work uses them from its next login on.
func (k *Keeper) SetCredentials(with link.Credentials) error {
	if with == nil {
		return fault.New(fault.Local, fault.CodeInput, "connect", "credentials are missing")
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	k.with, k.refused = with, nil
	k.version++
	return nil
}

func (k *Keeper) credentials() (with link.Credentials, version uint64) {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.with, k.version
}

// refuse remembers that the credentials version were refused. It returns false
// when there are newer ones.
func (k *Keeper) refuse(version uint64, err error) bool {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.version != version {
		return false
	}
	k.refused = err
	return true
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
		with, version := k.credentials()
		l, err := link.Open(k.ctx, k.config.Link, with)
		if err == nil {
			return k.keep(l), nil
		}
		if k.ctx.Err() != nil {
			return nil, link.ErrClosed
		}
		a.note(err)
		last = err
		if spent(err) {
			if k.refuse(version, err) {
				return nil, err
			}
			// Others were set meanwhile.
			continue
		}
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
