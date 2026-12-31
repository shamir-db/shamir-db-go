package wire

import (
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/shamir-db/shamir-db-go/internal/msgpack"
)

// field makes a document map of field ids below 256 and values in turn.
func field(pairs ...any) msgpack.Map {
	entries := m(pairs...)
	for i := range entries {
		entries[i].Key = []byte{byte(entries[i].Key.(uint64))}
	}
	return entries
}

// Trees of FilterValue that the tests need.
var (
	parameter = m(12, m(0, u(1)))
	queryRef  = m(8, m(0, u(0), 1, list()))
	fieldRef  = m(7, m(0, list(u(1))))
	key       = m(13, m(0, u(1)))
	path      = m(14, m(0, list(m(0, u(1)), m(1, int64(-1)))))
	event     = m(16, m(0, u(0)))
)

func call(name string, args ...any) msgpack.Map {
	return m(9, m(0, m(1, m(0, name, 1, list(args...)))))
}

func TestDocumentValues(t *testing.T) {
	computed := func(operand any) any { return msgpack.Ext{Type: 1, Data: pack(t, operand)} }
	reflected := msgpack.Ext{Type: 2, Data: pack(t, list(u(0), u(1)))}
	nested := func(depth int) any {
		var value any = u(1)
		for range depth {
			value = list(value)
		}
		return value
	}
	plain := []any{
		nil, true, u(1), int64(-1), float32(0.5), 0.5, "x", []byte{1}, list(u(1), list()),
		field(1, u(1), 2, field(3, list(nil))), msgpack.Map{{Key: []byte{0, 1}, Value: u(1)}}, nested(64),
	}
	operands := []any{
		parameter, queryRef, event, call("now"), call("add", fieldRef, u(0)), m(9, m(0, m(0, "now"))),
		m(10, m(0, m(0, u(0), 1, list(parameter, m(2, int64(-1)))))),
		m(11, m(0, m(0, m(9, m(0, list(u(1)))), 1, u(0), 2, parameter))),
	}
	for _, value := range plain {
		for _, typeName := range []string{"DVal", "LiteralDVal", "WriteDVal", "RowDVal"} {
			accept(t, typeName, value)
		}
	}
	for _, operand := range operands {
		accept(t, "DVal", computed(operand))
		accept(t, "WriteDVal", list(field(1, computed(operand))))
		reject(t, "LiteralDVal", computed(operand), "no place")
		reject(t, "RowDVal", computed(operand), "no place")
	}
	accept(t, "DVal", reflected)
	accept(t, "RowDVal", reflected)
	reject(t, "WriteDVal", reflected, "no place")
	reject(t, "LiteralDVal", reflected, "no place")
	for _, test := range []struct {
		value any
		words string
	}{
		{nested(65), "nested deeper than 64"},
		{field(1, u(1), 1, u(2)), "field 1 is given twice"},
		{msgpack.Map{{Key: "name", Value: u(1)}}, "in bytes"},
		{msgpack.Map{{Key: []byte{0}, Value: u(1)}}, "no field id"},
		{msgpack.Map{{Key: []byte{1, 0}, Value: u(1)}}, "no field id"},
		{field(1, list(field(2, msgpack.Ext{Type: 7}))), "DVal.1[0].2: "},
		{msgpack.Ext{Type: 3, Data: []byte{1}}, "extension 3"},
		{msgpack.Ext{Type: 1, Data: []byte{0xc1}}, "operand cannot be read"},
		{computed(m(99, nil)), "unknown variant 99"},
		{computed(u(0)), "no place in a document"},
		{computed(m(5, "x")), "no place in a document"},
		{computed(fieldRef), "no place in a document"},
		{computed(call("list", m(6, list(fieldRef)))), "no place in a document"},
		{computed(m(10, m(0, m(0, u(0), 1, list(fieldRef))))), "no place in a document"},
		{computed(m(11, m(0, m(0, m(9, m(0, list(u(1)))), 1, u(0), 2, fieldRef)))), "no place in a document"},
		{msgpack.Ext{Type: 2, Data: []byte{0xc1}}, "cannot be read"},
		{msgpack.Ext{Type: 2, Data: pack(t, list(u(0)))}, "its slot and its id"},
		{msgpack.Ext{Type: 2, Data: pack(t, list(u(0), u(0)))}, "its slot and its id"},
		{msgpack.Ext{Type: 2, Data: pack(t, list("main", u(1)))}, "its slot and its id"},
		{int(1), "int has no place"},
	} {
		reject(t, "DVal", test.value, test.words)
	}
}

