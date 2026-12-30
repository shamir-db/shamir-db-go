package readwire

import (
	"fmt"
	"strings"

	"github.com/shamir-db/shamir-db-go/internal/msgpack"
)

// Handles reports whether name belongs to the read wire family implemented here.
func Handles(name string) bool {
	switch name {
	case "Filter", "FilterValue", "FnCall", "ReadQuery", "QueryRecord",
		"QueryResult", "QueryResultValue", "Select", "SelectItem", "SelectExpr",
		"SelectExprValue", "GroupBy", "AggregateField", "AggFunc", "OrderBy",
		"OrderByItem", "OrderDirection", "NullsOrder", "At", "Temporal",
		"Pagination", "QueryStats", "ExplainPlan", "PlanType", "CorruptRecordRef",
		"QueryValue", "DVal", "FieldId", "RecordId", "OutputSlot", "BindingSlot", "OpSlot", "TableRef", "PaginationInfo", "TransactionInfo", "DdlOpState", "TypedReplyDto", "SelectExprOp", "FilterExprOp", "ValueCompareOp":
		return true
	default:
		return false
	}
}

// Validate checks a decoded MessagePack tree against the numeric Rust read codec.
// External types (including QueryValue, DVal, FieldId, and RecordId) are handed
// to nested; the callback is never bypassed for an external type encountered.
func Validate(name string, input any, nested func(string, any) error) error {
	if !Handles(name) {
		return fmt.Errorf("readwire: unsupported type %q", name)
	}
	return validate(name, input, nested, 0)
}

const maxDepth = 256

func validate(name string, input any, nested Nested, depth int) error {
	if depth > maxDepth {
		return fmt.Errorf("readwire: nesting limit exceeded")
	}
	fv := func(v any) error { return filterValue(v, nested, depth+1) }
	switch name {
	case "QueryValue", "DVal", "FieldId", "RecordId", "OutputSlot", "BindingSlot", "OpSlot", "TableRef", "TransactionInfo", "DdlOpState", "TypedReplyDto":
		return external(nested, name, input)
	case "Filter":
		return filterTree(input, nested, depth+1)
	case "FilterValue":
		return fv(input)
	case "FnCall":
		return fnCall(input, nested, depth+1)
	case "SelectExpr":
		return selectExpr(input, nested, depth+1)
	case "SelectExprValue":
		return selectExprValue(input)
	case "AggregateField":
		return aggregateField(input, nested)
	case "AggFunc":
		return numericRange(name, input, 4)
	case "SelectItem":
		return selectItem(input, nested, depth+1)
	case "Select":
		return selectValue(input, nested, depth+1)
	case "GroupBy":
		return groupBy(input, nested, depth+1)
	case "OrderBy":
		return orderBy(input, nested, depth+1)
	case "FilterExprOp":
		return numericRange(name, input, 19)
	case "ValueCompareOp":
		return numericRange(name, input, 5)
	case "At":
		return enum(name, input, map[uint64]func(any) error{
			0: func(v any) error { return unsigned("At.Version", v) },
			1: func(v any) error { return unsigned("At.Timestamp", v) },
		})
	case "Temporal":
		return temporal(input, nested, depth+1)
	case "Pagination":
		return pagination(input, nested, depth+1)
	case "ReadQuery":
		return readQuery(input, nested, depth+1)
	case "QueryRecord":
		return queryRecord(input, nested, depth+1)
	case "QueryResultValue":
		return queryResultValue(input, nested, depth+1)
	case "QueryResult":
		return queryResult(input, nested, depth+1)
	case "QueryStats":
		return queryStats(input, nested)
	case "PaginationInfo":
		return paginationInfo(input)
	case "ExplainPlan":
		return explainPlan(input, nested)
	case "PlanType":
		return numericRange(name, input, 8)
	case "CorruptRecordRef":
		return corruptRecord(input, nested)
	default:
		return fmt.Errorf("readwire: unsupported type %q", name)
	}
}

func validateWithDepth(fn func(any) error, v any, depth int) error {
	_ = depth
	return fn(v)
}

func nestedUnsigned(nested Nested, kind string, value any) error {
	if err := unsigned(kind, value); err != nil {
		return err
	}
	return external(nested, kind, value)
}

