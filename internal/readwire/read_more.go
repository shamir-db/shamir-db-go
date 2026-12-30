package readwire

import (
	"encoding/binary"
	"fmt"
	"math"

	"github.com/shamir-db/shamir-db-go/internal/msgpack"
)

func filterTree(input any, nested Nested, depth int) error {
	if depth > maxDepth {
		return fmt.Errorf("readwire: Filter nesting limit exceeded")
	}
	payload := func(path string, fields []field) func(any) error {
		return func(v any) error { return structMapCheck(path, v, fields) }
	}
	target := func(v any) error { return fieldTarget(v, nested) }
	value := func(v any) error { return filterValue(v, nested, depth+1) }
	values := func(v any) error { return arrayOf("Filter.values", v, value) }
	filters := func(v any) error {
		return arrayOf("Filter.filters", v, func(x any) error { return filterTree(x, nested, depth+1) })
	}
	pair := func(a, b string, ca, cb func(any) error) func(any) error {
		return payload("Filter."+a, []field{{0, a, false, ca}, {1, b, false, cb}})
	}
	variants := map[uint64]func(any) error{}
	for id := uint64(0); id <= 5; id++ {
		variants[id] = pair("field", "value", target, value)
	}
	for id := uint64(6); id <= 8; id++ {
		variants[id] = pair("field", "pattern", target, func(v any) error { return text("Filter.pattern", v) })
	}
	variants[9] = payload("Filter.IsNull", []field{{0, "field", false, target}})
	variants[10] = payload("Filter.IsNotNull", []field{{0, "field", false, target}})
	variants[11] = pair("field", "values", target, values)
	variants[12] = pair("field", "values", target, values)
	variants[13] = pair("field", "value", target, value)
	variants[14] = pair("field", "values", target, values)
	variants[15] = pair("field", "values", target, values)
	variants[16] = func(v any) error {
		return structMapCheck("Filter.Between", v, []field{{0, "field", false, target}, {1, "from", false, value}, {2, "to", false, value}})
	}
	variants[17] = payload("Filter.Exists", []field{{0, "field", false, target}})
	variants[18] = payload("Filter.NotExists", []field{{0, "field", false, target}})
	variants[19] = payload("Filter.And", []field{{0, "filters", false, filters}})
	variants[20] = payload("Filter.Or", []field{{0, "filters", false, filters}})
	variants[21] = payload("Filter.Not", []field{{0, "filter", false, func(v any) error { return filterTree(v, nested, depth+1) }}})
	variants[22] = pair("field", "value", target, value)
	variants[23] = func(v any) error {
		return structMapCheck("Filter.ValueCompare", v, []field{{0, "left", false, value}, {1, "cmp", false, func(x any) error { return numericRange("ValueCompareOp", x, 5) }}, {2, "right", false, value}})
	}
	variants[24] = func(v any) error {
		return structMapCheck("Filter.Fts", v, []field{
			{0, "field", false, target},
			{1, "query", false, func(x any) error { return text("query", x) }},
			{2, "mode", true, func(x any) error { return text("mode", x) }},
			{3, "limit", true, func(x any) error {
				return optional(x, func(y any) error { return numericRange("limit", y, math.MaxUint32) })
			}},
		})
	}
	variants[25] = func(v any) error {
		return structMapCheck("Filter.VectorSimilarity", v, []field{
			{0, "field", false, target},
			{1, "query", false, func(x any) error {
				return arrayOf("VectorSimilarity.query", x, func(y any) error { return number("vector element", y) })
			}},
			{2, "k", false, func(x any) error { return numericRange("k", x, math.MaxUint32) }},
			{3, "ef_search", true, func(x any) error {
				return optional(x, func(y any) error { return numericRange("ef_search", y, math.MaxUint32) })
			}},
			{4, "oversample", true, func(x any) error { return optional(x, func(y any) error { return number("oversample", y) }) }},
		})
	}
	variants[26] = func(v any) error {
		return structMapCheck("Filter.Computed", v, []field{
			{0, "expr_op", false, func(x any) error { return text("expr_op", x) }},
			{1, "field", false, target},
			{2, "expr_args", true, func(x any) error { return optional(x, values) }},
			{3, "cmp", false, func(x any) error { return text("cmp", x) }},
			{4, "value", false, value},
		})
	}
	return enum("Filter", input, variants)
}