func TestPackedRows(t *testing.T) {
	computed := msgpack.Ext{Type: 1, Data: pack(t, parameter)}
	reflected := msgpack.Ext{Type: 2, Data: pack(t, list(u(0), u(1)))}
	accept(t, "InsertRow", pack(t, field(1, computed)))
	accept(t, "RowMap", pack(t, field(1, reflected)))
	reject(t, "InsertRow", pack(t, field(1, reflected)), "InsertRow.1: ")
	reject(t, "RowMap", pack(t, field(1, computed)), "RowMap.1: ")
	for _, typeName := range []string{"InsertRow", "RowMap"} {
		reject(t, typeName, field(1, u(1)), "packed as bytes")
		reject(t, typeName, []byte{0xc1}, "cannot be read")
		reject(t, typeName, pack(t, list()), "a map of fields")
	}
	accept(t, "RowScalar", list(field(1, reflected)))
	reject(t, "RowScalar", field(1, u(1)), "not a map")
}

func TestOtherValues(t *testing.T) {
	const id = "12drXXUifSrRnXLGbXg8E"
	for _, test := range []struct {
		typeName string
		value    any
		words    string
	}{
		{"TableRef", "t", ""},
		{"TableRef", list("main", "t"), ""},
		{"TableRef", list("main"), "expected a table"},
		{"TableRef", list("main", u(1)), "expected a table"},
		{"TableRef", nil, "expected a table"},
		{"FieldTarget", list(u(1), u(2)), ""},
		{"FieldTarget", m(0, u(3)), ""},
		{"FieldTarget", m(1, nil), ""},
		{"FieldTarget", list(), "at least one field"},
		{"FieldTarget", list(u(0)), "FieldTarget[0]: 0 is no field id"},
		{"FieldTarget", m(0, "x"), "number of its slot"},
		{"FieldTarget", m(1, u(1)), "expected a field path"},
		{"FieldTarget", m(2, nil), "expected a field path"},
		{"FieldTarget", u(1), "expected a field path"},
		{"RecordIdText", id, ""},
		{"RecordIdText", id[1:], "base58"},
		{"RecordIdText", make([]byte, 16), "base58"},
		{"QueryValue", list(nil, float32(1), msgpack.Map{{Key: "a", Value: field(1, u(1))}}), ""},
		{"QueryValue", msgpack.Map{{Key: "a"}, {Key: []byte{1}}}, "not both"},
		{"QueryValue", msgpack.Map{{Key: "a"}, {Key: "a"}}, "given twice"},
		{"QueryValue", field(1, u(1), 1, u(1)), "given twice"},
		{"QueryValue", m(1, u(1)), "field id in bytes"},
		{"QueryValue", list(msgpack.Ext{Type: 1}), "QueryValue[0]: an extension"},
		{"QueryResultValue", m(1, list(msgpack.Map{{Key: "a", Value: float32(1)}}, field(1, nil))), ""},
		{"QueryResultValue", msgpack.Map{{Key: nil}}, "nil is no key"},
		{"CatalogueLeaf", list(nil, true, "x", u(1), int64(-1), 0.5, list()), ""},
		{"CatalogueLeaf", uint64(1 << 63), "no value of the catalogue"},
		{"CatalogueLeaf", list(msgpack.Map{}), "CatalogueLeaf[0]: "},
		{"NonZeroText", "18446744073709551615", ""},
		{"NonZeroText", u(1), ""},
		{"NonZeroText", "0", "not zero"},
		{"NonZeroText", "01", "not zero"},
		{"NonZeroText", "+1", "not zero"},
		{"NonZeroText", "", "not zero"},
		{"NonZeroText", "18446744073709551616", "not zero"},
		{"NonZeroText", u(0), "not zero"},
		{"i64", uint64(1<<63 - 1), ""},
		{"i64", uint64(1 << 63), "signed 64-bit"},
		{"i64", int64(1), "signed 64-bit"},
		{"u8", u(256), "up to 255, found an unsigned integer"},
		{"u8", int64(-1), "up to 255, found a negative integer"},
		{"Bin<2>", []byte{1, 2}, ""},
		{"Bin<2>", []byte{1}, "2 bytes, found 1 bytes"},
		{"[u8;2]", list(u(1), u(255)), ""},
		{"[u8;2]", list(u(1), u(256)), "array of 2 bytes"},
		{"[u8;2]", []byte{1, 2}, "array of 2 bytes"},
		{"ByteSeq", []byte{1}, ""},
		{"ByteSeq", list(u(1)), ""},
		{"ByteSeq", list(u(256)), "bytes or an array of bytes"},
		{"[bool;2]", list(true, true), ""},
		{"[bool;2]", list(true), "an array of 2, found an array of 1"},
		{"(bool,u8)", list(true, u(1)), ""},
		{"(bool,u8)", list(true, true), "(bool,u8)[1]: "},
		{"TMap<u8,bool>", m(1, true, 2, false), ""},
		{"TMap<u8,bool>", msgpack.Map{{Key: u(1), Value: true}, {Key: u(1), Value: true}}, "key 1 is given twice"},
		{"TMap<String,bool>", msgpack.Map{{Key: "a", Value: true}}, "a key is a number"},
		{"Option<f32>", nil, ""},
		{"f32", 0.5, "a float32, found a float64"},
		{"f64", float32(0.5), "a float64, found a float32"},
	} {
		if test.words == "" {
			accept(t, test.typeName, test.value)
		} else {
			reject(t, test.typeName, test.value, test.words)
		}
	}
}

