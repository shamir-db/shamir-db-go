package naming

import (
	"fmt"
	"slices"
	"strings"
	"sync"
	"unicode"

	"github.com/shamir-db/shamir-db-go/internal/msgpack"
	"github.com/shamir-db/shamir-db-go/internal/named/tree"
	"github.com/shamir-db/shamir-db-go/internal/schema"
)

// valueFunc names a type that the named form writes in its own way.
type valueFunc func(w *walk, v any, at *tree.Place, in scope) (any, error)

// absence says how the members of a struct tell that they have no value.
type absence uint8

const (
	// asNull: as nil, whether the wire leaves them out or has nil.
	asNull absence = iota
	// leftOut: they are left out.
	leftOut
	// asSent: left out where the wire leaves them out, nil where it has nil.
	asSent
)

// Structs whose empty members the named form leaves out, and those whose members are
// passed on as they came: `Absence` of the crate. A member that the wire may lack and that
// has no value to be left out for is passed on as it came, whatever its struct is.
var (
	structsLeftOut = strings.Fields("ActivityPage ActivityRow BatchResponse DurabilityOverride ExplainPlan " +
		"FieldRuleDto FnCall PaginationInfo QueryResult SchemaMutationReceipt TransactionInfo")
	structsAsSent = strings.Fields("BufferConfigDto CatalogueDestination CatalogueIdentity CatalogueReceipt " +
		"ChangesSinceRecordChange Retention SeedCatalogueLiveStatus SubscribeGrant")
	// structsAsNull have such members and give nil all the same.
	structsAsNull = strings.Fields("ChangesSinceResponse")
)

// special says what the named form does with one member of a type.
type special struct {
	// name takes the place of the one in the tables.
	name string
	// unsaid: the caller does not get it.
	unsaid bool
	// table: it is the table of the reply, which stands under the name of the operation
	// where that is one of tableOperations, and may be left to the request.
	table bool
	// label: of the fault only the code stands here.
	label bool
}

var specials = map[string]map[string]special{
	"SubscribeGrant":        {"subscription_grant": {unsaid: true}, "sources_count": {name: "sourcesCount"}},
	"UnsubscribeGrant":      {"unsubscribe_grant": {name: "unsubscribeGrant"}, "sub_id": {name: "subId"}},
	"BufferConfigReceipt":   {"op_kind": {unsaid: true}, "table": {table: true}},
	"ListIndexesReceipt":    {"target": {unsaid: true}},
	"SchemaGetReceipt":      {"table": {table: true}},
	"SchemaMutationReceipt": {"table": {table: true}},
	"DescribeTableReceipt":  {"table": {table: true}},
	"ChmodAckReceipt":       {"resource": {name: "chmod"}},
	"ChownAckReceipt":       {"resource": {name: "chown"}},
	"ChgrpAckReceipt":       {"resource": {name: "chgrp"}},
	"TransactionInfo":       {"reason": {label: true}, "error": {label: true}},
}

// tableOperations have a reply that names its table after them.
var tableOperations = strings.Fields("describe_table get_table_schema set_table_schema add_schema_rule " +
	"remove_schema_rule set_buffer_config alter_buffer_config")

// tags are the members that name a variant where the tables have none or another one.
var tags = map[string]string{"ReplResponse": "variant", "SeedStatusRow": "rowKind", "DescribeFunctionState": "kind"}

// inWords are the enums whose variants the tables name in the way of Rust, and the named
// form in words: `ReviewDeclaredDependencies` is `review_declared_dependencies`.
var inWords = strings.Fields("TransactionStatus SchemaMigrationRecoveryAdvice SeedStatusRow")

