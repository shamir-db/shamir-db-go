package wire

import (
	"slices"
	"strconv"
	"strings"

	"github.com/shamir-db/shamir-db-go/internal/msgpack"
)

// checksByName are the types whose members depend on each other.
func checksByName() map[string]check {
	return map[string]check{
		"Scopes":             checkScopes,
		"NestedBatch":        checkNestedBatch,
		"IdPath":             checkPath,
		"FieldId":            checkField,
		"FieldName":          checkFieldName,
		"ReturningField":     checkReturningField,
		"InsertConflict":     checkInsertConflict,
		"Select":             checkSelect,
		"GroupBy":            checkGroupBy,
		"FnCall":             checkCall,
		"CreateIndexOp":      checkCreateIndex,
		"TransactionInfo":    checkTransaction,
		"SubscribeGrant":     checkSubscribeGrant,
		"UnsubscribeGrant":   checkUnsubscribeGrant,
		"SubscriptionPush":   checkPush,
		"SubscriptionRecord": checkRecord,
		"WireFault":          checkFault,
		"ListIndexesReceipt": checkListIndexes,
		"DictionaryEntries":  checkDictionary,
	}
}

// itemsOf are the items of an array that its table has accepted.
func itemsOf(value any) []any {
	items, _ := value.([]any)
	return items
}

// firstRepeated finds an item whose key an earlier one has too, or gives -1.
func firstRepeated[K comparable](items []any, key func(item any) K) int {
	seen := make(map[K]struct{}, len(items))
	for i, item := range items {
		name := key(item)
		if _, twice := seen[name]; twice {
			return i
		}
		seen[name] = struct{}{}
	}
	return -1
}

func checkScopes(_ *numbers, value any) error {
	repo := func(scope any) string {
		name, _ := itemsOf(scope)[0].(string)
		return name
	}
	if at := firstRepeated(itemsOf(value), repo); at >= 0 {
		return inItem(refuse("a repository has two scopes"), at)
	}
	return nil
}

// checkNestedBatch: the scopes of the outer batch hold for the inner ones.
func checkNestedBatch(num *numbers, value any) error {
	if _, found := lookup(value, num.scopes); found {
		return refuse("a nested batch has no scopes of its own")
	}
	return nil
}

func checkPath(_ *numbers, value any) error {
	if len(itemsOf(value)) == 0 {
		return refuse("a field path has at least one field")
	}
	return nil
}

func checkField(_ *numbers, value any) error {
	if value == any(uint64(0)) {
		return refuse("0 is no field id")
	}
	return nil
}

func checkFieldName(_ *numbers, value any) error {
	if len(itemsOf(value)) != 1 {
		return refuse("a field name is a path of one field")
	}
	return nil
}

func checkReturningField(num *numbers, value any) error {
	if path, ok := value.([]any); ok {
		return checkFieldName(num, path)
	}
	if number, _ := variantOf(value); number != num.identityTarget {
		return refuse("only a field or the record id can be returned")
	}
	return nil
}

func checkInsertConflict(num *numbers, value any) error {
	target := itemsOf(memberOf(value, num.conflictTarget))
	if len(target) == 0 {
		return refuse("a conflict has at least one target")
	}
	field := func(path any) any { return itemsOf(path)[0] }
	if firstRepeated(target, field) >= 0 {
		return refuse("a conflict target is given twice")
	}
	return nil
}

// checkSelect: `all` stands alone, every other item is numbered by its place.
func checkSelect(num *numbers, value any) error {
	items := itemsOf(memberOf(value, num.selectItems))
	for i, item := range items {
		number, payload := variantOf(item)
		alias, numbered := num.aliases[number]
		if !numbered {
			if len(items) != 1 {
				return refuse("`all` stands alone in a selection")
			}
			continue
		}
		if memberOf(payload, alias) != any(uint64(i)) {
			return refuse("item %d has the alias %d", i, i)
		}
	}
	return nil
}

func checkGroupBy(num *numbers, value any) error {
	outputs := itemsOf(memberOf(value, num.groupOutputs))
	if len(outputs) != len(itemsOf(memberOf(value, num.groupFields))) {
		return refuse("each grouping key has one output slot")
	}
	slot := func(slot any) any { return slot }
	if firstRepeated(outputs, slot) >= 0 {
		return refuse("two grouping keys have the same output slot")
	}
	return nil
}

