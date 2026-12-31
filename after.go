package shamir

import (
	"fmt"

	"github.com/shamir-db/shamir-db-go/internal/named"
	"github.com/shamir-db/shamir-db-go/internal/named/form"
	"github.com/shamir-db/shamir-db-go/internal/named/tree"
	"github.com/shamir-db/shamir-db-go/value"
)

// afterAnIndex refuses a read with query.Query.After that the server is certain to refuse,
// because it runs outside of a transaction and no index can answer it. The server would say only
// `validation`, and what the batch has done before would stay.
//
// The rules are those of the crate shamir-engine-table, src/read: only
// try_plan_keyset_seek_with_interner (planning/read_planner.rs) finds a way for such a read, and
// every other one refuses the key (dispatch/collect.rs, planning/read_index_scan.rs). Whether the
// index is there only the server knows.
func afterAnIndex(request *named.Request) error {
	if request.Op() != "execute" {
		// A batch of an open transaction reads the table itself.
		return nil
	}
	return afterIn(request.Get("batch"), "")
}

// afterIn looks at the operations of one body, whose own stands around it.
func afterIn(body any, around string) error {
	if transactional, _ := tree.Get(body, "transactional"); transactional == true {
		return nil
	}
	queries, _ := tree.Get(body, "queries")
	entries, _ := queries.(value.Object)
	for _, entry := range entries {
		operation, _ := entry.Value.(value.Object)
		if when, _ := tree.Get(operation, "when"); when != nil || form.Waits(operation) {
			// The server may leave it out, and then nobody refuses it. For the same reason a loop is
			// passed over: it may have no turn.
			continue
		}
		alias := around + form.AliasOf(entry.Name)
		if inside, isBatch := tree.Get(operation, "batch"); isBatch {
			if err := afterIn(inside, alias+"."); err != nil {
				return err
			}
			continue
		}
		if why := noIndexFor(operation); why != "" {
			failure := invalid("After: outside of a transaction it goes along a sorted index, "+why+
				"; in a batch with Transactional it needs none, and reads the whole table for each page", nil)
			failure.Place = fmt.Sprintf("operation %q", alias)
			return failure
		}
	}
	return nil
}

// noIndexFor says why no index answers a read that goes on behind a key. It is empty for every
// other operation.
func noIndexFor(read value.Object) string {
	get := func(node any, name string) any {
		member, _ := tree.Get(node, name)
		return member
	}
	page := get(read, "pagination")
	if get(page, "mode") != any("After") {
		return ""
	}
	if moment := get(get(read, "temporal"), "kind"); moment != nil && moment != any("latest") || get(read, "explain") == true {
		// An earlier moment is read without an index, and a plan is no read.
		return ""
	}
	key, _ := tree.ItemsOf(get(page, "key"))
	order, _ := tree.ItemsOf(get(get(read, "order_by"), "items"))
	limit, _ := tree.Look(get(page, "limit"), nil)
	switch {
	case get(read, "where") != nil:
		return "which answers no Where"
	case len(order) != 1 || len(key) != 1:
		return "which has one field, so OrderBy and the key have one too"
	case get(get(order[0], "field"), "identity") == true:
		return "and there is none of the record id"
	case limit.Kind == tree.Null || limit.Kind == tree.Int && limit.Int == 0:
		return "and as far as a Limit says, which is missing or 0"
	case get(read, "count_total") == true:
		return "which gives no CountTotal"
	}
	return ""
}
