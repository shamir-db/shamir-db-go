package dictionary

import (
	"context"
	"errors"
	"fmt"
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

	mu     sync.Mutex
	places map[address]*place
	// clock counts what happens here, so that one can tell which of two things began first.
	clock uint64
}

type address struct{ db, repo string }

// place is where the dictionary of a repository is kept.
type place struct {
	// turn has room for the one who asks the server about this repository. The others
	// wait, and mostly find then what they wanted to ask for.
	turn chan struct{}
	// The mutex of the cache is for what follows.

	current *Dictionary
	// asked is when the newest reading of all names began.
	asked uint64
}

// New makes an empty cache.
func New(send Send) *Cache { return &Cache{send: send, places: map[address]*place{}} }

// rounds bounds how often one call asks about one repository: for its names, for names to
// register, and again when it was replaced meanwhile.
const rounds = 6

// ErrReplaced says that a repository was dropped and made again, or that it is gone, so that
// nobody knows the names of its former ids any more.
var ErrReplaced = errors.New("the repository was replaced: the field ids of the reply belong to a dictionary that is gone")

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

func (c *Cache) place(at address) *place {
	c.mu.Lock()
	defer c.mu.Unlock()
	p := c.places[at]
	if p == nil {
		p = &place{turn: make(chan struct{}, 1)}
		c.places[at] = p
	}
	return p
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
		d := c.put(c.place(address{grant.Database, grant.Repo}), grant.Incarnation, grant.Entries)
		if grant.Complete {
			d.reach(grant.Watermark)
		}
	}
}

// Forget gives up the dictionaries that a request has declared, after the server has said
// that one of them is not the present one.
func (c *Cache) Forget(s *Scope) {
	for repo, d := range s.repos {
		c.drop(c.place(address{s.db, repo}), d)
	}
}

// ForgetRepo gives up the dictionary of a repository that is dropped or renamed, or of every
// one of the database when repo is empty.
func (c *Cache) ForgetRepo(db, repo string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for at, p := range c.places {
		if at.db == db && (repo == "" || at.repo == repo) {
			p.current = nil
		}
	}
}

// Resolve finds the ids of the names that a request wants. It reads the names of a
// repository that it does not know, registers those that the request writes, and looks once
// for new names before it takes a name of a read for one that nobody has written.
//
// A repository that the server refuses to tell about is left out when the request names no
// field of it: then it is for the server to judge the request. That is so for one that the
// request itself creates.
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
	p := c.place(at)
	for range rounds {
		if d, ids, done := c.known(p, fields, since); done {
			return d, ids, nil
		}
		select {
		case p.turn <- struct{}{}:
		case <-ctx.Done():
			return nil, nil, &Error{Repo: at.repo, Err: ctx.Err()}
		}
		// Somebody else may have learned it meanwhile.
		d, ids, done := c.known(p, fields, since)
		var err error
		if !done {
			err = c.ask(ctx, at, p, d, fields)
		}
		<-p.turn
		if done || err != nil {
			return d, ids, err
		}
	}
	return nil, nil, &Error{Repo: at.repo, Err: errors.New("it was replaced again and again")}
}

// known gives the ids when nothing is left to ask for: every name has one, or only names of
// a read lack one and a reading that began after since has not found them.
func (c *Cache) known(p *place, fields []named.WantedField, since uint64) (d *Dictionary, ids map[string]uint64, done bool) {
	d, asked := c.look(p)
	if d == nil {
		return nil, nil, false
	}
	ids, absent, unregistered := d.find(fields)
	return d, ids, len(unregistered) == 0 && (len(absent) == 0 || asked > since)
}

// ask makes one step towards what is missing. The caller has the turn.
func (c *Cache) ask(ctx context.Context, at address, p *place, d *Dictionary, fields []named.WantedField) error {
	if d == nil {
		return c.read(ctx, at, p, nil)
	}
	if _, whole := d.position(); !whole {
		return c.read(ctx, at, p, nil)
	}
	if _, _, unregistered := d.find(fields); len(unregistered) > 0 {
		return c.register(ctx, at, p, d, unregistered)
	}
	return c.read(ctx, at, p, d)
}

// read asks for the names, or for those that are newer than d. When d is no longer the
// dictionary of the repository, it gives d up and returns nil: the next round reads all.
func (c *Cache) read(ctx context.Context, at address, p *place, d *Dictionary) error {
	began := c.tick()
	receipt, refused, err := c.dump(ctx, at, d)
	if d != nil && (refused != "" || err == nil && receipt.incarnation != d.incarnation) {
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
	p := c.place(at)
	select {
	case p.turn <- struct{}{}:
	case <-ctx.Done():
		return &Error{Repo: repo, Err: ctx.Err()}
	}
	defer func() { <-p.turn }()
	d := s.repos[repo]
	if d == nil {
		// The request has declared none, for example because it has made the repository.
		if err := c.read(ctx, at, p, nil); err != nil {
			return err
		}
		s.repos[repo], _ = c.look(p)
		return nil
	}
	if d.hasAll(ids) {
		return nil
	}
	began := c.tick()
	receipt, refused, err := c.dump(ctx, at, d)
	switch {
	case refused != "" || err == nil && receipt.incarnation != d.incarnation:
		c.drop(p, d)
		return &Error{Repo: repo, Refused: refused, Err: ErrReplaced}
	case err != nil:
		return &Error{Repo: repo, Err: err}
	}
	d.add(receipt.entries)
	d.reach(receipt.mark)
	if current, _ := c.look(p); current == d {
		c.wasRead(p, began)
	}
	return nil
}
