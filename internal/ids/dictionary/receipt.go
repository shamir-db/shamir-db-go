package dictionary

import (
	"context"
	"errors"
	"sync"

	"github.com/shamir-db/shamir-db-go/internal/msgpack"
	"github.com/shamir-db/shamir-db-go/internal/named"
	"github.com/shamir-db/shamir-db-go/internal/schema"
	"github.com/shamir-db/shamir-db-go/internal/session/frame"
	"github.com/shamir-db/shamir-db-go/value"
)

// codeMismatch: the incarnation of the request is not that of the repository.
const codeMismatch = "dictionary_mismatch"

// numbers are those of the way to the receipt in a reply.
type numbers struct {
	batch, response, results, records, dictionary uint64
	dump, touch                                   uint64
	kind, incarnation, mark, entries              uint64
}

var load = sync.OnceValues(func() (numbers, error) {
	tables, err := schema.Load()
	if err != nil {
		return numbers{}, err
	}
	find := schema.NewFinder(tables)
	num := numbers{
		batch:       find.Variant("DbResponse", "batch"),
		response:    find.VariantMember("DbResponse", "batch", "response"),
		results:     find.Member("BatchResponse", "results"),
		records:     find.Member("QueryResult", "records"),
		dictionary:  find.Variant("QueryRecord", "dictionary"),
		dump:        find.Variant("DictionaryReceipt", "dump"),
		touch:       find.Variant("DictionaryReceipt", "touch"),
		incarnation: find.VariantMember("DictionaryReceipt", "dump", "incarnation"),
		mark:        find.VariantMember("DictionaryReceipt", "dump", "watermark"),
		// The ids of a `touch` have the same number.
		entries: find.VariantMember("DictionaryReceipt", "dump", "entries"),
	}
	return num, find.Err()
})

// receipt is the answer to a reading.
type receipt struct {
	incarnation [16]byte
	mark        uint64
	entries     []frame.DictionaryEntry
}

// dump reads the names of a repository, or those that are newer than d.
func (c *Cache) dump(ctx context.Context, at address, d *Dictionary) (receipt, string, error) {
	operation := value.Object{{Name: "interner_dump", Value: at.repo}}
	if d != nil {
		if mark, whole := d.position(); whole {
			operation = append(operation, value.Member{Name: "since", Value: mark})
		}
		operation = append(operation, value.Member{Name: "incarnation", Value: d.incarnation[:]})
	}
	num, answer, refused, err := c.run(ctx, at.db, operation)
	if err != nil {
		return receipt{}, refused, err
	}
	incarnation, _ := memberOf(answer, num.incarnation).([]byte)
	list, isList := memberOf(answer, num.entries).([]any)
	if memberOf(answer, num.kind) != any(num.dump) || len(incarnation) != 16 || !isList {
		return receipt{}, "", errUnexpected
	}
	out := receipt{incarnation: [16]byte(incarnation), entries: make([]frame.DictionaryEntry, len(list))}
	out.mark, _ = memberOf(answer, num.mark).(uint64)
	for i, item := range list {
		pair, _ := item.([]any)
		if len(pair) != 2 {
			return receipt{}, "", errUnexpected
		}
		out.entries[i].ID, _ = pair[0].(uint64)
		out.entries[i].Name, _ = pair[1].(string)
	}
	return out, "", nil
}

// touch registers names in the dictionary d.
func (c *Cache) touch(ctx context.Context, at address, d *Dictionary, names []string) ([]frame.DictionaryEntry, string, error) {
	list := make([]any, len(names))
	for i, name := range names {
		list[i] = name
	}
	num, answer, refused, err := c.run(ctx, at.db, value.Object{
		{Name: "interner_touch", Value: at.repo}, {Name: "names", Value: list}, {Name: "incarnation", Value: d.incarnation[:]},
	})
	if err != nil {
		return nil, refused, err
	}
	ids, _ := memberOf(answer, num.entries).([]any)
	if memberOf(answer, num.kind) != any(num.touch) || len(ids) != len(names) {
		return nil, "", errUnexpected
	}
	entries := make([]frame.DictionaryEntry, len(names))
	for i, name := range names {
		entries[i].Name = name
		entries[i].ID, _ = ids[i].(uint64)
	}
	return entries, "", nil
}

var errUnexpected = errors.New("the server has answered something else than names")

// run sends one operation alone in a batch and finds the receipt in the reply.
func (c *Cache) run(ctx context.Context, db string, operation value.Object) (num numbers, answer any, refused string, err error) {
	if num, err = load(); err != nil {
		return num, nil, "", err
	}
	request, err := named.New(value.Object{
		{Name: "op", Value: "execute"}, {Name: "query_version", Value: int64(5)}, {Name: "db", Value: db},
		{Name: "batch", Value: value.Object{
			{Name: "id", Value: int64(1)}, {Name: "queries", Value: value.Object{{Name: "names", Value: operation}}},
		}},
	})
	if err != nil {
		return num, nil, "", err
	}
	reply, refused, err := c.send(ctx, request)
	if err != nil {
		return num, nil, refused, err
	}
	result := memberOf(memberOf(memberOf(reply, num.batch), num.response), num.results)
	records, _ := memberOf(memberOf(result, 0), num.records).([]any)
	if len(records) != 1 {
		return num, nil, "", errUnexpected
	}
	if answer = memberOf(records[0], num.dictionary); answer == nil {
		return num, nil, "", errUnexpected
	}
	return num, answer, "", nil
}

// memberOf finds a member of a numeric map, or gives nil.
func memberOf(v any, number uint64) any {
	entries, _ := v.(msgpack.Map)
	for _, entry := range entries {
		if entry.Key == any(number) {
			return entry.Value
		}
	}
	return nil
}