func many(count int, item any) []any {
	items := make([]any, count)
	for i := range items {
		items[i] = item
	}
	return items
}

// Only `having` and `order_by` name output columns.
func TestOutputColumnsOfAQuery(t *testing.T) {
	column := func(slot int) any { return m(0, u(slot)) }
	name := func(alias int) any { return m(1, m(0, list(u(2)), 1, u(alias))) }
	count := func(alias int) any { return m(3, m(0, u(alias))) }
	exists := func(target any) any { return m(17, m(0, target)) }
	order := func(target any) any { return m(0, list(m(0, target, 1, u(0)))) }
	query := func(items []any, rest ...any) any { return append(m(0, "t", 1, m(0, items)), m(rest...)...) }
	keys := list(list(u(2)), list(u(3)))
	for _, test := range []struct {
		name  string
		query any
		words string
	}{
		{"order by a column", query(list(name(0), count(1)), 4, order(column(1))), ""},
		{"order by no column", query(list(name(0), count(1)), 4, order(column(2))), "ReadQuery: the output column 2 is not visible"},
		{"order by a column of whole records", query(list(u(0)), 4, order(column(0))), "column 0 is not visible"},
		{"order without a selection", m(0, "t", 4, order(column(0))), "column 0 is not visible"},
		{"condition on a column", query(list(name(0)), 2, exists(column(0))), "column 0 is not visible"},
		{"condition on a column, deep inside", query(list(name(0)), 2, m(21, m(0, m(0, m(0, list(u(1)), 1, call("f", m(7, m(0, column(0))))))))), "column 0 is not visible"},
		{"selection of a column", query(list(m(1, m(0, column(0), 1, u(0))))), "column 0 is not visible"},
		{"computed selection of a column", query(list(m(6, m(0, m(4, m(0, column(0))), 1, u(0))))), "column 0 is not visible"},
		{"argument that is a column", query(list(m(5, m(0, "f", 1, list(m(7, m(0, column(0)))), 2, u(0))))), "column 0 is not visible"},
		{"groups, one of them selected", query(list(name(0), count(1)), 3, m(0, keys, 1, exists(column(2)), 2, list(u(0), u(2))), 4, order(column(2))), ""},
		{"groups with columns of their own", query(list(name(0), count(1)), 3, m(0, keys, 2, list(u(2), u(3)))), ""},
		{"groups of whole records", query(list(u(0)), 3, m(0, keys, 2, list(u(1), u(2)))), ""},
		{"groups without a selection", m(0, "t", 3, m(0, keys, 2, list(u(1), u(2)))), ""},
		{"group in the wrong column", query(list(name(0), count(1)), 3, m(0, keys, 2, list(u(0), u(3)))), "grouping key 1 has the output slot 2, not 3"},
		{"group in the column of another item", query(list(name(0), count(1)), 3, m(0, list(list(u(3))), 2, list(u(1)))), "grouping key 0 has the output slot 2, not 1"},
		{"condition on a group that is none", query(list(count(0)), 3, m(0, list(list(u(3))), 1, exists(column(2)), 2, list(u(1)))), "column 2 is not visible"},
	} {
		if test.words == "" {
			accept(t, "ReadQuery", test.query)
		} else {
			reject(t, "ReadQuery", test.query, test.words)
		}
	}
}

