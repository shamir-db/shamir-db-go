package dictionary

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"sync"

	"github.com/shamir-db/shamir-db-go/internal/named"
	"github.com/shamir-db/shamir-db-go/internal/named/tree"
	"github.com/shamir-db/shamir-db-go/internal/session/frame"
)

// Send runs a request of the cache and gives the decoded reply. All of them may be sent
// twice. refused is the code of the server when it has refused, and err then says so too.
type Send func(ctx context.Context, request *named.Request) (reply any, refused string, err error)

// Cache has the dictionaries of all repositories. It is for many goroutines.
type Cache struct {
	send Send
	// ctx is that of every question to the server. The answer is for all who wait for it and
	// for those who come later, so the end of the context of one caller does not end it.
	ctx    context.Context
	cancel context.CancelCauseFunc
	asking sync.WaitGroup

	mu     sync.Mutex
	places map[address]*place
	// clock counts what happens here, so that one can tell which of two things began first.
	clock uint64
}

type address struct{ db, repo string }

// place is where the dictionary of a repository is kept. The mutex of the cache is for it.
type place struct {
	current *Dictionary
	// asked is when the newest reading of all names began.
	asked uint64
	// question is the one that is under way. The others wait for its answer, and mostly find
	// then what they wanted to ask for.
	question *question
	// busy counts who is here, used is when the last one has left.
	busy int
	used uint64
}

// question is what the server is asked about one repository.
type question struct {
	answered chan struct{}

	// The rest is set before answered is closed.

	// forAll: it has read a dictionary that was not here at all, so its failure is that of
	// everybody who waits. Another one fails only for who has begun it.
	forAll bool
	err    error
}

// New makes an empty cache. Close ends it.
func New(send Send) *Cache {
	ctx, cancel := context.WithCancelCause(context.Background())
	return &Cache{send: send, ctx: ctx, cancel: cancel, places: map[address]*place{}}
}

// Close ends every question and waits for it. Whoever waits for one gets cause.
func (c *Cache) Close(cause error) {
	c.mu.Lock()
	c.cancel(cause)
	c.mu.Unlock()
	c.asking.Wait()
}

const (
	// rounds bounds how often one call asks about one repository: for its names, for names
	// to register, and again when the server has another dictionary meanwhile.
	rounds = 6
	// maxPlaces bounds the repositories that are kept. Beyond it the one goes that was not
	// used for longest.
	maxPlaces = 1 << 10
)

// ErrReplaced says that the server does not have the dictionary of a reply any more, so that
// nobody knows the names of its ids. The repository was dropped, or the server was started again.
var ErrReplaced = errors.New("the field ids of the reply belong to a dictionary that is gone: " +
	"the server was started again, or the repository was dropped, and maybe made anew")

// Error is why the names of a repository could not be learned.
type Error struct {
	Repo string
	// Names are those that could not be registered, nil when reading has failed.
	Names []string
	// Refused is the code of the server, empty when it did not answer.
	Refused string
	Err     error
}

// Error says what was not possible, without the values of the request.
func (e *Error) Error() string {
	if e.Names == nil {
		return fmt.Sprintf("the field names of the repository %s can not be read: %v", tree.Quote(e.Repo), e.Err)
	}
	shown := make([]string, 0, 4)
	for i, name := range e.Names {
		if i == cap(shown)-1 && len(e.Names) > cap(shown) {
			shown = append(shown, fmt.Sprintf("and %d more", len(e.Names)-i))
			break
		}
		shown = append(shown, tree.Quote(name))
	}
	return fmt.Sprintf("new field names of the repository %s can not be registered (%s): %v", tree.Quote(e.Repo), strings.Join(shown, ", "), e.Err)
}

// Unwrap returns the cause.
func (e *Error) Unwrap() error { return e.Err }

// enter keeps the place of a repository until exit.
func (c *Cache) enter(at address) *place {
	c.mu.Lock()
	defer c.mu.Unlock()
	p := c.places[at]
	if p == nil {
		p = &place{}
		c.places[at] = p
	}
	p.busy++
	return p
}

