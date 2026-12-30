package wire

import (
	"math"
	"strconv"

	"github.com/shamir-db/shamir-db-go/internal/ids"
	"github.com/shamir-db/shamir-db-go/internal/msgpack"
	"github.com/shamir-db/shamir-db-go/internal/schema"
)

// maxDocument is how deep a document value may be nested.
const maxDocument = maxNesting

// The extensions of a document value.
const (
	// extComputed is an operand that the server computes for each row.
	extComputed = 1
	// extReflected is a field name of another repository, found in a value.
	extReflected = 2
)

// rulesByName are the types that no table describes.
func rulesByName() map[string]rule {
	return map[string]rule{
		"DVal":             documentRule(document{computed: true, reflected: true}),
		"LiteralDVal":      documentRule(document{}),
		"WriteDVal":        documentRule(document{computed: true}),
		"RowDVal":          documentRule(document{reflected: true}),
		"InsertRow":        packedRule(document{computed: true}, msgpack.Decode),
		"RowMap":           packedRule(document{reflected: true}, msgpack.DecodeAnyWidth),
		"RowScalar":        readRowScalar,
		"CatalogueLeaf":    readCatalogueLeaf,
		"QueryValue":       readQueryValue,
		"QueryResultValue": readAnything,
		"TableRef":         readTableRef,
		"FieldTarget":      readFieldTarget,
		"RecordIdText":     readRecordID,
		"InsertedRecord":   readInsertedRecord,
		"ReplyFault":       readReplyFault,
	}
}

// document says what a document value may hold in its place, beside plain values.
type document struct {
	computed, reflected bool
}

func documentRule(form document) rule {
	return func(w walker, value any, depth int) (any, error) {
		return value, w.document(form, value, depth, 0)
	}
}

// packedRule reads a BIN that holds a document map: a row as it is stored, or one that
// is not encoded yet.
func packedRule(form document, decode func([]byte) (any, error)) rule {
	return func(w walker, value any, depth int) (any, error) {
		var row any
		switch packed := value.(type) {
		case []byte:
			var err error
			if row, err = decode(packed); err != nil {
				return nil, refuse("the row cannot be read: %v", err)
			}
		case msgpack.Packed:
			row = packed.Value
		default:
			return nil, refuse("expected a row packed as bytes, found %s", kindOf(value))
		}
		if _, ok := row.(msgpack.Map); !ok {
			return nil, refuse("a row is a map of fields, not %s", kindOf(row))
		}
		if w.passed != nil {
			// Whoever asked for the reply goes on with the row and does not decode it again.
			value = msgpack.Packed{Value: row}
		}
		return value, w.document(form, row, depth, 0)
	}
}

// document reads a document value; nested counts its own arrays and maps.
func (w walker) document(form document, value any, depth, nested int) error {
	if nested > maxDocument {
		return beyond("a document is nested deeper than %d", maxDocument)
	}
	switch value := value.(type) {
	case nil, bool, uint64, int64, float32, float64, string, []byte:
		return nil
	case []any:
		for i, item := range value {
			if err := w.document(form, item, depth, nested+1); err != nil {
				return inItem(err, i)
			}
		}
		return nil
	case msgpack.Map:
		seen := make(map[uint64]struct{}, len(value))
		for _, entry := range value {
			field, err := fieldKey(entry.Key)
			if err != nil {
				return err
			}
			if _, twice := seen[field]; twice {
				return refuse("field %d is given twice", field)
			}
			seen[field] = struct{}{}
			if err := w.document(form, entry.Value, depth, nested+1); err != nil {
				return inMember(err, strconv.FormatUint(field, 10))
			}
		}
		return nil
	case msgpack.Ext:
		if value.Type == extComputed && form.computed {
			operand, err := msgpack.Decode(value.Data)
			if err != nil {
				return refuse("the operand cannot be read: %v", err)
			}
			return w.computed(operand, depth)
		}
		if value.Type == extReflected && form.reflected {
			return reflected(value.Data)
		}
	case msgpack.PackedExt:
		if value.Type == extComputed && form.computed {
			return w.computed(value.Value, depth)
		}
	}
	return refuse("%s has no place in this document", kindOf(value))
}

// fieldKey reads the key of a document map.
func fieldKey(key any) (uint64, error) {
	data, ok := key.([]byte)
	if !ok {
		return 0, refuse("the key of a document is a field id in bytes, not %s", kindOf(key))
	}
	field, ok := ids.ParseFieldKey(data)
	if !ok {
		return 0, refuse("the key %x is no field id", data)
	}
	return field, nil
}