// What is right in itself and more than the server takes.
func TestLimitsOfTheServer(t *testing.T) {
	limited := func(name, typeName string, tree any, words string) {
		t.Helper()
		err := Check(typeName, tree)
		var refusal *Refusal
		if words == "" && err == nil {
			return
		}
		if words == "" || !errors.As(err, &refusal) || !refusal.Limit || !strings.Contains(refusal.Reason, words) {
			t.Errorf("%s: got %.200v, want a limit with %q", name, err, words)
		}
	}
	numbered := func(count int, value any) msgpack.Map {
		entries := make(msgpack.Map, count)
		for i := range entries {
			entries[i] = msgpack.Entry{Key: uint64(i), Value: value}
		}
		return entries
	}
	batch := func(queries msgpack.Map, rest ...any) msgpack.Map {
		return append(m(0, u(1), 2, false, 7, queries, 8, true), m(rest...)...)
	}
	entry := m(0, m(0, m(0, "t")))
	for count, words := range map[int]string{1000: "", 1001: "at most 1000"} {
		limited("operations", "BatchRequest", batch(numbered(count, entry)), words)
		limited("results", "BatchRequest", batch(numbered(1, entry), 9, many(count, u(0))), words)
		limited("bindings", "SubBatchOp", m(0, batch(msgpack.Map{}), 1, numbered(count, u(0))), words)
		scopes := make([]any, count)
		for i := range scopes {
			scopes[i] = list(fmt.Sprint(i), make([]byte, 16))
		}
		limited("scopes", "Scopes", scopes, words)
	}
	not := func(depth int) any {
		filter := any(m(17, m(0, list(u(1)))))
		for range depth {
			filter = m(21, m(0, filter))
		}
		return filter
	}
	array := func(depth int) any {
		value := any(u(0))
		for range depth {
			value = m(6, list(value))
		}
		return value
	}
	sum := func(depth int) any {
		expression := any(m(5, m(0, u(0))))
		for range depth {
			expression = m(0, m(0, expression, 1, m(5, m(0, u(0)))))
		}
		return expression
	}
	nested := func(operations int) any {
		body := batch(numbered(1, entry))
		for range operations - 1 {
			body = batch(numbered(1, m(0, m(66, m(0, body)))))
		}
		return body
	}
	document := func(depth int) any {
		var value any
		for range depth {
			value = list(value)
		}
		return value
	}
	limited("filters", "Filter", not(63), "")
	limited("filters", "Filter", not(64), "deeper than 64")
	limited("values", "FilterValue", array(63), "")
	limited("values", "FilterValue", array(64), "deeper than 64")
	limited("values in a filter", "Filter", m(0, m(0, list(u(1)), 1, array(62))), "")
	limited("values in a filter", "Filter", m(0, m(0, list(u(1)), 1, array(63))), "deeper than 64")
	limited("expressions", "SelectExpr", sum(63), "")
	limited("expressions", "SelectExpr", sum(64), "deeper than 64")
	limited("operations inside of each other", "BatchRequest", nested(10), "")
	limited("operations inside of each other", "BatchRequest", nested(11), "deeper than 10")
	limited("documents", "LiteralDVal", document(64), "")
	limited("documents", "LiteralDVal", document(65), "deeper than 64")
	// An operand in a document is counted on its own.
	operand := m(9, m(0, m(1, m(0, "f", 1, list(array(62))))))
	limited("operands", "WriteDVal", list(msgpack.PackedExt{Type: 1, Value: operand}), "")
	limited("operands", "WriteDVal", list(msgpack.PackedExt{Type: 1, Value: m(9, m(0, m(1, m(0, "f", 1, list(array(63))))))}), "deeper than 64")
}

// A row that is not encoded yet is checked like its bytes.
func TestValuesThatAreNotEncodedYet(t *testing.T) {
	row := field(1, msgpack.PackedExt{Type: 1, Value: parameter})
	insert := func(row any) any { return m(0, "t", 2, list(row)) }
	if err := Check("InsertOp", insert(msgpack.Packed{Value: row})); err != nil {
		t.Error(err)
	}
	body := pack(t, insert(msgpack.Packed{Value: row}))
	if decoded, err := DecodeType("InsertOp", body); err != nil || string(pack(t, decoded)) != string(body) {
		t.Errorf("%x was read as %v, %v", body, decoded, err)
	}
	for _, wrong := range []any{
		msgpack.Packed{Value: list()},
		msgpack.Packed{Value: field(0, u(1))},
		msgpack.Packed{Value: field(1, msgpack.PackedExt{Type: 1, Value: u(0)})},
		msgpack.Packed{Value: field(1, msgpack.PackedExt{Type: 2, Value: list(u(0), u(1))})},
	} {
		reject(t, "InsertOp", insert(wrong), "InsertOp.values[0]")
	}
}

