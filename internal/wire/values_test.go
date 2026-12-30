package wire

import (
	"errors"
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
		{"u8", u(256), "up to 255, found 256"},
		{"u8", int64(-1), "up to 255, found -1"},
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
	{"path without a repository", m(0, u(6), 3, list(u(1))), false, false},
	{"empty path", m(0, u(6), 2, u(7), 3, list()), false, false},
	{"path with field 0", m(0, u(6), 2, u(7), 3, list(u(0))), false, false},
	{"ambiguous output without its column", m(0, u(13), 4, list(u(0))), false, false},
	{"ambiguous output with a path", m(0, u(13), 2, u(7), 3, list(u(1)), 4, list(u(0)), 6, u(1)), false, false},
	{"column of another code", m(0, u(6), 6, u(1)), false, false},
	{"operation of another code", m(0, u(6), 4, list(u(0))), false, false},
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

// What a newer server adds to a fault is not in the tree.
func TestCanonicalFault(t *testing.T) {
	reply := m(14, m(0, u(10), 11, "later", 10, list(m(0, u(114), 5, "row"), m(0, u(6), 11, u(1)))))
	want := m(14, m(0, u(10), 10, list(m(0, u(114)), m(0, u(6)))))
	decoded, err := DecodeResponse(pack(t, reply))
	if err != nil || string(pack(t, decoded)) != string(pack(t, want)) {
		t.Errorf("got %v, %v, want %v", decoded, err, want)
	}
}

func TestInterpretFault(t *testing.T) {
	for _, test := range []struct {
		payload any
		want    FaultError
		text    string
	}{
		{m(0, u(114), 11, "later"), FaultError{Code: 114, Unknown: true, WriteOutcomeUnknown: true}, "unknown_fault(114)"},
		{m(0, u(10)), FaultError{Code: 10}, "fault(10)"},
	} {
		err := InterpretFault(test.payload)
		var fault *FaultError
		if !errors.As(err, &fault) || *fault != test.want || err.Error() != test.text {
			t.Errorf("InterpretFault(%v) = %#v, want %#v", test.payload, err, test.want)
		}
	}
	if (*FaultError)(nil).Error() != "<nil>" {
		t.Error("a missing fault has a text")
	}
}
