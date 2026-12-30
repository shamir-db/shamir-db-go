package draft

import (
	"fmt"

	"github.com/shamir-db/shamir-db-go/internal/named/form"
	"github.com/shamir-db/shamir-db-go/value"
)

// DictionaryOp is an operation on the dictionary of a repository, which has a number for
// each name of a field. The client sends it by itself; no public package has it.
type DictionaryOp struct{ made Object }

// Format shows what the operation does and to which repository.
func (op DictionaryOp) Format(state fmt.State, _ rune) { op.made.Show(state) }

// Operation gives the operation to a batch.
func (op DictionaryOp) Operation() form.Part { return op.made.Part() }

func dictionaryOp(call, member, repo string, members ...string) Object {
	made := Operation("draft.DictionaryOp", call, append([]string{member}, members...)...)
	return made.Put(member, Name(repo, "a repository"), "repo")
}

func dumpNames(call, repo string) Object {
	return dictionaryOp(call, "interner_dump", repo, "since", "incarnation")
}

// DumpNames asks for the names of all fields of a repository with their ids.
func DumpNames(repo string) DictionaryOp { return DictionaryOp{dumpNames("DumpNames", repo)} }

// DumpNamesSince asks only for the names that came after this id into the dictionary of
// this incarnation, as an earlier reply has named them.
func DumpNamesSince(repo string, id value.FieldID, incarnation [16]byte) DictionaryOp {
	made := dumpNames("DumpNamesSince", repo).Set("since", uint64(id))
	return DictionaryOp{made.Set("incarnation", incarnation[:])}
}

// maxTouched is how many names one request registers, maxTouchedBytes how long one is.
const (
	maxTouched      = 256
	maxTouchedBytes = 256
)

// TouchNames gives an id to each of these names of fields that has none, and asks for the
// ids of all. The incarnation is that of the dictionary, from a reply to DumpNames.
func TouchNames(repo string, incarnation [16]byte, names ...string) DictionaryOp {
	made := dictionaryOp("TouchNames", "interner_touch", repo, "names", "incarnation").Put("names", Names(names, "a field"))
	switch {
	case len(names) == 0:
		made = made.Note(form.Refuse("no name is given"))
	case len(names) > maxTouched:
		made = made.Note(form.Refuse("one request takes at most %d names, not %d", maxTouched, len(names)))
	}
	for i, name := range names {
		if len(name) > maxTouchedBytes {
			made = made.Note(form.Refuse("the name has more than %d bytes", maxTouchedBytes), form.Item("name", i))
		}
	}
	return DictionaryOp{made.Set("incarnation", incarnation[:])}
}