func fieldTarget(input any, nested Nested) error {
	if path, ok := input.([]any); ok {
		if len(path) == 0 {
			return fmt.Errorf("readwire: IdPath must not be empty")
		}
		for i, part := range path {
			if err := nestedUnsigned(nested, "FieldId", part); err != nil {
				return fmt.Errorf("readwire: IdPath[%d]: %w", i, err)
			}
		}
		return nil
	}
	entries, err := asMap("FieldTarget", input)
	if err != nil {
		return err
	}
	if len(entries) != 1 {
		return fmt.Errorf("readwire: FieldTarget must have one entry")
	}
	id, ok := entries[0].Key.(uint64)
	if !ok {
		return invalid("FieldTarget variant", "an unsigned integer", entries[0].Key)
	}
	switch id {
	case 0:
		return external(nested, "OutputSlot", entries[0].Value)
	case 1:
		if entries[0].Value != nil {
			return fmt.Errorf("readwire: record identity payload must be nil")
		}
		return nil
	default:
		return fmt.Errorf("readwire: unknown FieldTarget variant %d", id)
	}
}

func pathValue(input any, nested Nested) error {
	items, err := asArray("IdPath", input)
	if err != nil {
		return err
	}
	if len(items) == 0 {
		return fmt.Errorf("readwire: IdPath must not be empty")
	}
	for i, item := range items {
		if err := nestedUnsigned(nested, "FieldId", item); err != nil {
			return fmt.Errorf("readwire: IdPath[%d]: %w", i, err)
		}
	}
	return nil
}

func filterValue(input any, nested Nested, depth int) error {
	if depth > maxDepth {
		return fmt.Errorf("readwire: nesting limit exceeded")
	}
	if id, ok := input.(uint64); ok {
		if id == 0 {
			return nil
		}
		return fmt.Errorf("readwire: FilterValue variant %d requires payload", id)
	}
	if entries, ok := input.(msgpack.Map); ok && len(entries) == 1 {
		if id, numeric := entries[0].Key.(uint64); numeric && id == 0 {
			return fmt.Errorf("readwire: FilterValue null must use the bare zero tag")
		}
	}
	return enum("FilterValue", input, map[uint64]func(any) error{
		0: nil,
		1: func(v any) error { return boolean("FilterValue.Bool", v) },
		2: func(v any) error { return signed("FilterValue.Int", v) },
		3: func(v any) error { return number("FilterValue.Float", v) },
		4: func(v any) error {
			if _, ok := v.([]byte); !ok {
				return invalid("FilterValue.Binary", "a bin", v)
			}
			return nil
		},
		5: func(v any) error { return text("FilterValue.String", v) },
		6: func(v any) error {
			return arrayOf("FilterValue.Array", v, func(x any) error { return filterValue(x, nested, depth+1) })
		},
		7: func(v any) error {
			m, e := singleWrapper("FilterValue.FieldRef", v)
			if e != nil {
				return e
			}
			return fieldTarget(m, nested)
		},
		8: func(v any) error { return refStep(v, nested) },
		9: func(v any) error {
			m, e := singleWrapper("FilterValue.FnCall", v)
			if e != nil {
				return e
			}
			return fnCall(m, nested, depth+1)
		},
		10: func(v any) error {
			m, e := singleWrapper("FilterValue.Expr", v)
			if e != nil {
				return e
			}
			return filterExpr(m, nested, depth+1)
		},
		11: func(v any) error {
			m, e := singleWrapper("FilterValue.Cond", v)
			if e != nil {
				return e
			}
			return cond(m, nested, depth+1)
		},
		12: func(v any) error {
			m, e := singleWrapper("FilterValue.Param", v)
			if e != nil {
				return e
			}
			return external(nested, "BindingSlot", m)
		},
		13: func(v any) error {
			m, e := singleWrapper("FilterValue.LiteralKey", v)
			if e != nil {
				return e
			}
			return nestedUnsigned(nested, "FieldId", m)
		},
		14: func(v any) error {
			m, e := singleWrapper("FilterValue.Navigation", v)
			if e != nil {
				return e
			}
			return arrayOf("Navigation.steps", m, func(x any) error { return navStep(x, nested, true) })
		},
		15: func(v any) error {
			m, e := singleWrapper("FilterValue.LiteralDocument", v)
			if e != nil {
				return e
			}
			if err := external(nested, "DVal", m); err != nil {
				return err
			}
			return checkDValExtensions(m, true, nested)
		},
		16: func(v any) error {
			m, e := singleWrapper("FilterValue.Reactive", v)
			if e != nil {
				return e
			}
			return numericRange("ReactiveEventField", m, 3)
		},
	})
}