// checkCall: some functions take names of fields, which are not values.
func checkCall(num *numbers, value any) error {
	number, call := variantOf(value)
	name, _ := call.(string)
	var args []any
	if number == num.callComplex {
		name, _ = memberOf(call, num.callName).(string)
		args = itemsOf(memberOf(call, num.callArgs))
	}
	name = strings.ToLower(name)
	wanted, known := argumentsOf[name]
	if !known {
		return nil
	}
	if len(args) == 1 && (wanted.key && num.isKey(args[0]) || wanted.keys && num.areKeys(args[0]) || wanted.path && num.isPath(args[0])) {
		return nil
	}
	return refuse("the function %s takes one argument, which names fields", name)
}

// argumentsOf are the forms the one argument of a function may have.
var argumentsOf = map[string]struct{ key, keys, path bool }{
	"pick":      {keys: true},
	"omit":      {keys: true},
	"object":    {keys: true},
	"has_key":   {key: true},
	"value_nav": {path: true},
	"exists":    {path: true},
	"get_path":  {keys: true, path: true},
}

func (num *numbers) isKey(argument any) bool {
	number, _ := variantOf(argument)
	return number == num.literalKey
}

func (num *numbers) areKeys(argument any) bool {
	number, items := variantOf(argument)
	return number == num.array && !slices.ContainsFunc(itemsOf(items), func(item any) bool { return !num.isKey(item) })
}

func (num *numbers) isPath(argument any) bool {
	number, _ := variantOf(argument)
	return number == num.navigation
}

// stemmers are the languages of the tokenizer `stemmed_...`.
var stemmers = strings.Fields(`english en russian ru arabic ar danish da dutch nl finnish fi
	french fr german de greek el hungarian hu italian it norwegian no portuguese pt
	romanian ro spanish es swedish sv tamil ta turkish tr`)

func checkCreateIndex(num *numbers, value any) error {
	if name, ok := memberOf(value, num.tokenizer).(string); ok && !isTokenizer(name) {
		return refuse("the tokenizer %q is not known", name)
	}
	if name, ok := memberOf(value, num.metric).(string); ok && name != "l2" && name != "dot" && name != "cosine" {
		return refuse("the vector metric %q is not known", name)
	}
	if name, ok := memberOf(value, num.quantization).(string); ok && strings.ToLower(name) != "sq8" {
		return refuse("the vector quantization %q is not known", name)
	}
	return nil
}

func isTokenizer(name string) bool {
	switch name {
	case "whitespace", "unicode", "ngram":
		return true
	}
	if size, ok := strings.CutPrefix(name, "ngram"); ok {
		number, err := strconv.ParseUint(size, 10, 8)
		return err == nil && number > 0
	}
	language, ok := strings.CutPrefix(name, "stemmed_")
	return ok && slices.Contains(stemmers, language)
}

func checkTransaction(num *numbers, value any) error {
	visibility := memberOf(value, num.txVisibility)
	reason := memberOf(value, num.txReason)
	switch memberOf(value, num.txStatus) {
	case num.committed:
		if visibility == nil || reason != nil {
			return refuse("a committed transaction has its visibility and no reason")
		}
		if number, state := variantOf(visibility); number == num.pending {
			through, _ := memberOf(state, num.visibleThrough).(uint64)
			blocking, _ := memberOf(state, num.blockingVersion).(uint64)
			if through+1 != blocking || blocking == 0 {
				return refuse("the blocking version follows the visible one")
			}
		}
	case num.aborted:
		if visibility != nil {
			return refuse("an aborted transaction has no visibility")
		}
	default:
		if visibility != nil || reason != nil || memberOf(value, num.txCommitVersion) == nil {
			return refuse("an indeterminate transaction has only its commit version")
		}
	}
	return nil
}

func checkSubscribeGrant(num *numbers, value any) error {
	if memberOf(value, num.subscribed) != true {
		return refuse("the mark of a grant is `true`")
	}
	_, granted := lookup(value, num.grantSub)
	if _, refused := lookup(value, num.grantError); granted == refused {
		return refuse("a grant has either its subscription or its fault")
	}
	return nil
}

func checkUnsubscribeGrant(num *numbers, value any) error {
	if memberOf(value, num.unsubscribed) != true {
		return refuse("the mark of a grant is `true`")
	}
	return nil
}

func checkPush(num *numbers, value any) error {
	_, data := lookup(value, num.pushData)
	_, gap := lookup(value, num.pushGap)
	allowed := !data && !gap
	switch memberOf(value, num.pushKind) {
	case num.event:
		allowed = data && !gap
	case num.gap:
		allowed = !data
	}
	if !allowed {
		return refuse("the kind of the push does not fit its members")
	}
	return nil
}

func checkRecord(num *numbers, value any) error {
	if _, found := lookup(value, num.recordValue); found && memberOf(value, num.recordOp) == any(num.deleted) {
		return refuse("a deleted record has no value")
	}
	return nil
}