func optional(input any, check func(any) error) error {
	if input == nil {
		return nil
	}
	return check(input)
}

func readQuery(input any, nested Nested, depth int) error {
	if depth > maxDepth {
		return fmt.Errorf("readwire: ReadQuery nesting limit exceeded")
	}
	return structMapCheck("ReadQuery", input, []field{
		{0, "from", false, checkNested("TableRef", nested)},
		{1, "select", true, func(v any) error { return validate("Select", v, nested, depth+1) }},
		{2, "where", true, func(v any) error { return optional(v, func(x any) error { return filterTree(x, nested, depth+1) }) }},
		{3, "group_by", true, func(v any) error { return optional(v, func(x any) error { return groupBy(x, nested, depth+1) }) }},
		{4, "order_by", true, func(v any) error { return optional(v, func(x any) error { return orderBy(x, nested, depth+1) }) }},
		{5, "pagination", true, func(v any) error { return pagination(v, nested, depth+1) }},
		{6, "count_total", true, func(v any) error { return boolean("count_total", v) }},
		{7, "temporal", true, func(v any) error { return temporal(v, nested, depth+1) }},
		{8, "with_version", true, func(v any) error { return boolean("with_version", v) }},
		{9, "explain", true, func(v any) error { return boolean("explain", v) }},
	})
}

func temporal(input any, nested Nested, depth int) error {
	return enum("Temporal", input, map[uint64]func(any) error{
		0: nil,
		1: func(v any) error {
			return structMapCheck("Temporal.AsOf", v, []field{{0, "at", false, func(x any) error { return validate("At", x, nested, depth+1) }}})
		},
		2: func(v any) error {
			return structMapCheck("Temporal.History", v, []field{
				{0, "from", true, func(x any) error { return optional(x, func(y any) error { return validate("At", y, nested, depth+1) }) }},
				{1, "to", true, func(x any) error { return optional(x, func(y any) error { return validate("At", y, nested, depth+1) }) }},
				{2, "limit", true, func(x any) error { return optional(x, func(y any) error { return unsigned("Temporal.limit", y) }) }},
				{3, "order", true, func(x any) error { return numericRange("OrderDirection", x, 1) }},
			})
		},
	})
}

func pagination(input any, nested Nested, depth int) error {
	return enum("Pagination", input, map[uint64]func(any) error{
		0: func(v any) error {
			return structMapCheck("Pagination.LimitOffset", v, []field{
				{0, "limit", true, func(x any) error { return optional(x, func(y any) error { return unsigned("limit", y) }) }},
				{1, "offset", true, func(x any) error { return unsigned("offset", x) }},
			})
		},
		1: func(v any) error {
			return structMapCheck("Pagination.Page", v, []field{{0, "page", false, func(x any) error { return unsigned("page", x) }}, {1, "page_size", false, func(x any) error { return unsigned("page_size", x) }}})
		},
		2: func(v any) error {
			return structMapCheck("Pagination.After", v, []field{
				{0, "key", false, func(x any) error {
					return arrayOf("Pagination.key", x, func(y any) error {
						if err := external(nested, "DVal", y); err != nil {
							return err
						}
						return checkDValExtensions(y, true, nested)
					})
				}},
				{1, "limit", true, func(x any) error { return optional(x, func(y any) error { return unsigned("limit", y) }) }},
				{2, "after_id", true, func(x any) error { return optional(x, func(y any) error { return external(nested, "RecordId", y) }) }},
			})
		},
		3: nil,
	})
}