// leave is exit for who has the mutex.
func (c *Cache) leave(at address, p *place) {
	c.clock++
	p.busy, p.used = p.busy-1, c.clock
	if p.current == nil && p.busy == 0 {
		// Nothing was learned here, for example because there is no such database.
		delete(c.places, at)
	}
	if p.current == nil || len(c.places) <= maxPlaces {
		return
	}
	var oldest address
	least := uint64(math.MaxUint64)
	for at, p := range c.places {
		if p.busy == 0 && p.used < least {
			oldest, least = at, p.used
		}
	}
	delete(c.places, oldest)
}

func (c *Cache) exit(at address, p *place) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.leave(at, p)
}

// ask gives the question that is under way about a repository, or begins this one. isNew
// tells which. forAll is that of question.
func (c *Cache) ask(at address, p *place, work func(ctx context.Context) (forAll bool, err error)) (q *question, isNew bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if p.question != nil {
		return p.question, false
	}
	q = &question{answered: make(chan struct{})}
	if c.ctx.Err() != nil {
		q.err = &Error{Repo: at.repo, Err: context.Cause(c.ctx)}
		close(q.answered)
		return q, true
	}
	p.question = q
	p.busy++
	c.asking.Go(func() {
		forAll, err := work(c.ctx)
		c.mu.Lock()
		defer c.mu.Unlock()
		if err != nil && c.ctx.Err() != nil {
			err = &Error{Repo: at.repo, Err: context.Cause(c.ctx)}
		}
		q.forAll, q.err, p.question = forAll, err, nil
		c.leave(at, p)
		close(q.answered)
	})
	return q, true
}

// wait ends with the answer, or with the context of the caller.
func (q *question) wait(ctx context.Context, repo string) error {
	select {
	case <-q.answered:
		return nil
	case <-ctx.Done():
		return &Error{Repo: repo, Err: ctx.Err()}
	}
}

func (c *Cache) tick() uint64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.clock++
	return c.clock
}

func (c *Cache) look(p *place) (current *Dictionary, asked uint64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return p.current, p.asked
}

// put keeps what a reading has given and returns the dictionary it belongs to.
func (c *Cache) put(p *place, incarnation [16]byte, entries []frame.DictionaryEntry) *Dictionary {
	c.mu.Lock()
	defer c.mu.Unlock()
	if p.current == nil || p.current.incarnation != incarnation {
		p.current = newDictionary(incarnation)
	}
	p.current.add(entries)
	return p.current
}

func (c *Cache) wasRead(p *place, began uint64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	p.asked = max(p.asked, began)
}

// drop gives up the dictionary d, unless another one has taken its place already.
func (c *Cache) drop(p *place, d *Dictionary) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if p.current == d {
		p.current = nil
	}
}

// Apply takes the dictionaries of a grant. One that did not fit has no names; its
// incarnation is enough for a request that needs none.
func (c *Cache) Apply(grants []frame.Dictionary) {
	for _, grant := range grants {
		at := address{grant.Database, grant.Repo}
		p := c.enter(at)
		d := c.put(p, grant.Incarnation, grant.Entries)
		if grant.Complete {
			d.reach(grant.Watermark)
		}
		c.exit(at, p)
	}
}

// AskAgain is for a new session: names that were refused are wished for again, because the
// user may have got the right to register them.
func (c *Cache) AskAgain() {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, p := range c.places {
		if p.current != nil {
			p.current.askAgain()
		}
	}
}

// Forget gives up the dictionaries that a request has declared, after the server has said
// that one of them is not the present one.
func (c *Cache) Forget(s *Scope) {
	for repo, d := range s.declared() {
		c.mu.Lock()
		if p := c.places[address{s.db, repo}]; p != nil && p.current == d {
			c.empty(address{s.db, repo}, p)
		}
		c.mu.Unlock()
	}
}

// ForgetRepo gives up the dictionary of a repository that is dropped or renamed, or of every
// one of the database when repo is empty.
func (c *Cache) ForgetRepo(db, repo string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for at, p := range c.places {
		if at.db == db && (repo == "" || at.repo == repo) {
			c.empty(at, p)
		}
	}
}

