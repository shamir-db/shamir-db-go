package lower

import (
	"errors"
	"sync"

	"github.com/shamir-db/shamir-db-go/internal/msgpack"
	"github.com/shamir-db/shamir-db-go/internal/named/tree"
	"github.com/shamir-db/shamir-db-go/internal/schema"
)

// plan is what every walk needs of the tables: the types that have a function of their
// own, and the numbers that these functions write.
type plan struct {
	// values and records are found by schema.Type.Index.
	values  []valueFunc
	records []recordFunc

	root, body, queryEntry, operations                          *schema.Type
	numberType, selectedType, filters, filterExpr, cond, events *schema.Type
	expressionType                                              *schema.Type
	complexCall                                                 *schema.Variant
	// batchID is the type of the id of a batch.
	batchID *schema.Ref
	num     numbers
}

// valueFunc lowers a type that a named request writes in its own way.
type valueFunc func(w *walk, node any, at *tree.Place, in scope) (any, error)

// recordFunc lowers a struct whose members depend on each other.
type recordFunc func(w *walk, members []*schema.Member, m tree.Members, at *tree.Place, in scope) (msgpack.Map, error)

func valueFuncs() map[string]valueFunc {
	return map[string]valueFunc{
		"TableRef":        (*walk).tableRef,
		"FieldTarget":     (*walk).fieldTarget,
		"IdPath":          (*walk).idPath,
		"FieldName":       (*walk).fieldName,
		"ReturningField":  (*walk).returningField,
		"AggregateField":  (*walk).aggregateField,
		"Filter":          (*walk).filter,
		"FilterValue":     (*walk).filterValue,
		"LiteralDVal":     (*walk).literalData,
		"WriteDVal":       (*walk).writtenData,
		"InsertRow":       (*walk).insertedRow,
		"RequestId":       (*walk).requestID,
		"Queries":         (*walk).queries,
		"OpAlias":         (*walk).aliasSlot,
		"RecordIdText":    (*walk).recordID,
		"NumDto":          (*walk).number,
		"SelectExprValue": (*walk).selectedValue,
		"SelectExpr":      (*walk).selectExpr,
	}
}

func recordFuncs() map[string]recordFunc {
	return map[string]recordFunc{
		"BatchRequest":       (*walk).batch,
		"SubBatchOp":         (*walk).subBatch,
		"ForEachOp":          (*walk).forEach,
		"SubscribeOp":        (*walk).subscribe,
		"SubscriptionSource": (*walk).source,
		"CallOp":             (*walk).call,
		"ReadQuery":          (*walk).readQuery,
	}
}

var load = sync.OnceValues(func() (*plan, error) {
	tables, err := schema.Load()
	if err != nil {
		return nil, err
	}
	return newPlan(tables)
})

// newPlan binds the functions to the types. A function for a type that the tables do not
// have is an error, and so is a number that is missing.
func newPlan(tables *schema.Tables) (*plan, error) {
	find := schema.NewFinder(tables)
	p := &plan{
		values:  make([]valueFunc, len(tables.All())),
		records: make([]recordFunc, len(tables.All())),

		root:       find.Type("DbRequest"),
		body:       find.Type("BatchRequest"),
		queryEntry: find.Type("QueryEntry"),
		operations: find.Type("BatchOp"),
		filters:    find.Type("Filter"),
		filterExpr: find.Type("FilterExpr"),
		cond:       find.Type("Cond"),
		events:     find.Type("ReactiveEventField"),

		numberType:     find.Type("NumDto"),
		selectedType:   find.Type("SelectExprValue"),
		expressionType: find.Type("SelectExpr"),

		complexCall: find.Type("FnCall").Variant("Complex"),
		num:         readNumbers(find),
	}
	id := find.Type("RequestId").Members.All()
	values, records := valueFuncs(), recordFuncs()
	for name := range values {
		find.Type(name)
	}
	for name := range records {
		find.Type(name)
	}
	if err := find.Err(); err != nil {
		return nil, err
	}
	if p.complexCall == nil || len(id) != 1 {
		return nil, errors.New("lower: a call or the id of a batch has another form in the tables")
	}
	p.batchID = id[0].Type
	for name, own := range values {
		p.values[find.Type(name).Index] = own
	}
	for name, own := range records {
		p.records[find.Type(name).Index] = own
	}
	return p, nil
}

