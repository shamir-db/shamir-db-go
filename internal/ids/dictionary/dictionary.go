// Package dictionary keeps the names of the fields of each repository, by database: a client
// sends ids and gets ids back. It learns them from the grant of a session, by reading and by
// registering names. Whoever needs the same names at the same time waits for one answer.
//
// A dictionary belongs to one instance of a repository, which its incarnation names. A
// repository that was dropped and made again has another one, whose ids mean something else.
package dictionary

import (
	"sync"

	"github.com/shamir-db/shamir-db-go/internal/named"
	"github.com/shamir-db/shamir-db-go/internal/session/frame"
)

// Dictionary is the dictionary of one instance of a repository. Names are only added.
type Dictionary struct {
	incarnation [16]byte

	mu    sync.RWMutex
	ids   map[string]uint64
	names map[uint64]string
	// mark: all names with ids up to here are known, when whole is set.
	mark  uint64
	whole bool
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

// find gives the ids of the names that are known, and the fields that have none: those that
// may stay without one, and those that have to be registered.
func (d *Dictionary) find(fields []named.WantedField) (ids map[string]uint64, absent, unregistered []string) {
	d.mu.RLock()
	defer d.mu.RUnlock()
	ids = make(map[string]uint64, len(fields))
	for _, field := range fields {
		id, known := d.ids[field.Name]
		switch {
		case known:
			ids[field.Name] = id
		case field.Use == named.Read:
			absent = append(absent, field.Name)
		default:
			unregistered = append(unregistered, field.Name)
		}
	}
	return ids, absent, unregistered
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
	repos map[string]*Dictionary
}

// Names are the ids for the body of the request.
func (s *Scope) Names() named.Names { return s.names }

// Name gives the name of a field id in the dictionary that the request declares.
func (s *Scope) Name(repo string, id uint64) (string, bool) {
	d := s.repos[repo]
	if d == nil {
		return "", false
	}
	return d.name(id)
}