// The server passes on the bytes of a record as some client has written them.
func TestRecordsWithWideNumbers(t *testing.T) {
	wide := []byte{0xde, 0, 1, 0xc5, 0, 1, 5, 0xcf, 0, 0, 0, 0, 0, 0, 0, 7}
	if row, err := DecodeRecord(wide); err != nil || !reflect.DeepEqual(row, any(field(5, u(7)))) {
		t.Errorf("got %v, %v", row, err)
	}
	reply := m(22, m(0, wide))
	if decoded, err := DecodeType("QueryRecord", pack(t, reply)); err != nil || string(pack(t, decoded)) != string(pack(t, reply)) {
		t.Errorf("a whole row: %v, %v", decoded, err)
	}
	reject(t, "InsertRow", wide, "cannot be read")
	for _, wrong := range [][]byte{{0xc1}, {0x81, 1, 1}, {0x81, 0xc4, 1, 0, 1}, {0xd4, 3, 0}} {
		if row, err := DecodeRecord(wrong); err == nil {
			t.Errorf("%x was read as %v", wrong, row)
		}
	}
}

func TestMembersThatDependOnEachOther(t *testing.T) {
	scope := func(repo string) any { return list(repo, make([]byte, 16)) }
	selected := func(alias int) any { return m(1, m(0, list(u(1)), 1, u(alias))) }
	index := func(member int, value string) any {
		return m(0, "i", 1, "t", 2, list(list(u(1))), member, value)
	}
	fault := m(0, u(6))
	pending := func(through, blocking uint64) any { return m(1, m(0, through, 1, blocking, 2, u(0))) }
	for _, test := range []struct {
		typeName string
		value    any
		words    string
	}{
		{"Scopes", list(scope("a"), scope("b")), ""},
		{"Scopes", list(scope("a"), scope("a")), "Scopes[1]: a repository has two"},
		{"Scopes", list(list("a", []byte{1})), "16 bytes"},
		{"NestedBatch", m(0, u(1), 7, msgpack.Map{}), ""},
		{"NestedBatch", m(0, u(1), 7, msgpack.Map{}, 13, list(scope("a"))), "no scopes of its own"},
		{"FieldName", list(u(1)), ""},
		{"FieldName", list(u(1), u(2)), "one field"},
		{"ReturningField", list(u(1)), ""},
		{"ReturningField", m(1, nil), ""},
		{"ReturningField", list(u(1), u(2)), "one field"},
		{"ReturningField", m(0, u(1)), "can be returned"},
		{"InsertConflict", m(0, list(list(u(1)), list(u(2))), 1, u(0)), ""},
		{"InsertConflict", m(0, list(), 1, u(0)), "at least one target"},
		{"InsertConflict", m(0, list(list(u(1)), list(u(1))), 1, u(0)), "given twice"},
		{"Select", m(0, list(u(0))), ""},
		{"Select", m(0, list(selected(0), selected(1))), ""},
		{"Select", m(0, list(u(0), selected(1))), "stands alone"},
		{"Select", m(0, list(selected(0), selected(2))), "item 1 has the alias 1"},
		{"GroupBy", m(0, list(list(u(1)), list(u(2))), 2, list(u(5), u(6))), ""},
		{"GroupBy", m(0, list(list(u(1)), list(u(2))), 2, list(u(5))), "one output slot"},
		{"GroupBy", m(0, list(list(u(1)), list(u(2))), 2, list(u(5), u(5))), "same output slot"},
		{"FilterValue", call("pick", m(6, list(key, key))), ""},
		{"FilterValue", call("Omit", m(6, list())), ""},
		{"FilterValue", call("object", key), "the function object"},
		{"FilterValue", call("pick", m(6, list(key, u(0)))), "names fields"},
		{"FilterValue", call("pick"), "names fields"},
		{"FilterValue", call("pick", m(6, list()), m(6, list())), "names fields"},
		{"FilterValue", m(9, m(0, m(0, "HAS_KEY"))), "the function has_key"},
		{"FilterValue", call("has_key", key), ""},
		{"FilterValue", call("has_key", m(6, list(key))), "names fields"},
		{"FilterValue", call("value_nav", path), ""},
		{"FilterValue", call("exists", path), ""},
		{"FilterValue", call("exists", key), "names fields"},
		{"FilterValue", call("get_path", path), ""},
		{"FilterValue", call("get_path", m(6, list(key))), ""},
		{"FilterValue", call("get_path", key), "names fields"},
		{"FilterValue", call("lower", key), ""},
		{"CreateIndexOp", index(7, "whitespace"), ""},
		{"CreateIndexOp", index(7, "ngram3"), ""},
		{"CreateIndexOp", index(7, "stemmed_ru"), ""},
		{"CreateIndexOp", index(7, "ngram0"), "tokenizer"},
		{"CreateIndexOp", index(7, "ngram256"), "tokenizer"},
		{"CreateIndexOp", index(7, "stemmed_xx"), "tokenizer"},
		{"CreateIndexOp", index(7, "words"), "tokenizer"},
		{"CreateIndexOp", m(0, "i", 1, "t", 2, list(), 12, "euclid"), "vector metric"},
		{"TransactionInfo", m(0, u(1), 1, u(0), 7, true, 8, u(0)), ""},
		{"TransactionInfo", m(0, u(1), 1, u(0), 7, true, 8, pending(4, 5)), ""},
		{"TransactionInfo", m(0, u(1), 1, u(0), 7, true, 8, pending(4, 6)), "follows the visible one"},
		{"TransactionInfo", m(0, u(1), 1, u(0), 7, true, 8, pending(1<<64-1, 0)), "follows the visible one"},
		{"TransactionInfo", m(0, u(1), 1, u(0), 7, true), "a committed transaction"},
		{"TransactionInfo", m(0, u(1), 1, u(0), 2, fault, 7, true, 8, u(0)), "a committed transaction"},
		{"TransactionInfo", m(0, u(1), 1, u(1), 2, fault, 7, true), ""},
		{"TransactionInfo", m(0, u(1), 1, u(1), 7, true, 8, u(0)), "an aborted transaction"},
		{"TransactionInfo", m(0, u(1), 1, u(2), 6, u(9), 7, true), ""},
		{"TransactionInfo", m(0, u(1), 1, u(2), 7, true), "an indeterminate transaction"},
		{"TransactionInfo", m(0, u(1), 1, u(2), 2, fault, 6, u(9), 7, true), "an indeterminate transaction"},
		{"SubscribeGrant", m(0, true, 1, u(1), 2, u(1)), ""},
		{"SubscribeGrant", m(0, true, 1, u(1), 3, fault), ""},
		{"SubscribeGrant", m(0, true, 1, u(1)), "either its subscription"},
		{"SubscribeGrant", m(0, true, 1, u(1), 2, u(1), 3, fault), "either its subscription"},
		{"SubscribeGrant", m(0, false, 1, u(1), 2, u(1)), "the mark"},
		{"UnsubscribeGrant", m(0, false, 1, u(1)), "the mark"},
		{"SubscriptionPush", m(0, u(0), 1, u(1), 2, u(1), 3, []byte{1}), ""},
		{"SubscriptionPush", m(0, u(0), 1, u(1), 2, u(1)), "does not fit"},
		{"SubscriptionPush", m(0, u(0), 1, u(1), 2, u(1), 3, []byte{1}, 4, u(1)), "does not fit"},
		{"SubscriptionPush", m(0, u(1), 1, u(1), 2, u(1), 4, u(1)), ""},
		{"SubscriptionPush", m(0, u(1), 1, u(1), 2, u(1)), ""},
		{"SubscriptionPush", m(0, u(1), 1, u(1), 2, u(1), 3, []byte{1}), "does not fit"},
		{"SubscriptionPush", m(0, u(4), 1, u(1), 2, u(1), 4, u(1)), "does not fit"},
		{"SubscriptionRecord", m(0, "t", 1, u(0), 2, "k", 3, nil, 4, u(1), 5, u(1)), ""},
		{"SubscriptionRecord", m(0, "t", 1, u(1), 2, "k", 4, u(1), 5, u(1)), ""},
		{"SubscriptionRecord", m(0, "t", 1, u(1), 2, "k", 3, nil, 4, u(1), 5, u(1)), "has no value"},
		{"ListIndexesReceipt", m(0, u(2), 1, list()), "target of this list"},
		{"DictionaryEntries", list(list(u(1), "a"), list(u(3), "b")), ""},
		{"DictionaryEntries", list(list(u(3), "a"), list(u(3), "b")), "DictionaryEntries[1]: "},
		{"DictionaryEntries", list(list(u(1), "a"), list(u(3), "a")), "DictionaryEntries[1]: "},
		{"DictionaryEntries", list(list(u(1), "")), "DictionaryEntries[0]: "},
		{"DictionaryEntries", list(list(u(1), strings.Repeat("n", 256))), ""},
		{"DictionaryEntries", list(list(u(1), strings.Repeat("n", 257))), "1 to 256 bytes"},
		{"InternerTouchOp", m(0, "main", 1, list("a", strings.Repeat("n", 256)), 2, make([]byte, 16)), ""},
		{"InternerTouchOp", m(0, "main", 1, list(""), 2, make([]byte, 16)), "1 to 256 bytes"},
		{"InternerTouchOp", m(0, "main", 1, list(strings.Repeat("n", 257)), 2, make([]byte, 16)), "1 to 256 bytes"},
		{"InternerTouchOp", m(0, "main", 1, many(257, "n"), 2, make([]byte, 16)), "at most 256 names"},
		{"ChgrpOp", m(0, m(0, m(0, "app"))), "member 1 (group) is missing"},
		// No operation has this number, and none is about to get it.
		{"BatchOp", m(127, m()), "unknown variant 127"},
		{"BatchOp", m(95, m()), ""},
		{"RequestEnvelope", list(u(1), []byte{1}, nil, []byte{1}), "the role is not 0"},
		{"RequestEnvelope", list(u(0), []byte{1}, nil), "an array of 4"},
	} {
		if test.words == "" {
			accept(t, test.typeName, test.value)
		} else {
			reject(t, test.typeName, test.value, test.words)
		}
	}
}