// ownFunctions are called from the walk they belong to, so they are bound when it loads.
func ownFunctions() map[string]valueFunc {
	return map[string]valueFunc{
		"RequestId":                (*walk).callerID,
		"OpSlot":                   (*walk).alias,
		"QueryResultValue":         (*walk).resultValue,
		"QueryRecord":              (*walk).record,
		"WireFault":                (*walk).faultValue,
		"WireFaultCode":            (*walk).plain,
		"TransactionInfo":          (*walk).transaction,
		"SubscriptionResultValue":  (*walk).grant,
		"ChangesSinceRecordChange": (*walk).recordChange,
		"IdPath":                   (*walk).path,
		"FieldName":                (*walk).fieldName,
		"FieldTarget":              (*walk).fieldTarget,
		"LiteralDVal":              (*walk).document,
		"RowDVal":                  (*walk).document,
		"DVal":                     (*walk).document,
		"FilterValue":              (*walk).operand,
		"CatalogueLeaf":            (*walk).plain,
		"RecordIdText":             (*walk).plain,
	}
}

// tables are those of package schema with what the named form adds to them.
type tables struct {
	// own, absences, special, tag and words are found by schema.Type.Index.
	own      []valueFunc
	absences []absence
	special  []map[string]special
	tag      []string
	words    []bool

	root, recordType, transactionType, change, grants, operands *schema.Type
	// events are the data of the pushes of a subscription.
	events     *schema.Type
	resultType *schema.Ref
	num        numbers
}

// numbers are those that the code needs, by their names in the tables.
type numbers struct {
	timeoutFault, replError, replCode, committedInfo uint64
	batchResponse, responseInfo                      uint64
	txStatus, txReason, txError, txAbortCode         uint64
	txCommitted, txAborted                           uint64
	faultCode, walUnknown, aborted                   uint64
	full, projection, result                         uint64
	rowValue, rowID                                  uint64
	subscribed, grantSub, grantError                 uint64
	changeKey, changeValue                           uint64
	batch, delivered, notDelivered, whyNot, deleted  uint64
	identityTarget, receiptIncarnation               uint64
	receiptMark, receiptNames                        uint64
	cursorClosed, closedID                           uint64
	cursorPage, pageCursor, pageMore                 uint64
}

