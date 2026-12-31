package schema

import (
	"reflect"
	"strings"
	"testing"

	"github.com/shamir-db/shamir-db-go/internal/msgpack"
)

func load(t *testing.T) *Tables {
	t.Helper()
	tables, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	return tables
}

func TestTablesOfTheModule(t *testing.T) {
	tables := load(t)
	for name, variants := range map[string]int{"DbRequest": 27, "DbResponse": 34, "BatchOp": 94, "Filter": 27, "FilterValue": 17, "TypedReplyDto": 20, "QueryRecord": 23} {
		typ := tables.Type(name)
		if typ == nil || typ.Kind != KindEnum {
			t.Fatalf("%s is no enum of the tables", name)
		}
		if len(typ.Variants()) != variants {
			t.Errorf("%s has %d variants, want %d", name, len(typ.Variants()), variants)
		}
	}
	for index, typ := range tables.All() {
		if typ.Index != index || tables.Type(typ.Name) != typ {
			t.Errorf("%s is not found where it says", typ.Name)
		}
	}
}

// A pair is the map {0: kind, 1: payload}.
func TestPayloadOfAPair(t *testing.T) {
	typ := load(t).Type("RepoReceiptDto")
	for _, variant := range typ.Variants() {
		payload := variant.Members.At(1)
		if !typ.Form.Pair || payload == nil || payload.Name != variant.Name || variant.Members.At(0) != nil {
			t.Errorf("%s has no payload in member 1", variant.Name)
		}
	}
}

// Where the dictionary was wrong the tables say what the codec does.
func TestCorrectedNumbers(t *testing.T) {
	find := NewFinder(load(t))
	for name, pair := range map[string][2]uint64{
		"scopes of a cursor":       {find.VariantMember("DbRequest", "create_cursor", "scopes"), 4},
		"scopes of a point read":   {find.VariantMember("DbRequest", "get_record", "scopes"), 4},
		"scopes of a batch":        {find.Member("BatchRequest", "scopes"), 13},
		"fault of a wait":          {find.VariantMember("DbResponse", "as_of_visibility_timeout", "fault"), 0},
		"count step":               {find.Variant("NavStep", "Count"), 3},
		"nested result step":       {find.Variant("NavStep", "NestedResult"), 6},
		"event of a subscription":  {find.Variant("FilterValue", "Reactive"), 16},
		"flat foreign key":         {find.Member("FieldRuleDto", "foreign_key"), 17},
		"status of a subscription": {find.Variant("TypedReplyDto", "replication_status"), 8},
		"projected row":            {find.Variant("QueryRecord", "projection"), 23},
	} {
		if pair[0] != pair[1] {
			t.Errorf("%s has the number %d, want %d", name, pair[0], pair[1])
		}
	}
	if err := find.Err(); err != nil {
		t.Error(err)
	}
}

func TestDefaultsAndSkippedValues(t *testing.T) {
	tables := load(t)
	member := func(typeName, name string) *Member {
		found := tables.Type(typeName).Members.Named(name)
		if found == nil {
			t.Fatalf("%s has no member %s", typeName, name)
		}
		return found
	}
	for _, test := range []struct {
		typeName, name string
		value          any
		skipped        bool
	}{
		{"ReadQuery", "pagination", uint64(3), true},
		{"ReadQuery", "temporal", uint64(0), true},
		{"ReadQuery", "explain", false, true},
		{"OrderByItem", "direction", uint64(0), false},
		{"UpdateSelect", "return_mode", uint64(1), false},
		{"CreateTableOp", "repo", "main", false},
		{"BatchRequest", "return_all", false, false},
		{"QueryEntry", "return_result", true, false},
		{"BatchLimits", "max_queries", uint64(50), false},
		{"ForeignKeyDto", "on_delete", uint64(0), true},
		{"SubscriptionSource", "events", uint64(0), false},
	} {
		found := member(test.typeName, test.name)
		if found.Default == nil || found.Default.Value != test.value {
			t.Errorf("%s.%s: default %+v, want %v", test.typeName, test.name, found.Default, test.value)
		}
		if found.Skipped(test.value) != test.skipped {
			t.Errorf("%s.%s: Skipped(%v) is not %v", test.typeName, test.name, test.value, test.skipped)
		}
	}
	if !member("InsertOp", "values").Skipped([]any{}) || member("InsertOp", "values").Skipped([]any{nil}) {
		t.Error("rows are left out when there are none, and only then")
	}
	if !member("SubBatchOp", "bind").Skipped(msgpack.Map{}) || member("SubBatchOp", "bind").Skipped(nil) {
		t.Error("bindings are left out when there are none, and only then")
	}
	limits, ok := member("BatchRequest", "limits").Default.Value.(msgpack.Map)
	if !ok || len(limits) != 10 || limits[3] != (msgpack.Entry{Key: uint64(3), Value: uint64(10 << 20)}) {
		t.Errorf("the default of the limits is a struct, not %v", limits)
	}
	if everything, ok := member("ReadQuery", "select").Default.Value.(msgpack.Map); !ok || len(everything) != 2 {
		t.Error("a read without a selection selects everything")
	}
	if found := member("OrderByItem", "direction"); found.Optional {
		t.Error("the direction has a default, but the wire needs it")
	}
	if found := member("InsertOp", "values"); !found.Optional || found.Default != nil {
		t.Error("the wire may lack the rows, a named request may not")
	}
	for typeName, number := range map[string]uint64{"BatchResponse": 6, "SubscriptionSource": 3} {
		members := tables.Type(typeName).Members
		if retired := members.At(number); retired == nil || !retired.Retired || members.Named(retired.Name) != nil {
			t.Errorf("%s: a retired member is found by its number only", typeName)
		}
	}
}