// empty gives up the dictionary of a place. It needs the mutex.
func (c *Cache) empty(at address, p *place) {
	p.current = nil
	if p.busy == 0 {
		delete(c.places, at)
	}
}

// Resolve finds the ids of the names that a request wants. It reads the names of a
// repository that it does not know, registers those that the request writes, and looks once
// for new names before it takes a name of a read for one that nobody has written. A name
// that is only wished for is registered too, unless that is refused: see Scope.Lacks.
//
// A repository that the server refuses to tell about is left out when the request names no
// field of it: then it is for the server to judge the request.
func (c *Cache) Resolve(ctx context.Context, db string, wanted named.Wanted) (*Scope, error) {
	scope := &Scope{db: db, names: make(named.Names, len(wanted)), repos: make(map[string]*Dictionary, len(wanted))}
	since := c.tick()
	for _, repo := range wanted {
		d, ids, err := c.learn(ctx, address{db, repo.Repo}, repo.Fields, since)
		var refused *Error
		if errors.As(err, &refused) && refused.Refused != "" && len(repo.Fields) == 0 {
			continue
		}
		if err != nil {
			return nil, err
		}
		scope.repos[repo.Repo] = d
		scope.names[repo.Repo] = named.Dictionary{Incarnation: d.incarnation, IDs: ids}
	}
	return scope, nil
}

func (c *Cache) learn(ctx context.Context, at address, fields []named.WantedField, since uint64) (*Dictionary, map[string]uint64, error) {
	p := c.enter(at)
	defer c.exit(at, p)
	for asked := 0; asked < rounds; {
		d, ids, need := c.missing(p, fields, since)
		if need.nothing() {
			return d, ids, nil
		}
		q, isMine := c.ask(at, p, func(ctx context.Context) (bool, error) { return c.learnMore(ctx, at, p, fields, since) })
		if isMine {
			asked++
		}
		if err := q.wait(ctx, at.repo); err != nil {
			return nil, nil, err
		}
		if q.err != nil && (isMine || q.forAll) {
			return nil, nil, q.err
		}
	}
	return nil, nil, &Error{Repo: at.repo, Err: errors.New("the server has another dictionary each time")}
}

// need is what is not known yet for a request.
type need struct {
	// all: there is no dictionary, or not all of it.
	all bool
	// newer: a name has no id, and nobody has looked for it since the request began.
	newer bool
	// written and wished are the names to register.
	written, wished []string
}

func (n need) nothing() bool {
	return !n.all && !n.newer && len(n.written) == 0 && len(n.wished) == 0
}

func (c *Cache) missing(p *place, fields []named.WantedField, since uint64) (d *Dictionary, ids map[string]uint64, n need) {
	d, asked := c.look(p)
	if d == nil {
		return nil, nil, need{all: true}
	}
	found := d.find(fields)
	n.written, n.wished = found.written, found.wished
	if _, whole := d.position(); !whole {
		n.all = found.absent || len(found.written)+len(found.wished) > 0
	}
	n.newer = (found.absent || len(found.wished) > 0) && asked <= since
	return d, found.ids, n
}

// learnMore makes one step towards what is missing. It looks for that itself: somebody else
// may have learned it since the caller has looked.
func (c *Cache) learnMore(ctx context.Context, at address, p *place, fields []named.WantedField, since uint64) (forAll bool, err error) {
	d, _, n := c.missing(p, fields, since)
	switch {
	case n.all:
		return true, c.read(ctx, at, p, nil)
	case len(n.written) > 0:
		return false, c.register(ctx, at, p, d, n.written)
	case n.newer:
		return false, c.read(ctx, at, p, d)
	case len(n.wished) > 0:
		err := c.register(ctx, at, p, d, n.wished)
		var refused *Error
		if errors.As(err, &refused) && slices.Contains(unwritable, refused.Refused) {
			// Not asked for again in this session: a reading finds what another writer
			// registers.
			d.refuse(n.wished)
			return false, nil
		}
		return false, err
	}
	return false, nil
}