// numbers are those that the functions write, by the names in the tables.
type numbers struct {
	entryOp uint64

	subBatch, subBatchBind           uint64
	forEachOver, forEachRow, forEach uint64

	targetOutput, targetIdentity uint64
	aggregateAll, aggregateField uint64

	// Variants of FilterValue and the one member of those that have it.
	null, boolean, integer, float, text, binary, array, queryRef uint64
	fieldRef, fieldRefPath                                       uint64
	call, callFn, callSimple                                     uint64
	expression, expressionBody                                   uint64
	condition, conditionBody                                     uint64
	parameter, parameterSlot                                     uint64
	reactive, reactiveField                                      uint64

	refOp, refSteps                          uint64
	stepField, stepIndex, stepAll, stepCount uint64
	stepColumn, stepIdentity, stepResult     uint64
}

func readNumbers(find *schema.Finder) numbers {
	const operand, step = "FilterValue", "NavStep"
	return numbers{
		entryOp: find.Member("QueryEntry", "op"),

		subBatch:     find.Member("SubBatchOp", "batch"),
		subBatchBind: find.Member("SubBatchOp", "bind"),
		forEachOver:  find.Member("ForEachOp", "over"),
		forEachRow:   find.Member("ForEachOp", "bind_row"),
		forEach:      find.Member("ForEachOp", "for_each"),

		targetOutput:   find.Variant("FieldTarget", "output"),
		targetIdentity: find.Variant("FieldTarget", "record_identity"),
		aggregateAll:   find.Variant("AggregateField", "All"),
		aggregateField: find.Variant("AggregateField", "Field"),

		null:           find.Variant(operand, "Null"),
		boolean:        find.Variant(operand, "Bool"),
		integer:        find.Variant(operand, "Int"),
		float:          find.Variant(operand, "Float"),
		text:           find.Variant(operand, "String"),
		binary:         find.Variant(operand, "Binary"),
		array:          find.Variant(operand, "Array"),
		queryRef:       find.Variant(operand, "QueryRef"),
		fieldRef:       find.Variant(operand, "FieldRef"),
		fieldRefPath:   find.VariantMember(operand, "FieldRef", "$ref"),
		call:           find.Variant(operand, "FnCall"),
		callFn:         find.VariantMember(operand, "FnCall", "$fn"),
		callSimple:     find.Variant("FnCall", "Simple"),
		expression:     find.Variant(operand, "Expr"),
		expressionBody: find.VariantMember(operand, "Expr", "$expr"),
		condition:      find.Variant(operand, "Cond"),
		conditionBody:  find.VariantMember(operand, "Cond", "$cond"),
		parameter:      find.Variant(operand, "Param"),
		parameterSlot:  find.VariantMember(operand, "Param", "$param"),
		reactive:       find.Variant(operand, "Reactive"),
		reactiveField:  find.VariantMember(operand, "Reactive", "field"),

		refOp:        find.Member("RefStep", "op"),
		refSteps:     find.Member("RefStep", "steps"),
		stepField:    find.Variant(step, "Field"),
		stepIndex:    find.Variant(step, "Index"),
		stepAll:      find.Variant(step, "All"),
		stepCount:    find.Variant(step, "Count"),
		stepColumn:   find.Variant(step, "ProjectedColumn"),
		stepIdentity: find.Variant(step, "Identity"),
		stepResult:   find.Variant(step, "NestedResult"),
	}
}