// `value=` is the value of the wire, whatever function the server has for it.
func TestWrittenDefaults(t *testing.T) {
	tables, err := parse(`enum Mode
- 0 on unit
- 4 off unit
- 5 at newtype | 0 0 u64
newtype Label | 0 0 String
struct Row | 0 deep Inner value={"2":[4,0],"0":true} | 1 size u32 value=4294967295 | 2 name Label value="main" | 3 mode Mode value=4;skip=Mode::is_off | 4 note Option<bool> value=true | 5 none Option<bool> value=null;required
struct Inner | 0 flag bool | 1 gone tombstone | 2 modes Vec<Mode> | 3 left bool default
`)
	if err != nil {
		t.Fatal(err)
	}
	row := tables.Type("Row").Members
	inner := msgpack.Map{{Key: uint64(0), Value: true}, {Key: uint64(2), Value: []any{uint64(4), uint64(0)}}}
	for name, want := range map[string]any{
		"deep": inner, "size": uint64(1<<32 - 1), "name": "main", "mode": uint64(4), "note": true, "none": nil,
	} {
		found := row.Named(name)
		if found.Default == nil || !reflect.DeepEqual(found.Default.Value, want) || found.Optional != (name != "none") {
			t.Errorf("%s: got %+v, want %v", name, found.Default, want)
		}
	}
	mode := row.Named("mode")
	if !mode.Skipped(uint64(4)) || mode.Skipped(uint64(0)) || mode.Skipped(msgpack.Map{{Key: uint64(5), Value: uint64(4)}}) {
		t.Error("only the default is left out")
	}
	for text, words := range map[string]string{
		"0 a u8 value=":                           "no JSON",
		"0 a u8 value=1x":                         "no JSON",
		"0 a u8 value=256":                        "no value of the type",
		"0 a u8 value=-1":                         "no value of the type",
		"0 a u8 value=true":                       "no value of the type",
		"0 a u8 value=null":                       "no value of the type",
		"0 a bool value=0":                        "no value of the type",
		"0 a String value=[]":                     "no value of the type",
		"0 a f64 value=1":                         "no value of the type",
		"0 a Vec<u8> value=[1]":                   "no value of the type",
		"0 a Vec<u16> value=[1,\"x\"]":            "no value of the type",
		"0 a Mode value=2":                        "no value of the type",
		"0 a Mode value=1":                        "no value of the type",
		"0 a Inner value={}":                      "has no member flag",
		"0 a Inner value={\"0\":1}":               "no value of the type",
		"0 a Inner value={\"0\":true,\"2\":true}": "that Inner has not",
		"0 a Mode skip=Mode::is_on":               "predicate",
		"0 a u8 value=0;skip=Mode::is_on":         "predicate",
	} {
		_, err := parse("struct Row | " + text + "\nstruct Inner | 0 flag bool | 1 gone tombstone\nenum Mode\n- 0 on unit\n- 1 at newtype | 0 0 u64")
		if err == nil || !strings.Contains(err.Error(), words) {
			t.Errorf("%q: got %v, want a refusal with %q", text, err, words)
		}
	}
}