// A refusal shows a text of the body only in part.
func TestRefusalsShowPartOfAText(t *testing.T) {
	shown := strings.Repeat("\u00e9", 64)
	index := func(number int, text string) any { return m(0, "i", 1, "t", 2, list(), number, text) }
	twice := func(key string) any { return msgpack.Map{{Key: key}, {Key: key}} }
	for _, test := range []struct {
		typeName, words string
		of              func(text string) any
	}{
		{"CreateIndexOp", `the tokenizer "%s" is not known`, func(text string) any { return index(7, text) }},
		{"CreateIndexOp", `the vector metric "%s" is not known`, func(text string) any { return index(12, text) }},
		{"CreateIndexOp", `the vector quantization "%s" is not known`, func(text string) any { return index(13, text) }},
		{"QueryValue", `the key "%s" is given twice`, twice},
		{"QueryValue", `QueryValue.%s: an extension`, func(text string) any {
			return msgpack.Map{{Key: text, Value: msgpack.Ext{Type: 1}}}
		}},
	} {
		reject(t, test.typeName, test.of(shown), fmt.Sprintf(test.words, shown))
		reject(t, test.typeName, test.of(shown+"n"), fmt.Sprintf(test.words, shown+"..."))
	}
}

// faultCases are read twice: as a fault inside of a reply, which is exact, and as the
// fault of an error reply, which may be newer than this module.
var faultCases = []struct {
	name          string
	fault         any
	exact, future bool
}{
	{"code", m(0, u(10)), true, true},
	{"path with its repository", m(0, u(6), 2, u(7), 3, list(u(1), u(2))), true, true},
	{"leaves", m(0, u(10), 10, list(m(0, u(6)), m(0, u(7)))), true, true},
	{"ambiguous output", m(0, u(13), 4, list(u(0)), 6, u(1)), true, true},
	{"unknown scope with its operation", m(0, u(106), 4, list(u(0))), true, true},
	{"new code", m(0, u(114), 2, "other", 10, u(1), 11, "later"), false, true},
	{"new member", m(0, u(10), 11, "later"), false, true},
	{"new member of a leaf", m(0, u(10), 10, list(m(0, u(6), 11, "later"))), false, true},
	{"new code of a leaf", m(0, u(10), 10, list(m(0, u(114), 11, "later"))), false, true},
	{"nothing", msgpack.Map{}, false, false},
	{"no map", u(10), false, false},
	{"named member", msgpack.Map{{Key: u(0), Value: u(10)}, {Key: "code", Value: u(10)}}, false, false},
	{"code of another type", m(0, int64(-1)), false, false},
	{"code twice", m(0, u(10), 0, u(6)), false, false},
	{"new member twice", m(0, u(10), 11, u(1), 11, u(1)), false, false},
	{"retired member", m(0, u(10), 1, nil), false, false},
	{"retired member of a new code", m(0, u(114), 1, nil), false, false},
	{"member of another type", m(0, u(10), 5, "row"), false, false},
	{"nil for a member", m(0, u(10), 5, nil), false, false},
	{"path without a repository", m(0, u(6), 3, list(u(1))), false, true},
	{"empty path", m(0, u(6), 2, u(7), 3, list()), false, false},
	{"path with field 0", m(0, u(6), 2, u(7), 3, list(u(0))), false, false},
	{"ambiguous output without its column", m(0, u(13), 4, list(u(0))), false, true},
	{"ambiguous output with a path", m(0, u(13), 2, u(7), 3, list(u(1)), 4, list(u(0)), 6, u(1)), false, true},
	{"column of another code", m(0, u(6), 6, u(1)), false, true},
	{"operation of another code", m(0, u(6), 4, list(u(0))), false, true},
	{"leaves that are no array", m(0, u(10), 10, u(1)), false, false},
	{"no leaves", m(0, u(10), 10, list()), false, false},
	{"too many leaves", m(0, u(10), 10, make([]any, maxLeafFaults+1)), false, false},
	{"leaves of a leaf", m(0, u(10), 10, list(m(0, u(6), 10, list(m(0, u(6)))))), false, false},
}