func queryRecord(input any, nested Nested, depth int) error {
	if depth > maxDepth {
		return fmt.Errorf("readwire: QueryRecord nesting limit exceeded")
	}
	entries, err := asMap("QueryRecord", input)
	if err != nil {
		return fmt.Errorf("readwire: QueryRecord must be numeric row envelope: %w", err)
	}
	if len(entries) != 1 {
		return fmt.Errorf("readwire: QueryRecord envelope must have exactly one entry")
	}
	tag, ok := entries[0].Key.(uint64)
	if !ok {
		return invalid("QueryRecord tag", "an unsigned integer", entries[0].Key)
	}
	payload := entries[0].Value
	switch tag {
	case 22:
		return rowPayload("QueryRecord.Full", payload, func(v any) error {
			bin, ok := v.([]byte)
			if !ok {
				return invalid("QueryRecord.Full.value", "a DVal map bin", v)
			}
			decoded, err := msgpack.Decode(bin)
			if err != nil {
				return fmt.Errorf("readwire: QueryRecord.Full DVal: %w", err)
			}
			if _, ok := decoded.(msgpack.Map); !ok {
				return fmt.Errorf("readwire: QueryRecord.Full must contain DVal map")
			}
			if err := external(nested, "DVal", decoded); err != nil {
				return err
			}
			return checkDValExtensions(decoded, false, nested)
		}, nested)
	case 23:
		return rowPayload("QueryRecord.Projection", payload, func(v any) error {
			entries, err := asMap("projection", v)
			if err != nil {
				return err
			}
			seen := map[uint64]bool{}
			for _, e := range entries {
				slot, ok := e.Key.(uint64)
				if !ok {
					return invalid("projection slot", "an unsigned integer", e.Key)
				}
				if seen[slot] {
					return fmt.Errorf("readwire: duplicate projection slot")
				}
				seen[slot] = true
				if err := external(nested, "OutputSlot", e.Key); err != nil {
					return err
				}
				if err := external(nested, "DVal", e.Value); err != nil {
					return err
				}
				if err := checkDValExtensions(e.Value, false, nested); err != nil {
					return err
				}
			}
			return nil
		}, nested)
	case 24:
		return rowPayload("QueryRecord.Result", payload, func(v any) error {
			if _, ok := v.(msgpack.Map); ok {
				return fmt.Errorf("readwire: QueryRecord.Result must not be a map")
			}
			if err := external(nested, "DVal", v); err != nil {
				return err
			}
			return checkDValExtensions(v, false, nested)
		}, nested)
	default:
		if knownReplyTag(tag) {
			return external(nested, "TypedReplyDto", msgpack.Map{{Key: tag, Value: payload}})
		}
		return fmt.Errorf("readwire: unknown QueryRecord tag %d", tag)
	}
}

func knownReplyTag(tag uint64) bool {
	switch tag {
	case 0, 1, 2, 3, 4, 5, 6, 7, 8, 11, 12, 13, 15, 16, 17, 18, 20, 21, 25, 26, 27:
		return true
	default:
		return false
	}
}

func rowPayload(path string, input any, valueCheck func(any) error, nested Nested) error {
	return structMapCheck(path, input, []field{
		{0, "value", false, valueCheck},
		{1, "id", true, func(v any) error { return optional(v, func(x any) error { return external(nested, "RecordId", x) }) }},
	})
}

func queryResultValue(input any, nested Nested, depth int) error {
	return queryResultValueTree(input, nested, depth)
}

func queryResultValueTree(input any, nested Nested, depth int) error {
	if depth > maxDepth {
		return fmt.Errorf("readwire: QueryResultValue nesting limit exceeded")
	}
	switch v := input.(type) {
	case msgpack.Ext:
		return external(nested, "DVal", v)
	case nil, bool, uint64, int64, float64, string, []byte:
		return nil
	case []any:
		for _, x := range v {
			if err := queryResultValueTree(x, nested, depth+1); err != nil {
				return err
			}
		}
	case msgpack.Map:
		for _, e := range v {
			switch e.Key.(type) {
			case uint64, string, []byte:
			default:
				return invalid("QueryResultValue map key", "an unsigned integer, string, or bin", e.Key)
			}
			if err := queryResultValueTree(e.Value, nested, depth+1); err != nil {
				return err
			}
		}
	default:
		return invalid("QueryResultValue", "a MessagePack tree node", input)
	}
	return nil
}