func singleWrapper(path string, input any) (any, error) {
	entries, err := asMap(path, input)
	if err != nil {
		return nil, err
	}
	if len(entries) != 1 {
		return nil, fmt.Errorf("readwire: %s must have one member", path)
	}
	if id, ok := entries[0].Key.(uint64); !ok || id != 0 {
		return nil, fmt.Errorf("readwire: %s member must be unsigned 0", path)
	}
	return entries[0].Value, nil
}

func literalTree(input any) error {
	switch v := input.(type) {
	case msgpack.Ext:
		return invalid("DVal literal", "a literal tree without an extension", v)
	case []any:
		for _, item := range v {
			if err := literalTree(item); err != nil {
				return err
			}
		}
		return nil
	case msgpack.Map:
		for _, entry := range v {
			if err := unsigned("DVal map field id", entry.Key); err != nil {
				return err
			}
			if id, ok := entry.Key.(uint64); !ok || id == 0 {
				return fmt.Errorf("readwire: DVal field id must be nonzero")
			}
			if err := literalTree(entry.Value); err != nil {
				return err
			}
		}
		return nil
	default:
		return invalid("DVal literal", "a scalar, array, or map", input)
	}
}

func refStep(input any, nested Nested) error {
	values, err := structMap("RefStep", input, []field{
		{0, "op", false, func(v any) error { return external(nested, "OpSlot", v) }},
		{1, "steps", false, func(v any) error {
			return arrayOf("RefStep.steps", v, func(x any) error { return navStep(x, nested, false) })
		}},
	})
	if err != nil {
		return err
	}
	_ = values
	return nil
}

func navStep(input any, nested Nested, allowNegative bool) error {
	if id, ok := input.(uint64); ok {
		if id == 2 || id == 3 || id == 5 {
			return nil
		}
		return fmt.Errorf("readwire: invalid bare NavStep tag %d", id)
	}
	entries, err := asMap("NavStep", input)
	if err != nil {
		return err
	}
	if len(entries) != 1 {
		return fmt.Errorf("readwire: NavStep must have one entry")
	}
	id, ok := entries[0].Key.(uint64)
	if !ok {
		return invalid("NavStep tag", "an unsigned integer", entries[0].Key)
	}
	v := entries[0].Value
	switch id {
	case 0:
		return nestedUnsigned(nested, "FieldId", v)
	case 1:
		if _, ok := v.(int64); ok {
			if !allowNegative {
				return fmt.Errorf("readwire: query-reference index must be unsigned")
			}
			return nil
		}
		return external(nested, "u64", v)
	case 4:
		return external(nested, "OutputSlot", v)
	case 6:
		return external(nested, "OpSlot", v)
	default:
		return fmt.Errorf("readwire: invalid NavStep tag %d", id)
	}
}

func fnCall(input any, nested Nested, depth int) error {
	if depth > maxDepth {
		return fmt.Errorf("readwire: FnCall nesting limit exceeded")
	}
	return enum("FnCall", input, map[uint64]func(any) error{
		0: func(v any) error { return text("FnCall.Simple", v) },
		1: func(v any) error {
			vals, err := structMap("FnCall.Complex", v, []field{
				{0, "name", false, func(x any) error { return text("FnCall.name", x) }},
				{1, "args", true, func(x any) error {
					return arrayOf("FnCall.args", x, func(y any) error { return filterValue(y, nested, depth+1) })
				}},
			})
			if err != nil {
				return err
			}
			name, _ := vals[0].(string)
			args, _ := vals[1].([]any)
			return validateFnArgs(name, args)
		},
	})
}

func validateFnArgs(name string, args []any) error {
	lower := strings.ToLower(name)
	if lower == "pick" || lower == "omit" || lower == "object" {
		if len(args) != 1 || !literalKeyArray(args[0]) {
			return fmt.Errorf("readwire: function requires one array of literal keys")
		}
	}
	if lower == "has_key" && (len(args) != 1 || !literalKey(args[0])) {
		return fmt.Errorf("readwire: function requires exactly one literal key")
	}
	if (lower == "value_nav" || lower == "exists") && (len(args) != 1 || !isFilterVariant(args[0], 14)) {
		return fmt.Errorf("readwire: function requires one navigation operand")
	}
	if lower == "get_path" && (len(args) != 1 || (!literalKeyArray(args[0]) && !isFilterVariant(args[0], 14))) {
		return fmt.Errorf("readwire: function requires key array or navigation operand")
	}
	return nil
}

