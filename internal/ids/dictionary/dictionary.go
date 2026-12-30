// Package dictionary keeps the names of the fields of each repository, by database: a client
// sends ids and gets ids back. It learns them from the grant of a session, by reading and by
// registering names. Whoever needs the same names at the same time waits for one answer.
//
// The server gives each dictionary an incarnation when it loads the repository, and keeps that in
// memory only. So another one says that the ids may mean something else, and not why: the
// repository was dropped and made again, or the server was only started again.
package dictionary

import (
	"maps"
	"slices"
	"sync"

	"github.com/shamir-db/shamir-db-go/internal/named"
	"github.com/shamir-db/shamir-db-go/internal/session/frame"
)

// Dictionary is one incarnation of the dictionary of a repository. Names are only added.
type Dictionary struct {
	incarnation [16]byte

	mu    sync.RWMutex
	ids   map[string]uint64
	names map[uint64]string
	// mark: all names with ids up to here are known, when whole is set.
	mark  uint64
	whole bool
	// refused are the names that the user may not register in this session.
	refused map[string]struct{}
}

func newDictionary(incarnation [16]byte) *Dictionary {
	return &Dictionary{incarnation: incarnation, ids: map[string]uint64{}, names: map[uint64]string{}}
}

// add takes names of the server. A name keeps the id it has.
func (d *Dictionary) add(entries []frame.DictionaryEntry) {
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, entry := range entries {
		if _, known := d.names[entry.ID]; !known {
			d.names[entry.ID] = entry.Name
			d.ids[entry.Name] = entry.ID
		}
	}
}

// reach says that all names up to mark are known.
func (d *Dictionary) reach(mark uint64) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.mark, d.whole = max(d.mark, mark), true
}

// position is where the next reading begins; whole is false when it has to read all.
func (d *Dictionary) position() (mark uint64, whole bool) {
	d.mu.RLock()
	defer d.mu.RUnlock()
	return d.mark, d.whole
}

// found is what a dictionary knows of the names of a request.
type found struct {
	ids map[string]uint64
	// absent: a name has no id and may stay so.
	absent bool
	// written and wished are those to register: the request writes them, or its reply is
	// better with them. A name that was refused is no wish any more.
	written, wished []string
}

func (d *Dictionary) find(fields []named.WantedField) found {
	d.mu.RLock()
	defer d.mu.RUnlock()
	f := found{ids: make(map[string]uint64, len(fields))}
	for _, field := range fields {
		id, known := d.ids[field.Name]
		_, refused := d.refused[field.Name]
		switch {
		case known:
			f.ids[field.Name] = id
		case field.Use == named.Write:
			f.written = append(f.written, field.Name)
		case field.Use == named.Wish && !refused:
			f.wished = append(f.wished, field.Name)
		default:
			f.absent = true
		}
	}
	return f
}

func (d *Dictionary) refuse(names []string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.refused == nil {
		d.refused = map[string]struct{}{}
	}
	for _, name := range names {
		d.refused[name] = struct{}{}
	}
}

func (d *Dictionary) askAgain() {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.refused = nil
}

func (d *Dictionary) name(id uint64) (string, bool) {
	d.mu.RLock()
	defer d.mu.RUnlock()
	name, known := d.names[id]
	return name, known
}

func (d *Dictionary) hasAll(ids []uint64) bool {
	d.mu.RLock()
	defer d.mu.RUnlock()
	for _, id := range ids {
		if _, known := d.names[id]; !known {
			return false
		}
	}
	return true
}

// Scope is what one request was written with: the dictionaries that it declares. They stay
// those of the request when a repository gets another one meanwhile, so the ids of its reply
// are never read by the wrong names.
type Scope struct {
	db    string
	names named.Names

	// The pages of a cursor share the scope of the request that has opened it.
	mu    sync.RWMutex
	repos map[string]*Dictionary
}

// Names are the ids for the body of the request.
func (s *Scope) Names() named.Names { return s.names }

// Lacks reports whether the request was written without an id for one of these names.
func (s *Scope) Lacks(repo string, names ...string) bool {
	return slices.ContainsFunc(names, func(name string) bool { return !s.has(repo, name) })
}

func (s *Scope) has(repo, name string) bool {
	_, known := s.names[repo].IDs[name]
	return known
}

func (s *Scope) dictionary(repo string) *Dictionary {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.repos[repo]
}

func (s *Scope) declare(repo string, d *Dictionary) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.repos[repo] = d
}

func (s *Scope) declared() map[string]*Dictionary {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return maps.Clone(s.repos)
}

// Name gives the name of a field id in the dictionary that the request declares.
func (s *Scope) Name(repo string, id uint64) (string, bool) {
	d := s.dictionary(repo)
	if d == nil {
		return "", false
	}
	return d.name(id)
}
