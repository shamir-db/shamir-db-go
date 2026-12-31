package named

import (
	"slices"
	"strings"

	"github.com/shamir-db/shamir-db-go/internal/named/lower"
	"github.com/shamir-db/shamir-db-go/internal/named/tree"
)

// Use says what becomes of a field name that has no id yet.
type Use = lower.Use

const (
	// Read: the request only reads, and a name nobody has written matches nothing.
	Read = lower.Read
	// Wish: the caller registers the name if the user may do that. The server gives the
	// versions of a full history their number and time only under names that have ids.
	Wish = lower.Wish
	// Write: the caller registers the name under the rights of the user before
	// Request.Encode.
	Write = lower.Write
)

// HistoryNames are the names under which the server puts the number and the time of each
// version in a full history: that of whole records, see Operation.History.
var HistoryNames = lower.HistoryNames

// Wanted is what a request asks of the dictionaries, in the order of its scope table.
type Wanted []WantedRepo

// WantedRepo is a repository of the request. One without fields still has to be
// declared, when it has a dictionary.
type WantedRepo struct {
	Repo   string
	Fields []WantedField
}

// WantedField is a field name and its use, in the order the request names them.
type WantedField struct {
	Name string
	Use  Use
}

// Names are the dictionaries that the caller has found, by repository. One that does
// not exist, such as one that this very request creates, is left out.
type Names map[string]Dictionary

// Dictionary is the dictionary of one repository: the instance that the ids belong to,
// and the ids of the names. A name without an id is left out.
//
// Request.Encode only reads IDs, so requests may share it. Nobody may write to it
// meanwhile: a cache that learns names gives a new map for them.
type Dictionary struct {
	Incarnation [16]byte
	IDs         map[string]uint64
}

// lookup answers the walk from what the caller has found.
type lookup struct {
	names Names
	// wanted is what the request asks for, absent the names of it that have no id, by
	// repository and in their order. They are gathered for the first of them.
	wanted Wanted
	absent map[string][]string
}

func newLookup(names Names, wanted Wanted) *lookup {
	return &lookup{names: names, wanted: wanted, absent: map[string][]string{}}
}

// absentID is the id of a name that nobody has written. With one id for two of them the
// server would find a column or a key twice.
func (l *lookup) absentID(repo, name string) uint64 {
	absent, gathered := l.absent[repo]
	if !gathered {
		for _, wanted := range l.wanted {
			if wanted.Repo != repo {
				continue
			}
			for _, field := range wanted.Fields {
				if _, known := l.names[repo].IDs[field.Name]; !known {
					absent = append(absent, field.Name)
				}
			}
		}
		slices.Sort(absent)
		l.absent[repo] = absent
	}
	at, _ := slices.BinarySearch(absent, name)
	return lower.NeverIssued - uint64(at)
}

func (l *lookup) Field(repo, name string, use Use, at *tree.Place) (uint64, error) {
	dictionary, known := l.names[repo]
	if !known {
		return 0, at.Fail(tree.KindName, "repository %s has no dictionary, so its field names have no ids", tree.Quote(repo))
	}
	id, known := dictionary.IDs[name]
	switch {
	case known && id == 0:
		return 0, at.Fail(tree.KindName, "field %s of repository %s was given the id 0", tree.Quote(name), tree.Quote(repo))
	case known:
		return id, nil
	case use == Read:
		return l.absentID(repo, name), nil
	}
	return 0, at.Fail(tree.KindName, "field %s of repository %s is not registered", tree.Quote(name), tree.Quote(repo))
}

func (l *lookup) Note(string, string, Use) {}

func (l *lookup) Incarnation(repo string) ([16]byte, bool) {
	dictionary, known := l.names[repo]
	return dictionary.Incarnation, known
}

// maxNameBytes is the longest name that a dictionary takes.
const maxNameBytes = 256

// registrable reports whether a dictionary takes a name.
func registrable(name string) bool {
	return name != "" && name != "*" && len(name) <= maxNameBytes && !strings.Contains(name, "\x00")
}

// collector remembers the names and gives ids that are never sent. Those of one
// repository differ, so that the request can be checked with them.
type collector struct {
	repos map[string]*asked
	order []string
}

// asked are the names of one repository.
type asked struct {
	fields []WantedField
	// index finds a name in fields.
	index map[string]int
}

func (c *collector) repo(name string) *asked {
	repo := c.repos[name]
	if repo == nil {
		repo = &asked{index: map[string]int{}}
		c.repos[name] = repo
		c.order = append(c.order, name)
	}
	return repo
}

func (c *collector) Field(repo, name string, use Use, at *tree.Place) (uint64, error) {
	if use == Write && !registrable(name) {
		return 0, at.Refuse(`%s cannot name a field: a name has 1 to %d bytes, no NUL and is not "*"`, tree.Quote(name), maxNameBytes)
	}
	return c.remember(repo, name, use), nil
}

func (c *collector) Note(repo, name string, use Use) { c.remember(repo, name, use) }

// remember gives the number of a name among those of its repository, from 1.
func (c *collector) remember(repo, name string, use Use) uint64 {
	asked := c.repo(repo)
	at, known := asked.index[name]
	if !known {
		at = len(asked.fields)
		asked.index[name] = at
		asked.fields = append(asked.fields, WantedField{Name: name, Use: use})
	}
	asked.fields[at].Use = max(asked.fields[at].Use, use)
	return uint64(at) + 1
}

func (c *collector) Incarnation(string) ([16]byte, bool) { return [16]byte{}, true }