// computed reads the operand inside of an extension. Its nesting is counted anew.
func (w walker) computed(operand any, depth int) error {
	w = walker{codec: w.codec}
	if _, err := w.named(w.num.operand, operand, depth+1); err != nil {
		return err
	}
	if !w.num.isComputed(operand) || !w.num.isOperand(operand, false) {
		return refuse("this operand has no place in a document")
	}
	return nil
}

// isComputed: a plain value does not need the extension.
func (num *numbers) isComputed(operand any) bool {
	number, _ := variantOf(operand)
	switch number {
	case num.queryRef, num.call, num.expression, num.condition, num.parameter, num.reactive:
		return true
	}
	return false
}

// isOperand: outside of the arguments of a function an operand of a document cannot name
// a field of the row, because there is none.
func (num *numbers) isOperand(operand any, argument bool) bool {
	number, payload := variantOf(operand)
	switch number {
	case num.fieldRef:
		return argument
	case num.array:
		return num.areOperands(payload, false)
	case num.call:
		name, call := variantOf(memberOf(payload, num.callFn))
		return name != num.callComplex || num.areOperands(memberOf(call, num.callArgs), true)
	case num.expression:
		return num.areOperands(memberOf(memberOf(payload, num.expressionBody), num.expressionArgs), false)
	case num.condition:
		branches := memberOf(payload, num.conditionBody)
		return num.isOperand(memberOf(branches, num.conditionThen), false) &&
			num.isOperand(memberOf(branches, num.conditionElse), false)
	}
	return true
}

func (num *numbers) areOperands(list any, argument bool) bool {
	items, _ := list.([]any)
	for _, item := range items {
		if !num.isOperand(item, argument) {
			return false
		}
	}
	return true
}

// reflected reads [repository slot, field id].
func reflected(data []byte) error {
	key, err := msgpack.Decode(data)
	if err != nil {
		return refuse("the field of another repository cannot be read: %v", err)
	}
	if pair, ok := key.([]any); ok && len(pair) == 2 {
		_, isSlot := pair[0].(uint64)
		if field, isField := pair[1].(uint64); isSlot && isField && field > 0 {
			return nil
		}
	}
	return refuse("the field of another repository is its slot and its id")
}

func readRowScalar(w walker, value any, depth int) (any, error) {
	if _, ok := value.(msgpack.Map); ok {
		return nil, refuse("the value of this row is not a map")
	}
	return value, w.document(document{reflected: true}, value, depth, 0)
}

// readCatalogueLeaf reads a plain value of the catalogue, or a list of them.
func readCatalogueLeaf(w walker, value any, depth int) (any, error) {
	if depth > maxDepth+1 {
		return nil, beyond("nested deeper than %d levels", maxDepth)
	}
	switch value := value.(type) {
	case nil, bool, float64, string:
		return value, nil
	case uint64, int64:
		if isInt64(value) {
			return value, nil
		}
	case []any:
		for i, item := range value {
			if _, err := readCatalogueLeaf(w, item, depth+1); err != nil {
				return nil, inItem(err, i)
			}
		}
		return value, nil
	}
	return nil, refuse("%s is no value of the catalogue", kindOf(value))
}

// readQueryValue reads a value without a type of its own: a map has names or field ids.
func readQueryValue(w walker, value any, depth int) (any, error) {
	if depth > maxDepth+1 {
		return nil, beyond("nested deeper than %d levels", maxDepth)
	}
	switch value := value.(type) {
	case []any:
		for i, item := range value {
			if _, err := readQueryValue(w, item, depth+1); err != nil {
				return nil, inItem(err, i)
			}
		}
	case msgpack.Map:
		seen := make(map[string]struct{}, len(value))
		names := 0
		for _, entry := range value {
			key, isName := entry.Key.(string)
			if isName {
				names++
			} else {
				field, err := fieldKey(entry.Key)
				if err != nil {
					return nil, err
				}
				key = strconv.FormatUint(field, 10)
			}
			if _, twice := seen[key]; twice {
				return nil, refuse("the key %q is given twice", clip(key))
			}
			seen[key] = struct{}{}
			if _, err := readQueryValue(w, entry.Value, depth+1); err != nil {
				return nil, inMember(err, clip(key))
			}
		}
		if names != 0 && names != len(value) {
			return nil, refuse("a map has names or field ids as its keys, not both")
		}
	case msgpack.Ext:
		return nil, refuse("an extension has no place here")
	}
	return value, nil
}

