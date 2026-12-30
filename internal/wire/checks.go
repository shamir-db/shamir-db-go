package wire

import (
	"encoding/binary"
	"slices"
	"strconv"
	"strings"

	"github.com/shamir-db/shamir-db-go/internal/msgpack"
	"github.com/shamir-db/shamir-db-go/internal/schema"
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
		"InternerTouchOp":    checkTouch,
		"BatchRequest":       checkBatch,
		"Queries":            checkQueries,
		"SubBatchOp":         checkSubBatch,
		"ReadQuery":          checkReadQuery,
	}
}

// checkCount: the server takes no more than so many entries of one list.
func checkCount(count int, what string) error {
	if count > maxEntries {
		return beyond("a body has at most %d %s, not %d", maxEntries, what, count)
	}
	return nil
}

func checkBatch(num *numbers, value any) error {
	return checkCount(len(itemsOf(memberOf(value, num.returnOnly))), "results")
}

func checkQueries(_ *numbers, value any) error {
	queries, _ := value.(msgpack.Map)
	return checkCount(len(queries), "operations")
}

func checkSubBatch(num *numbers, value any) error {
	bindings, _ := memberOf(value, num.bindings).(msgpack.Map)
	return checkCount(len(bindings), "bindings")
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
	if err := checkCount(len(itemsOf(value)), "scopes"); err != nil {
		return err
	}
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
		return refuse("the tokenizer %q is not known", clip(name))
	}
	if name, ok := memberOf(value, num.metric).(string); ok && name != "l2" && name != "dot" && name != "cosine" {
		return refuse("the vector metric %q is not known", clip(name))
	}
	if name, ok := memberOf(value, num.quantization).(string); ok && strings.ToLower(name) != "sq8" {
		return refuse("the vector quantization %q is not known", clip(name))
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

const (
	// maxNameBytes is the longest field name of a dictionary.
	maxNameBytes = 256
	// maxTouched is how many names one operation registers.
	maxTouched = 256
	// maxDictionary is how many names one reply gives.
	maxDictionary = 1 << 20
)

func isFieldName(name string) bool { return name != "" && len(name) <= maxNameBytes }

func checkTouch(num *numbers, value any) error {
	names := itemsOf(memberOf(value, num.touched))
	if len(names) > maxTouched {
		return refuse("at most %d names are registered at once, not %d", maxTouched, len(names))
	}
	for _, item := range names {
		if name, _ := item.(string); !isFieldName(name) {
			return refuse("a field name has 1 to %d bytes", maxNameBytes)
		}
	}
	return nil
}

func checkDictionary(_ *numbers, value any) error {
	if count := len(itemsOf(value)); count > maxDictionary {
		return beyond("a dictionary has at most %d names, not %d", maxDictionary, count)
	}
	last := uint64(0)
	names := map[string]struct{}{}
	for i, item := range itemsOf(value) {
		entry := itemsOf(item)
		field, _ := entry[0].(uint64)
		name, _ := entry[1].(string)
		_, twice := names[name]
		if field <= last || !isFieldName(name) || twice {
			return inItem(refuse("the ids of a dictionary ascend, and its names are unique and have 1 to %d bytes", maxNameBytes), i)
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
// kept and says nothing about the members beside it; which members a known code has is
// up to the server.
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
			w.passed.over("WireFault", number)
			continue
		case member.Retired:
			return nil, inMember(refuse("member %d is retired", number), member.Name)
		case number == fault.faults && leaf:
			return nil, inMember(refuse("a fault inside of a fault has none of its own"), member.Name)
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
			var leaves []any
			if leaves, err = w.leafFaults(entry.Value, depth+1); err == nil && len(leaves) == 0 {
				continue
			}
			entry.Value = leaves
		} else {
			w.tolerant = false
			entry.Value, err = w.value(member.Type, entry.Value, depth+1)
		}
		if err != nil {
			return nil, inMember(err, member.Name)
		}
		kept = append(kept, entry)
	}
	return kept, nil
}

// leafFaults reads the faults inside of a fault. One with a code that is not known here
// says nothing and is left out.
func (w walker) leafFaults(value any, depth int) ([]any, error) {
	leaves, ok := value.([]any)
	if !ok {
		return nil, refuse("expected an array of faults, found %s", kindOf(value))
	}
	if err := checkLeaves(len(leaves)); err != nil {
		return nil, err
	}
	kept := make([]any, 0, len(leaves))
	for i, item := range leaves {
		read, err := w.replyFault(item, depth+1, true)
		if err != nil {
			return nil, inItem(err, i)
		}
		code, _ := memberOf(read, w.num.fault.code).(uint64)
		if w.num.fault.codes.VariantAt(code) != nil {
			kept = append(kept, read)
		}
	}
	return kept, nil
}

// queryNumbers are those of a ReadQuery and of its clauses.
type queryNumbers struct {
	// target is the type that a clause names a field or an output column by.
	target *schema.Type
	// item, filter and order are the types of the clauses.
	item, filter, order *schema.Type

	selection, where, groupBy, orderBy uint64
	having                             uint64
	fieldItem, fieldPath               uint64
}

func readQueryNumbers(find *schema.Finder) queryNumbers {
	return queryNumbers{
		target:    find.Type("FieldTarget"),
		item:      find.Type("SelectItem"),
		filter:    find.Type("Filter"),
		order:     find.Type("OrderBy"),
		selection: find.Member("ReadQuery", "select"),
		where:     find.Member("ReadQuery", "where"),
		groupBy:   find.Member("ReadQuery", "group_by"),
		orderBy:   find.Member("ReadQuery", "order_by"),
		having:    find.Member("GroupBy", "having"),
		fieldItem: find.Variant("SelectItem", "field"),
		fieldPath: find.VariantMember("SelectItem", "field", "path"),
	}
}

// slots are the output columns that a clause sees.
type slots map[uint64]struct{}

// checkReadQuery: only `having` and `order_by` name output columns, those that the
// query has. A grouping key takes the column that selects it, or the next free one.
func checkReadQuery(num *numbers, value any) error {
	query := &num.query
	visible := slots{}
	selection, selected := lookup(value, query.selection)
	items := itemsOf(memberOf(selection, num.selectItems))
	// Without a selection the query selects whole records: one item.
	next := uint64(1)
	if selected {
		next = uint64(len(items))
	}
	for i, item := range items {
		if err := num.checkOutputs(query.item, item, nil); err != nil {
			return err
		}
		if _, isColumn := item.(msgpack.Map); isColumn {
			visible[uint64(i)] = struct{}{}
		}
	}
	group := memberOf(value, query.groupBy)
	if err := num.addGroups(items, group, next, visible); err != nil {
		return err
	}
	for _, clause := range []struct {
		typ     *schema.Type
		value   any
		visible slots
	}{
		{query.filter, memberOf(value, query.where), nil},
		{query.filter, memberOf(group, query.having), visible},
		{query.order, memberOf(value, query.orderBy), visible},
	} {
		if clause.value == nil {
			continue
		}
		if err := num.checkOutputs(clause.typ, clause.value, clause.visible); err != nil {
			return err
		}
	}
	return nil
}

// addGroups checks the columns of the grouping keys and makes them visible; `next` is the
// first one that no item has.
func (num *numbers) addGroups(items []any, group any, next uint64, visible slots) error {
	outputs := itemsOf(memberOf(group, num.groupOutputs))
	if len(outputs) == 0 {
		return nil
	}
	selected := map[string]uint64{}
	for i, item := range items {
		if number, payload := variantOf(item); number == num.query.fieldItem {
			path := pathKey(memberOf(payload, num.query.fieldPath))
			if _, known := selected[path]; !known {
				selected[path] = uint64(i)
			}
		}
	}
	for i, field := range itemsOf(memberOf(group, num.groupFields)) {
		slot, _ := outputs[i].(uint64)
		column, known := selected[pathKey(field)]
		if known && slot == column {
			continue
		}
		if slot != next {
			return refuse("grouping key %d has the output slot %d, not %d", i, next, slot)
		}
		visible[slot] = struct{}{}
		next++
	}
	return nil
}

// pathKey tells field paths apart; an output or the record id is none.
func pathKey(path any) string {
	ids, isPath := path.([]any)
	if !isPath {
		return ""
	}
	var key []byte
	for _, item := range ids {
		id, _ := item.(uint64)
		key = binary.BigEndian.AppendUint64(key, id)
	}
	return string(key)
}

// checkOutputs refuses an output column that a clause does not see.
func (num *numbers) checkOutputs(typ *schema.Type, value any, visible slots) error {
	switch {
	case typ == num.query.target:
		number, payload := variantOf(value)
		if slot, isSlot := payload.(uint64); number == num.outputTarget && isSlot {
			if _, seen := visible[slot]; !seen {
				return refuse("the output column %d is not visible here", slot)
			}
		}
		return nil
	case typ.Flags.Rule:
		return nil
	case typ.Kind == schema.KindStruct:
		return num.checkMembers(typ.Members, value, visible)
	case typ.Kind == schema.KindNewtype:
		return num.checkInside(typ.Members.All()[0].Type, value, visible)
	}
	number, payload := variantOf(value)
	variant := typ.VariantAt(number)
	switch {
	case variant == nil || variant.Shape == schema.ShapeUnit:
		return nil
	case variant.Shape == schema.ShapeNewtype:
		return num.checkInside(variant.Members.All()[0].Type, payload, visible)
	}
	return num.checkMembers(variant.Members, payload, visible)
}

func (num *numbers) checkMembers(members schema.Members, value any, visible slots) error {
	for _, member := range members.All() {
		if err := num.checkInside(member.Type, memberOf(value, member.Number), visible); err != nil {
			return err
		}
	}
	return nil
}

func (num *numbers) checkInside(ref *schema.Ref, value any, visible slots) error {
	switch {
	case value == nil:
		return nil
	case ref.Op == schema.OpNamed:
		return num.checkOutputs(ref.Type, value, visible)
	case ref.Op == schema.OpOption:
		return num.checkInside(ref.Item(), value, visible)
	case ref.Op == schema.OpList:
		for _, item := range itemsOf(value) {
			if err := num.checkInside(ref.Item(), item, visible); err != nil {
				return err
			}
		}
	}
	return nil
}