// unwritable are the refusals after which a read goes on without a name that it wishes for:
// the user may not register names, the server only reads, or the dictionary is full.
var unwritable = []string{"access_denied", "read_only_replica", "online_backup_follower_read_only", "interner_quota_exceeded"}

// isGone reports whether a refusal says that a dictionary is not that of the repository any
// more. Any other one, such as `server_busy`, says nothing about it.
func isGone(refused string) bool {
	return refused == codeMismatch || refused == "unknown_repo" || refused == "unknown_db"
}

// read asks for the names, or for those that are newer than d. When d is no longer the
// dictionary of the repository, it gives d up and returns nil: the next round reads all.
func (c *Cache) read(ctx context.Context, at address, p *place, d *Dictionary) error {
	began := c.tick()
	receipt, refused, err := c.dump(ctx, at, d)
	if d != nil && (isGone(refused) || err == nil && receipt.incarnation != d.incarnation) {
		c.drop(p, d)
		return nil
	}
	if err != nil {
		return &Error{Repo: at.repo, Refused: refused, Err: err}
	}
	c.put(p, receipt.incarnation, receipt.entries).reach(receipt.mark)
	c.wasRead(p, began)
	return nil
}

// Limits of one registration (shamir-types, core/interner/quota.rs, and admin_interner.rs).
const (
	maxRegistered      = 256
	maxRegisteredBytes = 60 << 10
)

func (c *Cache) register(ctx context.Context, at address, p *place, d *Dictionary, names []string) error {
	for len(names) > 0 {
		count, size := 0, 0
		for count < len(names) && count < maxRegistered && size+len(names[count]) <= maxRegisteredBytes {
			size += len(names[count])
			count++
		}
		// The longest name is shorter than the limit, so there is always one.
		now := names[:max(count, 1)]
		entries, refused, err := c.touch(ctx, at, d, now)
		switch {
		case refused == codeMismatch:
			c.drop(p, d)
			return nil
		case err != nil:
			return &Error{Repo: at.repo, Names: now, Refused: refused, Err: err}
		}
		d.add(entries)
		names = names[len(now):]
	}
	return nil
}

// Read learns the names of ids that a reply has and nobody knew when its request was
// written: another writer has registered them since.
func (c *Cache) Read(ctx context.Context, s *Scope, ids map[string][]uint64) error {
	for repo, wanted := range ids {
		if err := c.readFor(ctx, s, repo, wanted); err != nil {
			return err
		}
	}
	return nil
}

func (c *Cache) readFor(ctx context.Context, s *Scope, repo string, ids []uint64) error {
	at := address{s.db, repo}
	p := c.enter(at)
	defer c.exit(at, p)
	for {
		d := s.dictionary(repo)
		if d != nil && d.hasAll(ids) {
			return nil
		}
		q, isMine := c.ask(at, p, func(ctx context.Context) (bool, error) {
			if d != nil {
				return false, c.readNewer(ctx, at, p, d)
			}
			// The request has declared none, for example because it has made the repository.
			return false, c.read(ctx, at, p, nil)
		})
		if err := q.wait(ctx, repo); err != nil {
			return err
		}
		if !isMine {
			continue
		}
		if q.err == nil && d == nil {
			current, _ := c.look(p)
			s.declare(repo, current)
		}
		return q.err
	}
}

// readNewer reads what is newer than d, which need not be the present dictionary.
func (c *Cache) readNewer(ctx context.Context, at address, p *place, d *Dictionary) error {
	began := c.tick()
	receipt, refused, err := c.dump(ctx, at, d)
	switch {
	case isGone(refused) || err == nil && receipt.incarnation != d.incarnation:
		c.drop(p, d)
		return &Error{Repo: at.repo, Refused: refused, Err: ErrReplaced}
	case err != nil:
		return &Error{Repo: at.repo, Refused: refused, Err: err}
	}
	d.add(receipt.entries)
	d.reach(receipt.mark)
	if current, _ := c.look(p); current == d {
		c.wasRead(p, began)
	}
	return nil
}