var load = sync.OnceValues(func() (*tables, error) {
	all, err := schema.Load()
	if err != nil {
		return nil, err
	}
	find := schema.NewFinder(all)
	count := len(all.All())
	t := &tables{
		own: make([]valueFunc, count), absences: make([]absence, count), special: make([]map[string]special, count),
		tag: make([]string, count), words: make([]bool, count),

		root: find.Type("DbResponse"), recordType: find.Type("QueryRecord"), transactionType: find.Type("TransactionInfo"),
		change: find.Type("ChangesSinceRecordChange"), grants: find.Type("SubscriptionResultValue"),
		operands: find.Type("FilterValue"), events: find.Type("SubscriptionData"),
		num: numbers{
			timeoutFault:  find.VariantMember("DbResponse", "as_of_visibility_timeout", "fault"),
			replError:     find.Variant("ReplResponse", "error"),
			replCode:      find.VariantMember("ReplResponse", "error", "fault_code"),
			committedInfo: find.VariantMember("DbResponse", "tx_committed", "transaction"),
			batchResponse: find.VariantMember("DbResponse", "batch", "response"),
			responseInfo:  find.Member("BatchResponse", "transaction"),

			txStatus:    find.Member("TransactionInfo", "status"),
			txReason:    find.Member("TransactionInfo", "reason"),
			txError:     find.Member("TransactionInfo", "error"),
			txAbortCode: find.Member("TransactionInfo", "abort_code"),
			txCommitted: find.Variant("TransactionStatus", "Committed"),
			txAborted:   find.Variant("TransactionStatus", "Aborted"),

			faultCode:  find.Member("WireFault", "code"),
			walUnknown: find.Variant("WireFaultCode", "WalOutcomeUnknown"),
			aborted:    find.Variant("WireFaultCode", "TransactionAborted"),

			full:       find.Variant("QueryRecord", "full"),
			projection: find.Variant("QueryRecord", "projection"),
			result:     find.Variant("QueryRecord", "result"),
			rowValue:   find.VariantMember("QueryRecord", "full", "value"),
			rowID:      find.VariantMember("QueryRecord", "full", "id"),

			subscribed:  find.Variant("SubscriptionResultValue", "Subscribe"),
			grantSub:    find.Member("SubscribeGrant", "sub"),
			grantError:  find.Member("SubscribeGrant", "error"),
			changeKey:   find.Member("ChangesSinceRecordChange", "key"),
			changeValue: find.Member("ChangesSinceRecordChange", "value"),

			batch:        find.Variant("DbResponse", "batch"),
			delivered:    find.Variant("SubscriptionData", "ReactiveSuccess"),
			notDelivered: find.Variant("SubscriptionData", "ReactiveError"),
			whyNot:       find.Member("ReactiveError", "error"),
			deleted:      find.Variant("SubscriptionDataOp", "Delete"),

			identityTarget:     find.Variant("FieldTarget", "record_identity"),
			receiptIncarnation: find.VariantMember("DictionaryReceipt", "dump", "incarnation"),
			receiptMark:        find.VariantMember("DictionaryReceipt", "dump", "watermark"),
			receiptNames:       find.VariantMember("DictionaryReceipt", "dump", "entries"),

			cursorClosed: find.Variant("DbResponse", "cursor_closed"),
			closedID:     find.VariantMember("DbResponse", "cursor_closed", "cursor_id"),
			cursorPage:   find.Variant("DbResponse", "cursor_page"),
			pageCursor:   find.VariantMember("DbResponse", "cursor_page", "cursor_id"),
			pageMore:     find.VariantMember("DbResponse", "cursor_page", "has_more"),
		},
	}
	for name, own := range ownFunctions() {
		t.own[find.Type(name).Index] = own
	}
	for name, members := range specials {
		typ := find.Type(name)
		for member := range members {
			find.Member(name, member)
		}
		t.special[typ.Index] = members
	}
	for name, tag := range tags {
		t.tag[find.Type(name).Index] = tag
	}
	for _, name := range inWords {
		t.words[find.Type(name).Index] = true
	}
	for how, names := range map[absence][]string{leftOut: structsLeftOut, asSent: structsAsSent} {
		for _, name := range names {
			t.absences[find.Type(name).Index] = how
		}
	}
	for _, name := range structsAsNull {
		find.Type(name)
	}
	if err := find.Err(); err != nil {
		return nil, fmt.Errorf("naming: %w", err)
	}
	if t.resultType, err = all.Ref("QueryResult"); err != nil {
		return nil, fmt.Errorf("naming: %w", err)
	}
	for _, typ := range all.All() {
		if t.tag[typ.Index] == "" {
			t.tag[typ.Index] = typ.Form.Tag
		}
	}
	return t, nil
})

// absenceOf says how a member without a value is told.
func (t *tables) absenceOf(owner *schema.Type, member *schema.Member) absence {
	how := t.absences[owner.Index]
	if how == asNull && member.Type.Op == schema.OpOption && member.Default != nil && member.AlwaysWritten() &&
		!slices.Contains(structsAsNull, owner.Name) {
		return asSent
	}
	return how
}

// nameOf is the name of a variant in the named form.
func (t *tables) nameOf(typ *schema.Type, variant *schema.Variant) string {
	if !t.words[typ.Index] {
		return variant.Name
	}
	var words strings.Builder
	for i, char := range variant.Name {
		if unicode.IsUpper(char) && i > 0 {
			words.WriteByte('_')
		}
		words.WriteRune(unicode.ToLower(char))
	}
	return words.String()
}

// Members of the enums with the forms `pair` and `inline`, see package schema.
const (
	memberKind    = 0
	memberPayload = 1
)

const noVariant = 1<<64 - 1

// variantOf gives the number and the payload of a value of an enum.
func variantOf(v any) (number uint64, payload any) {
	switch v := v.(type) {
	case uint64:
		return v, nil
	case msgpack.Map:
		if len(v) == 1 {
			if number, ok := v[0].Key.(uint64); ok {
				return number, v[0].Value
			}
		}
	}
	return noVariant, nil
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