func TestTypeExpressions(t *testing.T) {
	tables := &Tables{byName: map[string]*Type{"Row": {Name: "Row"}}}
	ref, err := tables.Ref("Option<TMap<u32,Vec<([u8;16],Box<Row>)>>>")
	if err != nil {
		t.Fatal(err)
	}
	table := ref.Item()
	if ref.Op != OpOption || table.Op != OpMap || table.Args[0].Max != 1<<32-1 || table.Args[1].Op != OpList {
		t.Fatalf("not the expression: %+v", ref)
	}
	pair := table.Args[1].Item()
	if pair.Op != OpTuple || pair.Args[0].Op != OpByteArray || pair.Args[0].Len != 16 || !pair.Args[1].Is("Row") {
		t.Fatalf("not the pair: %+v", pair)
	}
	for text, op := range map[string]Op{"Vec<u8>": OpBytes, "Bin<16>": OpFixedBytes, "[String;3]": OpFixed, "[u8;32]": OpByteArray, "usize": OpUnsigned} {
		if ref, err := tables.Ref(text); err != nil || ref.Op != op {
			t.Errorf("%s: %+v, %v", text, ref, err)
		}
	}
	for _, text := range []string{"", "Other", "Vec<", "Vec<u8", "Vec<u8,u8>", "Map<u8>", "[u8]", "[u8;x]", "Bin<x>", "Option<Other>", "(u8,Other)", "tombstone"} {
		if _, err := tables.Ref(text); err == nil {
			t.Errorf("%q was read", text)
		}
	}
}

func TestTablesThatAreRefused(t *testing.T) {
	for text, words := range map[string]string{
		"thing Row":                                            "no kind",
		"struct":                                               "a kind and a name",
		"struct Row loud":                                      "not known",
		"struct Row | 0 a u8 | 0 b u8":                         "given twice",
		"struct Row | x a u8":                                  "invalid syntax",
		"struct Row | 5000 a u8":                               "too large",
		"struct Row | 0 a":                                     "a number, a name and a type",
		"struct Row | 0 a u8 loud":                             "not known",
		"struct Row | 0 a u8 default=other":                    "not known",
		"struct Row | 0 a u8 optional=yes":                     "not known",
		"struct Row | 0 a u8 value":                            "has no value",
		"struct Row | 0 a u8 skip=Other::is_none":              "not known",
		"struct Row | 0 a Row default":                         "no default",
		"struct Row | 0 a Mode default\nenum Mode\n- 0 a unit": "no default",
		"struct Row | 0 a f64 default":                         "no default",
		"struct Row | 0 a Other":                               "no type",
		"struct Row\nstruct Row":                               "given twice",
		"newtype Row":                                          "one member",
		"- 0 a unit":                                           "without its enum",
		"enum Row\n- 0 a":                                      "a number, a name and a shape",
		"enum Row\n- 0 a round":                                "no shape",
		"enum Row\n- 0 a newtype":                              "one member",
		"enum Row\n- 0 a unit\n- 0 b unit":                     "given twice",
		"enum Row\n- 0 a unit\n- 1 a unit":                     "given twice",
		"enum Row pair\n- 0 a unit":                            "one member",
		"enum Row\nstruct Other\n- 0 a unit":                   "without its enum",
		"envelope Row":                                         "role",
		"envelope Row 0 | Other":                               "no type",
	} {
		_, err := parse(text)
		if err == nil || !strings.Contains(err.Error(), words) {
			t.Errorf("%q: got %v, want a refusal with %q", text, err, words)
		}
	}
}

func TestFinderNamesWhatIsMissing(t *testing.T) {
	find := NewFinder(load(t))
	find.Member("ReadQuery", "limit")
	find.Variant("Nothing", "at_all")
	find.VariantMember("SelectItem", "field", "label")
	if find.Type("Something") == nil || find.Type("Select").Name != "Select" {
		t.Error("a type is never nil")
	}
	err := find.Err()
	for _, words := range []string{"Something", "ReadQuery.limit", "Nothing::at_all", "SelectItem::field.label"} {
		if err == nil || !strings.Contains(err.Error(), words) {
			t.Errorf("%v does not name %s", err, words)
		}
	}
}