func isFilterVariant(input any, tag uint64) bool {
	m, ok := input.(msgpack.Map)
	if ok && len(m) == 1 {
		id, numeric := m[0].Key.(uint64)
		return numeric && id == tag
	}
	return false
}
func literalKey(input any) bool { return isFilterVariant(input, 13) }
func literalKeyArray(input any) bool {
	a, ok := input.([]any)
	if !ok {
		return false
	}
	for _, item := range a {
		if !literalKey(item) {
			return false
		}
	}
	return true
}

func filterExpr(input any, nested Nested, depth int) error {
	if depth > maxDepth {
		return fmt.Errorf("readwire: FilterExpr nesting limit exceeded")
	}
	_, err := structMap("FilterExpr", input, []field{
		{0, "op", false, func(v any) error { return numericRange("FilterExprOp", v, 19) }},
		{1, "args", false, func(v any) error {
			return arrayOf("FilterExpr.args", v, func(x any) error { return filterValue(x, nested, depth+1) })
		}},
	})
	return err
}

func cond(input any, nested Nested, depth int) error {
	if depth > maxDepth {
		return fmt.Errorf("readwire: Cond nesting limit exceeded")
	}
	_, err := structMap("Cond", input, []field{
		{0, "if", false, func(v any) error { return filterTree(v, nested, depth+1) }},
		{1, "then", false, func(v any) error { return filterValue(v, nested, depth+1) }},
		{2, "else", false, func(v any) error { return filterValue(v, nested, depth+1) }},
	})
	return err
}

func selectExprValue(input any) error {
	if id, ok := input.(uint64); ok && id == 0 {
		return nil
	}
	return enum("SelectExprValue", input, map[uint64]func(any) error{
		0: func(v any) error {
			if v != nil {
				return fmt.Errorf("readwire: SelectExprValue.Null must be nil")
			}
			return nil
		},
		1: func(v any) error { return boolean("SelectExprValue.Bool", v) },
		2: func(v any) error { return signed("SelectExprValue.Int", v) },
		3: func(v any) error { return number("SelectExprValue.Float", v) },
		4: func(v any) error { return text("SelectExprValue.String", v) },
	})
}

func selectExpr(input any, nested Nested, depth int) error {
	if depth > maxDepth {
		return fmt.Errorf("readwire: SelectExpr nesting limit exceeded")
	}
	return enum("SelectExpr", input, map[uint64]func(any) error{
		0: binaryExpr(nested, depth), 1: binaryExpr(nested, depth), 2: binaryExpr(nested, depth), 3: binaryExpr(nested, depth),
		4: func(v any) error {
			m, e := singleWrapper("SelectExpr.Field", v)
			if e != nil {
				return e
			}
			return fieldTarget(m, nested)
		},
		5: func(v any) error {
			m, e := singleWrapper("SelectExpr.Literal", v)
			if e != nil {
				return e
			}
			return selectExprValue(m)
		},
	})
}

func binaryExpr(nested Nested, depth int) func(any) error {
	return func(v any) error {
		return structMapCheck("SelectExpr.Binary", v, []field{
			{0, "left", false, func(x any) error { return selectExpr(x, nested, depth+1) }},
			{1, "right", false, func(x any) error { return selectExpr(x, nested, depth+1) }},
		})
	}
}

func structMapCheck(path string, input any, fields []field) error {
	_, err := structMap(path, input, fields)
	return err
}

func aggregateField(input any, nested Nested) error {
	return enum("AggregateField", input, map[uint64]func(any) error{
		0: func(v any) error { return pathValue(v, nested) },
		1: nil,
	})
}

func selectItem(input any, nested Nested, depth int) error {
	payload := func(fields []field) func(any) error {
		return func(v any) error { return structMapCheck("SelectItem", v, fields) }
	}
	valueList := func(v any) error {
		return arrayOf("SelectItem.args", v, func(x any) error { return filterValue(x, nested, depth+1) })
	}
	optValue := func(v any) error { return filterValue(v, nested, depth+1) }
	return enum("SelectItem", input, map[uint64]func(any) error{
		0: nil,
		1: payload([]field{{0, "path", false, func(v any) error { return fieldTarget(v, nested) }}, {1, "alias", false, func(v any) error { return external(nested, "OutputSlot", v) }}}),
		2: payload([]field{{0, "func", false, func(v any) error { return validate("AggFunc", v, nested, depth+1) }}, {1, "field", false, func(v any) error { return aggregateField(v, nested) }}, {2, "input", true, optValue}, {3, "alias", false, func(v any) error { return external(nested, "OutputSlot", v) }}, {4, "distinct", true, func(v any) error { return boolean("distinct", v) }}}),
		3: payload([]field{{0, "alias", false, func(v any) error { return external(nested, "OutputSlot", v) }}}),
		4: payload([]field{{0, "name", false, func(v any) error { return text("name", v) }}, {1, "field", false, func(v any) error { return aggregateField(v, nested) }}, {2, "input", true, optValue}, {3, "args", true, valueList}, {4, "alias", false, func(v any) error { return external(nested, "OutputSlot", v) }}, {5, "distinct", true, func(v any) error { return boolean("distinct", v) }}}),
		5: payload([]field{{0, "name", false, func(v any) error { return text("name", v) }}, {1, "args", true, valueList}, {2, "alias", false, func(v any) error { return external(nested, "OutputSlot", v) }}}),
		6: payload([]field{{0, "expr", false, func(v any) error { return selectExpr(v, nested, depth+1) }}, {1, "alias", false, func(v any) error { return external(nested, "OutputSlot", v) }}}),
	})
}