func checkDValExtensions(input any, literalOnly bool, nested Nested) error {
	return checkDValExtensionsAt(input, literalOnly, nested, 0)
}

const maxLiteralDocumentDepth = 64

func checkDValExtensionsAt(input any, literalOnly bool, nested Nested, depth int) error {
	switch v := input.(type) {
	case msgpack.Ext:
		if v.Type != 1 && v.Type != 2 {
			return fmt.Errorf("readwire: unknown DVal extension type %d", v.Type)
		}
		if v.Type == 1 {
			if literalOnly {
				return fmt.Errorf("readwire: executable DVal is not a literal")
			}
			return fmt.Errorf("readwire: executable DVal is not valid in a row value")
		}
		if literalOnly && v.Type == 2 {
			return fmt.Errorf("readwire: executable or reflective DVal is not a literal")
		}
		if v.Type == 2 {
			return checkReflectiveExtension(v.Data, nested)
		}
	case []any:
		if literalOnly && depth >= maxLiteralDocumentDepth {
			return fmt.Errorf("readwire: FilterValue.LiteralDocument exceeds maximum depth %d", maxLiteralDocumentDepth)
		}
		childDepth := depth
		if literalOnly {
			childDepth++
		}
		for _, item := range v {
			if err := checkDValExtensionsAt(item, literalOnly, nested, childDepth); err != nil {
				return err
			}
		}
	case msgpack.Map:
		if literalOnly && depth >= maxLiteralDocumentDepth {
			return fmt.Errorf("readwire: FilterValue.LiteralDocument exceeds maximum depth %d", maxLiteralDocumentDepth)
		}
		childDepth := depth
		if literalOnly {
			childDepth++
		}
		for _, entry := range v {
			if err := validateDValFieldKey(entry.Key, nested); err != nil {
				return err
			}
			if err := checkDValExtensionsAt(entry.Value, literalOnly, nested, childDepth); err != nil {
				return err
			}
		}
	}
	return nil
}

func validateDValFieldKey(key any, nested Nested) error {
	bytes, ok := key.([]byte)
	if !ok || (len(bytes) != 1 && len(bytes) != 2 && len(bytes) != 4 && len(bytes) != 8) {
		return invalid("DVal map field key", "a canonical field-id bin", key)
	}
	var id uint64
	switch len(bytes) {
	case 1:
		id = uint64(bytes[0])
	case 2:
		id = uint64(binary.LittleEndian.Uint16(bytes))
	case 4:
		id = uint64(binary.LittleEndian.Uint32(bytes))
	case 8:
		id = binary.LittleEndian.Uint64(bytes)
	}
	if id == 0 || (len(bytes) == 2 && id <= math.MaxUint8) || (len(bytes) == 4 && id <= math.MaxUint16) || (len(bytes) == 8 && id <= math.MaxUint32) {
		return fmt.Errorf("readwire: DVal field id must use canonical nonzero width")
	}
	return external(nested, "FieldId", uint64(id))
}

func checkReflectiveExtension(data []byte, nested Nested) error {
	decoded, err := msgpack.Decode(data)
	if err != nil {
		return fmt.Errorf("readwire: invalid reflective DVal extension: %w", err)
	}
	items, ok := decoded.([]any)
	if !ok || len(items) != 2 {
		return fmt.Errorf("readwire: reflective DVal extension must contain a two-item tuple")
	}
	if _, ok := items[0].(uint64); !ok {
		return fmt.Errorf("readwire: reflective DVal scope must be unsigned")
	}
	if id, ok := items[1].(uint64); !ok || id == 0 {
		return fmt.Errorf("readwire: reflective DVal field id must be nonzero and unsigned")
	}
	return external(nested, "FieldId", items[1])
}