// readAnything reads the result of an operation: what it holds depends on the operation,
// so only the keys of maps are checked. Whoever knows the operation asks ReadTree.
func readAnything(w walker, value any, depth int) (any, error) {
	if depth > maxDepth+1 {
		return nil, beyond("nested deeper than %d levels", maxDepth)
	}
	switch value := value.(type) {
	case []any:
		for i, item := range value {
			if _, err := readAnything(w, item, depth+1); err != nil {
				return nil, inItem(err, i)
			}
		}
	case msgpack.Map:
		for _, entry := range value {
			switch entry.Key.(type) {
			case uint64, string, []byte:
			default:
				return nil, refuse("%s is no key", kindOf(entry.Key))
			}
			if _, err := readAnything(w, entry.Value, depth+1); err != nil {
				return nil, err
			}
		}
	}
	return value, nil
}

// readTableRef reads the name of a table, or [repository, table].
func readTableRef(_ walker, value any, _ int) (any, error) {
	switch value := value.(type) {
	case string:
		return value, nil
	case []any:
		if len(value) == 2 {
			_, repo := value[0].(string)
			if _, table := value[1].(string); repo && table {
				return value, nil
			}
		}
	}
	return nil, refuse("expected a table or a pair of repository and table, found %s", kindOf(value))
}

// readFieldTarget reads a path of field ids, an output slot or the record id.
func readFieldTarget(w walker, value any, depth int) (any, error) {
	switch value := value.(type) {
	case []any:
		return w.named(w.num.path, value, depth)
	case msgpack.Map:
		if len(value) != 1 {
			break
		}
		switch number, payload := variantOf(value); number {
		case w.num.outputTarget:
			if _, ok := payload.(uint64); ok {
				return value, nil
			}
			return nil, refuse("an output is the number of its slot, not %s", kindOf(payload))
		case w.num.identityTarget:
			if payload == nil {
				return value, nil
			}
		}
	}
	return nil, refuse("expected a field path, an output or the record id, found %s", kindOf(value))
}

func readRecordID(_ walker, value any, _ int) (any, error) {
	if text, ok := value.(string); ok {
		if _, ok := ids.ParseRecord(text); ok {
			return value, nil
		}
	}
	return nil, refuse("expected a record id as base58 text, found %s", kindOf(value))
}

func readInsertedRecord(walker, any, int) (any, error) {
	return nil, refuse("this form of a row is never sent")
}

// noVariant is the number of a value that is no variant.
const noVariant = math.MaxUint64

// variantOf gives the number and the payload of a value of an enum.
func variantOf(value any) (number uint64, payload any) {
	switch value := value.(type) {
	case uint64:
		return value, nil
	case msgpack.Map:
		if len(value) == 1 {
			if number, ok := value[0].Key.(uint64); ok {
				return number, value[0].Value
			}
		}
	}
	return noVariant, nil
}

// lookup finds a member of a numeric map.
func lookup(value any, number uint64) (member any, found bool) {
	entries, _ := value.(msgpack.Map)
	for _, entry := range entries {
		if key, ok := entry.Key.(uint64); ok && key == number {
			return entry.Value, true
		}
	}
	return nil, false
}

func memberOf(value any, number uint64) any {
	member, _ := lookup(value, number)
	return member
}

// numbers are the numbers that the code of this package needs, by their names.
type numbers struct {
	// operand and path are the types that rules read inside of a value, the others
	// those whose nesting is counted.
	operand, path, filter, selectExpr, operation *schema.Type

	// query are the members of a ReadQuery, see checkReadQuery.
	query queryNumbers
	// returnOnly, bindings and touched are lists that the server bounds.
	returnOnly, bindings, touched uint64

	outputTarget, identityTarget uint64

	// Variants of FilterValue and the members that hold operands.
	fieldRef, array, queryRef, call, expression, condition, parameter, reactive uint64
	literalKey, navigation                                                      uint64
	callFn, callName, callArgs, callComplex                                     uint64
	expressionBody, expressionArgs                                              uint64
	conditionBody, conditionThen, conditionElse                                 uint64

	scopes, conflictTarget, selectItems, groupFields, groupOutputs uint64
	// aliases is the member of each kind of a selected item that numbers it.
	aliases map[uint64]uint64

	tokenizer, metric, quantization uint64

	txStatus, txReason, txCommitVersion, txVisibility uint64
	committed, aborted                                uint64
	pending, visibleThrough, blockingVersion          uint64

	subscribed, unsubscribed, grantSub, grantError uint64
	pushKind, pushData, pushGap                    uint64
	event, gap                                     uint64
	recordOp, recordValue, deleted                 uint64

	fault      faultNumbers
	listTarget uint64
	indexes    uint64
}