func selectValue(input any, nested Nested, depth int) error {
	if depth > maxDepth {
		return fmt.Errorf("readwire: Select nesting limit exceeded")
	}
	vals, err := structMap("Select", input, []field{
		{0, "items", false, func(v any) error {
			return arrayOf("Select.items", v, func(x any) error { return selectItem(x, nested, depth+1) })
		}},
		{1, "distinct", true, func(v any) error { return boolean("Select.distinct", v) }},
	})
	if err != nil {
		return err
	}
	items, _ := vals[0].([]any)
	allCount := 0
	for i, item := range items {
		id, bare := item.(uint64)
		if bare && id == 0 {
			allCount++
			continue
		}
		if !isFilterVariant(item, 1) && !isFilterVariant(item, 2) && !isFilterVariant(item, 3) && !isFilterVariant(item, 4) && !isFilterVariant(item, 5) && !isFilterVariant(item, 6) {
			continue
		}
		m := item.(msgpack.Map)
		payload, ok := m[0].Value.(msgpack.Map)
		if !ok {
			continue
		}
		aliasID := uint64(1)
		switch m[0].Key {
		case uint64(2):
			aliasID = 3
		case uint64(3):
			aliasID = 0
		case uint64(4):
			aliasID = 4
		case uint64(5):
			aliasID = 2
		case uint64(6):
			aliasID = 1
		}
		for _, e := range payload {
			if e.Key == aliasID {
				if n, ok := e.Value.(uint64); !ok || n != uint64(i) {
					return fmt.Errorf("readwire: Select item alias must equal ordinal %d", i)
				}
			}
		}
	}
	if allCount > 0 && (allCount != 1 || len(items) != 1) {
		return fmt.Errorf("readwire: Select.All cannot combine with other items")
	}
	return nil
}

func groupBy(input any, nested Nested, depth int) error {
	values, err := structMap("GroupBy", input, []field{
		{0, "fields", false, func(v any) error {
			return arrayOf("GroupBy.fields", v, func(x any) error { return pathValue(x, nested) })
		}},
		{1, "having", true, func(v any) error {
			if v == nil {
				return nil
			}
			return filterTree(v, nested, depth+1)
		}},
		{2, "output_slots", false, func(v any) error {
			return arrayOf("GroupBy.output_slots", v, func(x any) error { return external(nested, "OutputSlot", x) })
		}},
	})
	if err != nil {
		return err
	}
	fields, _ := values[0].([]any)
	slots, _ := values[2].([]any)
	if len(fields) != len(slots) {
		return fmt.Errorf("readwire: GroupBy output_slots must align with fields")
	}
	seen := map[uint64]bool{}
	for _, slot := range slots {
		n, ok := slot.(uint64)
		if ok && seen[n] {
			return fmt.Errorf("readwire: duplicate GroupBy output slot")
		}
		if ok {
			seen[n] = true
		}
	}
	return nil
}

func orderBy(input any, nested Nested, depth int) error {
	return structMapCheck("OrderBy", input, []field{{0, "items", false, func(v any) error {
		return arrayOf("OrderBy.items", v, func(x any) error { return orderByItem(x, nested) })
	}}})
}

func orderByItem(input any, nested Nested) error {
	return structMapCheck("OrderByItem", input, []field{
		{0, "field", false, func(v any) error { return fieldTarget(v, nested) }},
		{1, "direction", false, func(v any) error { return numericRange("OrderDirection", v, 1) }},
		{2, "nulls", true, func(v any) error {
			if v == nil {
				return nil
			}
			return numericRange("NullsOrder", v, 1)
		}},
	})
}
