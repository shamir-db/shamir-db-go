package frame

import "github.com/shamir-db/shamir-db-go/internal/session/crypto"

// Grant opens a session, or a new generation of one.
type Grant struct {
	// Identity names the session for its whole life. It is the key material of
	// the tags on destructive operations.
	Identity crypto.Secret
	// Handle resumes the session; every generation has its own.
	Handle          crypto.Secret
	Generation      uint64
	GenerationNonce crypto.Secret
	ConnectionNonce crypto.Secret
	// ExpiresAtNS ends the session in Unix nanoseconds, counted from the login.
	ExpiresAtNS   uint64
	QueryVersions QueryVersions
	Dictionaries  []Dictionary
}

// QueryVersions are the versions of the query language the server takes.
type QueryVersions struct {
	Min uint8
	Max uint8
	// Announced is false for an old server, which named one version or none.
	Announced bool
}

// Dictionary holds the field names of one repository at the time of the grant.
type Dictionary struct {
	Database    string
	Repo        string
	Incarnation [16]byte
	Watermark   uint64
	// Complete is false when the names did not fit: fetch them separately.
	Complete bool
	Entries  []DictionaryEntry
}

// DictionaryEntry is one field name and its number.
type DictionaryEntry struct {
	ID   uint64
	Name string
}

const (
	maxDictionaryEntries = 1 << 20
	maxFieldNameBytes    = 256
	dictionaryMembers    = 6
)

func (r *reader) grant() Grant {
	return Grant{
		Identity:        r.secret32(),
		Handle:          r.secret32(),
		Generation:      r.uint(),
		GenerationNonce: r.secret32(),
		ConnectionNonce: r.secret32(),
		ExpiresAtNS:     r.uint(),
		QueryVersions:   r.queryVersions(),
		Dictionaries:    r.dictionaries(),
	}
}

// queryVersions reads [min, max], or the one number or nil of an old server.
func (r *reader) queryVersions() QueryVersions {
	if r.none() {
		return QueryVersions{}
	}
	if !r.atArray() {
		return QueryVersions{Max: uint8(r.upTo(0xff))}
	}
	if r.array() != 2 {
		r.fail("the range of query versions is not a pair")
	}
	return QueryVersions{Min: uint8(r.upTo(0xff)), Max: uint8(r.upTo(0xff)), Announced: true}
}

func (r *reader) dictionaries() []Dictionary {
	r.item++
	count := r.array()
	var out []Dictionary
	for ; count > 0 && r.ok(); count-- {
		out = append(out, r.dictionary())
	}
	return out
}

// dictionary reads a map with the keys 0 to 5, each at most once; only the
// entries may be absent.
func (r *reader) dictionary() Dictionary {
	var d Dictionary
	var seen [dictionaryMembers]bool
	for count := r.mapping(); count > 0 && r.ok(); count-- {
		member := r.key()
		if member >= dictionaryMembers || seen[member] {
			r.fail("an unknown or repeated dictionary member")
			break
		}
		seen[member] = true
		switch member {
		case 0:
			d.Database = r.text()
		case 1:
			d.Repo = r.text()
		case 2:
			copy(d.Incarnation[:], r.exact(len(d.Incarnation)))
		case 3:
			d.Watermark = r.uint()
		case 4:
			d.Complete = r.boolean()
		case 5:
			d.Entries = r.entries()
		}
	}
	for _, required := range seen[:dictionaryMembers-1] {
		if !required {
			r.fail("a dictionary member is missing")
		}
	}
	if !d.Complete && len(d.Entries) > 0 {
		r.fail("an incomplete dictionary with entries")
	}
	return d
}

// key reads a member number: an unsigned marker of any width.
func (r *reader) key() uint64 {
	before := r.unsignedOnly
	r.unsignedOnly = true
	n := r.uint()
	r.unsignedOnly = before
	return n
}

func (r *reader) entries() []DictionaryEntry {
	r.item++
	count := r.array()
	if count > maxDictionaryEntries {
		r.fail("too many dictionary entries")
	}
	var out []DictionaryEntry
	names := map[string]struct{}{}
	var previous uint64
	for ; count > 0 && r.ok(); count-- {
		if r.array() != 2 {
			r.fail("a dictionary entry is not a pair")
			break
		}
		entry := DictionaryEntry{ID: r.uint(), Name: r.text()}
		if entry.ID <= previous {
			r.fail("dictionary entries are not in ascending order")
		}
		if entry.Name == "" || len(entry.Name) > maxFieldNameBytes {
			r.fail("a field name is empty or too long")
		}
		if _, repeated := names[entry.Name]; repeated {
			r.fail("a field name repeats")
		}
		previous = entry.ID
		names[entry.Name] = struct{}{}
		out = append(out, entry)
	}
	return out
}