func queryResult(input any, nested Nested, depth int) error {
	if depth > maxDepth {
		return fmt.Errorf("readwire: QueryResult nesting limit exceeded")
	}
	return structMapCheck("QueryResult", input, []field{
		{0, "receipt", true, func(v any) error {
			return optional(v, func(x any) error { return external(nested, "TransactionInfo", x) })
		}},
		{1, "records", false, func(v any) error {
			return arrayOf("QueryResult.records", v, func(x any) error { return queryRecord(x, nested, depth+1) })
		}},
		{2, "stats", true, func(v any) error { return optional(v, func(x any) error { return queryStats(x, nested) }) }},
		{3, "pagination", true, func(v any) error { return optional(v, func(x any) error { return paginationInfo(x) }) }},
		{4, "value", true, func(v any) error { return queryResultValue(v, nested, depth+1) }},
		{5, "explain", true, func(v any) error { return optional(v, func(x any) error { return explainPlan(x, nested) }) }},
		{6, "skipped", true, func(v any) error { return boolean("skipped", v) }},
		{7, "versions", true, func(v any) error {
			return optional(v, func(x any) error { return arrayOf("versions", x, func(y any) error { return unsigned("version", y) }) })
		}},
		{8, "corrupt_records", true, func(v any) error {
			return optional(v, func(x any) error {
				return arrayOf("corrupt_records", x, func(y any) error { return corruptRecord(y, nested) })
			})
		}},
		{9, "op_id", true, func(v any) error { return optional(v, func(x any) error { return external(nested, "RecordId", x) }) }},
		{10, "ddl_status", true, func(v any) error { return optional(v, func(x any) error { return external(nested, "DdlOpState", x) }) }},
	})
}

func queryStats(input any, nested Nested) error {
	return structMapCheck("QueryStats", input, []field{
		{0, "index_used", true, func(v any) error { return optional(v, func(x any) error { return text("index_used", x) }) }},
		{1, "records_scanned", false, func(v any) error { return unsigned("records_scanned", v) }},
		{2, "records_returned", false, func(v any) error { return unsigned("records_returned", v) }},
		{3, "execution_time_us", false, func(v any) error { return unsigned("execution_time_us", v) }},
	})
}

func explainPlan(input any, nested Nested) error {
	return structMapCheck("ExplainPlan", input, []field{
		{0, "plan_type", false, func(v any) error { return validate("PlanType", v, nested, 0) }},
		{1, "index_used", true, func(v any) error { return optional(v, func(x any) error { return text("index_used", x) }) }},
		{2, "estimated_rows", true, func(v any) error { return optional(v, func(x any) error { return unsigned("estimated_rows", x) }) }},
	})
}

func corruptRecord(input any, nested Nested) error {
	return structMapCheck("CorruptRecordRef", input, []field{
		{0, "table", false, func(v any) error { return text("table", v) }},
		{1, "id", false, func(v any) error { return text("id", v) }},
	})
}

func paginationInfo(input any) error {
	return structMapCheck("PaginationInfo", input, []field{
		{0, "total_count", true, func(v any) error { return optional(v, func(x any) error { return unsigned("total_count", x) }) }},
		{1, "total_pages", true, func(v any) error { return optional(v, func(x any) error { return unsigned("total_pages", x) }) }},
		{2, "current_page", true, func(v any) error { return optional(v, func(x any) error { return unsigned("current_page", x) }) }},
		{3, "page_size", true, func(v any) error { return optional(v, func(x any) error { return unsigned("page_size", x) }) }},
		{4, "has_next", false, func(v any) error { return boolean("has_next", v) }},
		{5, "has_prev", false, func(v any) error { return boolean("has_prev", v) }},
	})
}
