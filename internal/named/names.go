package named

import (
	"math"

	"github.com/shamir-db/shamir-db-go/internal/named/lower"
	"github.com/shamir-db/shamir-db-go/internal/named/tree"
)

// Use says what becomes of a field name that has no id yet.
type Use = lower.Use

const (
	// Read: the request only reads, and a name nobody has written matches nothing.
	Read = lower.Read
	// Write: the caller registers the name under the rights of the user before
	// Request.Encode.
	Write = lower.Write
)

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
type Dictionary struct {
	Incarnation [16]byte
	IDs         map[string]uint64
}

// neverIssued is the id that no dictionary gives: a name nobody has written, in a read.
const neverIssued = math.MaxUint64

// lookup answers the walk from what the caller has found.
type lookup Names

func (names lookup) Field(repo, name string, use Use, at *tree.Place) (uint64, error) {
	dictionary, known := names[repo]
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
		return neverIssued, nil
	}
	return 0, at.Fail(tree.KindName, "field %s of repository %s is not registered", tree.Quote(name), tree.Quote(repo))
}

func (names lookup) Note(string, string, Use) {}

func (names lookup) Incarnation(repo string) ([16]byte, bool) {
	dictionary, known := names[repo]
	return dictionary.Incarnation, known
}

func (names lookup) Draft() bool { return false }

// collector remembers the names and gives ids that are never sent.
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

func (c *collector) Field(repo, name string, use Use, _ *tree.Place) (uint64, error) {
	c.Note(repo, name, use)
	return 1, nil
}

func (c *collector) Note(repo, name string, use Use) {
	asked := c.repo(repo)
	at, known := asked.index[name]
	if !known {
		asked.index[name] = len(asked.fields)
		asked.fields = append(asked.fields, WantedField{Name: name, Use: use})
		return
	}
	asked.fields[at].Use = max(asked.fields[at].Use, use)
}

func (c *collector) Incarnation(string) ([16]byte, bool) { return [16]byte{}, true }

func (c *collector) Draft() bool { return true }