func TestFaults(t *testing.T) {
	for _, test := range faultCases {
		if err := Check("WireFault", test.fault); (err == nil) != test.exact {
			t.Errorf("%s: inside of a reply: %v", test.name, err)
		}
		if _, err := DecodeResponse(pack(t, m(14, test.fault))); (err == nil) != test.future {
			t.Errorf("%s: in an error reply: %v", test.name, err)
		}
		var fault *FaultError
		if err := InterpretFault(test.fault); errors.As(err, &fault) != test.future {
			t.Errorf("%s: InterpretFault: %v", test.name, err)
		}
	}
}

// What a newer server adds to a fault is not in the tree, and neither is a fault inside
// whose code says nothing here.
func TestCanonicalFault(t *testing.T) {
	leaf := m(0, u(114), 5, "row")
	for _, test := range []struct{ fault, want any }{
		{m(0, u(10), 11, "later", 10, list(leaf, m(0, u(6), 11, u(1)))), m(0, u(10), 10, list(m(0, u(6))))},
		{m(0, u(10), 10, list(leaf)), m(0, u(10))},
		{m(0, u(114), 2, "other"), m(0, u(114))},
	} {
		decoded, err := DecodeResponse(pack(t, m(14, test.fault)))
		if err != nil || string(pack(t, decoded)) != string(pack(t, m(14, test.want))) {
			t.Errorf("got %v, %v, want %v", decoded, err, test.want)
		}
	}
}