func readNumbers(find *schema.Finder) numbers {
	const operand = "FilterValue"
	num := numbers{
		operand:    find.Type(operand),
		path:       find.Type("IdPath"),
		filter:     find.Type("Filter"),
		selectExpr: find.Type("SelectExpr"),
		operation:  find.Type("BatchOp"),

		query:      readQueryNumbers(find),
		returnOnly: find.Member("BatchRequest", "return_only"),
		bindings:   find.Member("SubBatchOp", "bind"),
		touched:    find.Member("InternerTouchOp", "names"),

		outputTarget:   find.Variant("FieldTarget", "output"),
		identityTarget: find.Variant("FieldTarget", "record_identity"),

		fieldRef:   find.Variant(operand, "FieldRef"),
		array:      find.Variant(operand, "Array"),
		queryRef:   find.Variant(operand, "QueryRef"),
		call:       find.Variant(operand, "FnCall"),
		expression: find.Variant(operand, "Expr"),
		condition:  find.Variant(operand, "Cond"),
		parameter:  find.Variant(operand, "Param"),
		reactive:   find.Variant(operand, "Reactive"),
		literalKey: find.Variant(operand, "LiteralKey"),
		navigation: find.Variant(operand, "Navigation"),

		callFn:         find.VariantMember(operand, "FnCall", "$fn"),
		callComplex:    find.Variant("FnCall", "Complex"),
		callName:       find.VariantMember("FnCall", "Complex", "name"),
		callArgs:       find.VariantMember("FnCall", "Complex", "args"),
		expressionBody: find.VariantMember(operand, "Expr", "$expr"),
		expressionArgs: find.Member("FilterExpr", "args"),
		conditionBody:  find.VariantMember(operand, "Cond", "$cond"),
		conditionThen:  find.Member("Cond", "then"),
		conditionElse:  find.Member("Cond", "else"),

		scopes:         find.Member("BatchRequest", "scopes"),
		conflictTarget: find.Member("InsertConflict", "target"),
		selectItems:    find.Member("Select", "items"),
		groupFields:    find.Member("GroupBy", "fields"),
		groupOutputs:   find.Member("GroupBy", "output_slots"),
		aliases:        map[uint64]uint64{},

		tokenizer:    find.Member("CreateIndexOp", "fts_tokenizer"),
		metric:       find.Member("CreateIndexOp", "vector_metric"),
		quantization: find.Member("CreateIndexOp", "vector_quantization"),

		txStatus:        find.Member("TransactionInfo", "status"),
		txReason:        find.Member("TransactionInfo", "reason"),
		txCommitVersion: find.Member("TransactionInfo", "commit_version"),
		txVisibility:    find.Member("TransactionInfo", "visibility"),
		committed:       find.Variant("TransactionStatus", "Committed"),
		aborted:         find.Variant("TransactionStatus", "Aborted"),
		pending:         find.Variant("VisibilityState", "pending"),
		visibleThrough:  find.VariantMember("VisibilityState", "pending", "visible_through"),
		blockingVersion: find.VariantMember("VisibilityState", "pending", "blocking_version"),

		subscribed:   find.Member("SubscribeGrant", "subscription_grant"),
		unsubscribed: find.Member("UnsubscribeGrant", "unsubscribe_grant"),
		grantSub:     find.Member("SubscribeGrant", "sub"),
		grantError:   find.Member("SubscribeGrant", "error"),
		pushKind:     find.Member("SubscriptionPush", "kind"),
		pushData:     find.Member("SubscriptionPush", "data"),
		pushGap:      find.Member("SubscriptionPush", "gap_at"),
		event:        find.Variant("PushKind", "Event"),
		gap:          find.Variant("PushKind", "Gap"),
		recordOp:     find.Member("SubscriptionRecord", "op"),
		recordValue:  find.Member("SubscriptionRecord", "value"),
		deleted:      find.Variant("SubscriptionDataOp", "Delete"),

		listTarget: find.Member("ListIndexesReceipt", "target"),
		indexes:    find.Variant("ListOp", "indexes"),
	}
	for _, item := range []string{"field", "aggregate", "count_all", "aggregate_fn", "function", "expr"} {
		num.aliases[find.Variant("SelectItem", item)] = find.VariantMember("SelectItem", item, "alias")
	}
	num.fault = readFaultNumbers(find)
	return num
}