func checkListIndexes(num *numbers, value any) error {
	if memberOf(value, num.listTarget) != any(num.indexes) {
		return refuse("the target of this list is %d", num.indexes)
	}
	return nil
}

func checkDictionary(_ *numbers, value any) error {
	last := uint64(0)
	names := map[string]struct{}{}
	for i, item := range itemsOf(value) {
		entry := itemsOf(item)
		field, _ := entry[0].(uint64)
		name, _ := entry[1].(string)
		_, twice := names[name]
		if field <= last || name == "" || twice {
			return inItem(refuse("the ids of a dictionary ascend, and its names are unique"), i)
		}
		last = field
		names[name] = struct{}{}
	}
	return nil
}

// checkFault: which members a fault has depends on its code.
func checkFault(num *numbers, value any) error {
	fault := &num.fault
	has := func(number uint64) bool { _, found := lookup(value, number); return found }
	code, _ := memberOf(value, fault.code).(uint64)
	ambiguous := code == fault.ambiguousOutput
	if has(fault.faults) {
		leaves := itemsOf(memberOf(value, fault.faults))
		if err := checkLeaves(len(leaves)); err != nil {
			return err
		}
		for i, leaf := range leaves {
			if _, nested := lookup(leaf, fault.faults); nested {
				return inItem(refuse("a fault inside of a fault has none of its own"), i)
			}
		}
	}
	switch {
	case has(fault.path) && !has(fault.repo):
		return refuse("a fault with a path has the repository too")
	case ambiguous && (!has(fault.trace) || !has(fault.column)):
		return refuse("an ambiguous output has its operation and its column")
	case ambiguous && has(fault.path):
		return refuse("an ambiguous output has no path")
	case !ambiguous && has(fault.column):
		return refuse("only an ambiguous output has a column")
	case !ambiguous && code != fault.unknownScope && has(fault.trace):
		return refuse("this fault does not name an operation")
	}
	return nil
}

func checkLeaves(count int) error {
	if count == 0 || count > maxLeafFaults {
		return refuse("a fault has 1 to %d faults inside, not %d", maxLeafFaults, count)
	}
	return nil
}

// readReplyFault reads the fault of an error reply. A code that is not known here is
// kept and says nothing about the members beside it.
func readReplyFault(w walker, value any, depth int) (any, error) {
	return w.replyFault(value, depth, false)
}

func (w walker) replyFault(value any, depth int, leaf bool) (any, error) {
	fault := &w.num.fault
	entries, ok := value.(msgpack.Map)
	if !ok {
		return nil, refuse("expected a map of numbers, found %s", kindOf(value))
	}
	code, ok := memberOf(value, fault.code).(uint64)
	if !ok {
		return nil, refuse("a fault has the number of its code")
	}
	known := fault.codes.VariantAt(code) != nil
	var seen numberSet
	kept := make(msgpack.Map, 0, len(entries))
	for _, entry := range entries {
		number, ok := entry.Key.(uint64)
		if !ok {
			return nil, refuse("the number of a member is unsigned, not %s", kindOf(entry.Key))
		}
		if !seen.add(number) {
			return nil, refuse("member %d is given twice", number)
		}
		member := fault.members.At(number)
		switch {
		case member == nil:
			continue
		case member.Retired:
			return nil, inMember(refuse("member %d is retired", number), member.Name)
		case number == fault.code:
			kept = append(kept, entry)
			continue
		case !known:
			continue
		case entry.Value == nil:
			return nil, inMember(refuse("is left out when it has no value, not nil"), member.Name)
		}
		var err error
		if number == fault.faults {
			entry.Value, err = w.leafFaults(entry.Value, depth+1, leaf)
		} else {
			w.tolerant = false
			entry.Value, err = w.value(member.Type, entry.Value, depth+1)
		}
		if err != nil {
			return nil, inMember(err, member.Name)
		}
		kept = append(kept, entry)
	}
	if !known {
		return kept, nil
	}
	return kept, checkFault(&w.num, kept)
}

func (w walker) leafFaults(value any, depth int, leaf bool) (any, error) {
	leaves, ok := value.([]any)
	if leaf || !ok {
		return nil, refuse("expected an array of faults on one level, found %s", kindOf(value))
	}
	if err := checkLeaves(len(leaves)); err != nil {
		return nil, err
	}
	kept := make([]any, len(leaves))
	for i, item := range leaves {
		read, err := w.replyFault(item, depth+1, true)
		if err != nil {
			return nil, inItem(err, i)
		}
		kept[i] = read
	}
	return kept, nil
}