func TestInterpretFault(t *testing.T) {
	number := func(number uint64) *uint64 { return &number }
	for _, test := range []struct {
		payload any
		want    FaultError
	}{
		{m(0, u(114), 11, "later"), FaultError{Code: 114, Label: "unknown_fault(114)", Unknown: true, WriteOutcomeUnknown: true}},
		{m(0, u(15)), FaultError{Code: 15, Label: "tx_conflict"}},
		{m(0, u(43)), FaultError{Code: 43, Label: "exists"}},
		{
			m(0, u(6), 2, u(0), 3, list(u(5), u(6)), 4, list(u(1), u(0)), 5, u(7), 7, u(8), 8, u(9), 9, u(10), 10, list(m(0, u(92), 5, u(1)))),
			FaultError{
				Code: 6, Label: "validation", Repo: number(0), Path: []uint64{5, 6}, OpTrace: []uint64{1, 0},
				RowIndex: number(7), IterationIndex: number(8), GrammarMember: number(9), NumericLimit: number(10),
				Faults: []*FaultError{{Code: 92, Label: "too_long", RowIndex: number(1)}},
			},
		},
		{m(0, u(13), 4, list(), 6, u(2)), FaultError{Code: 13, Label: "ambiguous_output", OpTrace: []uint64{}, Column: number(2)}},
	} {
		err := InterpretFault(test.payload)
		var fault *FaultError
		if !errors.As(err, &fault) || !reflect.DeepEqual(*fault, test.want) || err.Error() != test.want.Label {
			t.Errorf("InterpretFault(%v) = %+v, want %+v", test.payload, err, test.want)
		}
	}
	if (*FaultError)(nil).Error() != "<nil>" {
		t.Error("a missing fault has a text")
	}
}

// After these codes a write may be applied. The list is that of the TypeScript client;
// the contract has no copy of it to compare with.
func TestUnknownOutcomes(t *testing.T) {
	want := map[string]bool{
		"wal_outcome_unknown": true, "wal_durability": true, "schema_migration_in_doubt": true, "internal": true,
		"timeout": true, "schema_migration_postcondition_failed": true,
	}
	for _, variant := range testCodec(t).num.fault.codes.Variants() {
		var fault *FaultError
		if err := InterpretFault(m(0, variant.Number)); !errors.As(err, &fault) {
			t.Errorf("%s: got %v", variant.Name, err)
			continue
		}
		if fault.WriteOutcomeUnknown != want[fault.Label] {
			t.Errorf("%s: the outcome of a write is unknown: %v", fault.Label, fault.WriteOutcomeUnknown)
		}
		delete(want, fault.Label)
	}
	if len(want) > 0 {
		t.Errorf("no code has the labels %v", want)
	}
}
