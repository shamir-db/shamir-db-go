package main

import "testing"

// described has every word of a `wire_shape` that the generator reads itself.
const described = `{"types": {
	"Row": {"kind": "struct", "impl": "derived", "fields": [
		{"name": "size", "type": "u64", "serde": [{"name": "default", "value": "default_size"}], "default_value": 50},
		{"name": "note", "type": "Option<String>", "serde": [{"name": "default", "value": "no_note"}]},
		{"name": "key", "type": "crate::RecordId", "serde": [{"name": "with", "value": "some_new_wire"}], "wire_shape": {"as": "text<RecordId>"}},
		{"name": "wait", "type": "Option<NonZeroU64>", "serde": [{"name": "with", "value": "nonzero"}], "wire_shape": {"as": "Option<text<NonZeroU64>>"}},
		{"name": "mode", "type": "Mode", "serde": [{"name": "default"}, {"name": "skip_serializing_if", "value": "Mode::is_on"}], "default_value": 0},
		{"name": "inner", "type": "Vec<u8>", "serde": [{"name": "with", "value": "serde_bytes"}]},
		{"name": "sum", "type": "[u8; 32]", "serde": [{"name": "with", "value": "serde_bytes"}]},
		{"name": "bits", "type": "Vec<u8>", "serde": [{"name": "with", "value": "some_bin"}]},
		{"name": "packed", "type": "Vec<Vec<u8>>", "serde": [], "wire_shape": {"as": "Vec<bin>"}},
		{"name": "half", "type": "[u8; 16]", "serde": [], "wire_shape": {"as": "bin16"}},
		{"name": "set", "type": "DVal", "serde": []},
		{"name": "sets", "type": "Vec<ByteBuf>", "serde": [], "wire_shape": {"as": "Vec<bin<DVal>>"}},
		{"name": "literal", "type": "Option<DVal>", "serde": []}
	]},
	"RecordId": {"kind": "newtype", "impl": "derived", "wire_shape": {"as": "bin16"}, "fields": [{"name": "0", "type": "[u8; 16]", "serde": []}]},
	"Mode": {"kind": "enum", "impl": "derived", "wire_shape": {"only_in": {"Off": ["Row.mode", "Mode::Off.why"]}}, "variants": [
		{"name": "On", "wire": "on", "shape": "unit", "serde": []},
		{"name": "Off", "wire": "off", "shape": "struct", "serde": [], "fields": [
			{"name": "why", "type": "Option<Mode>", "serde": []},
			{"name": "full", "type": "DVal", "serde": [], "wire_shape": {"as": "bin<DVal>"}},
			{"name": "part", "type": "DVal", "serde": []},
			{"name": "one", "type": "DVal", "serde": []}
		]}
	]},
	"DVal": {"kind": "enum", "impl": "hand_written", "variants": [], "wire_shape": {
		"bare": {"Null": "nil", "Int": ["i64", "u64"], "Executable": "ext1<Filter>"},
		"only_in": {
			"Executable": ["Row.set", "Row.sets"],
			"ReflectiveKey": ["Mode::Off.full", "Mode::Off.part", "Mode::Off.one"],
			"Map": ["Row.set", "Row.sets", "Row.literal", "Mode::Off.full", "Mode::Off.part"]
		}
	}}
}}`

const documentRules = `
: values without a tag
rule DVal WriteDVal InsertRow RowDVal RowMap LiteralDVal RowScalar RecordIdText
`

// What a shape says of one value is written without a line of corrections.txt.
func TestDescribedDictionary(t *testing.T) {
	got, err := generate([]byte(described), documentRules)
	if err != nil {
		t.Fatal(err)
	}
	want := `# Generated from wire-dictionary.json and corrections.txt; DO NOT EDIT.
rule DVal
rule InsertRow
rule LiteralDVal
enum Mode
- 0 on unit
- 1 off struct | 0 why Option<Mode> | 1 full RowMap | 2 part RowDVal | 3 one RowScalar
newtype RecordId | 0 0 Bin<16>
rule RecordIdText
struct Row | 0 size u64 value=50 | 1 note Option<String> default | 2 key RecordIdText | 3 wait Option<NonZeroText> required | 4 mode Mode value=0;skip=Mode::is_on | 5 inner Vec<u8> | 6 sum Bin<32> | 7 bits ByteSeq | 8 packed Vec<Vec<u8>> | 9 half Bin<16> | 10 set WriteDVal | 11 sets Vec<InsertRow> | 12 literal Option<LiteralDVal>
rule RowDVal
rule RowMap
rule RowScalar
rule WriteDVal
`
	if got != want {
		t.Fatalf("got\n%s\nwant\n%s", got, want)
	}
}

// What a shape says beyond that needs a line, and `retire` answers only that a member is gone.
func TestShapesNeedADecision(t *testing.T) {
	const (
		row  = `"Row": {`
		mode = `"kind": "enum", "impl": "derived"`
		note = `{"name": "note",`
		id   = `{"name": "id",`
	)
	checkChanges(t, small, map[string]change{
		"no shape":                  {row, `"Row": {"wire_shape": 1, `, "", "cannot unmarshal number"},
		"an unknown word":           {row, `"Row": {"wire_shape": {"packed": true}, `, "", `unknown field "packed"`},
		"a type":                    {mode, mode + `, "wire_shape": {"tagged": "payload"}`, "", `Mode has the wire shape {"tagged": "payload"}`},
		"a type, plain":             {mode, mode + `, "wire_shape": {"tagged": "payload"}`, ": r\nplain Mode", "Mode has the wire shape"},
		"a type, described":         {mode, mode + `, "wire_shape": {"tagged": "payload"}`, ": r\ntype enum Mode pair\n- 0 on newtype | 0 0 bool", ""},
		"a type, a rule":            {mode, mode + `, "wire_shape": {"tagged": "payload"}`, ": r\nrule Mode", ""},
		"a type, one member":        {row, `"Row": {"wire_shape": {"one_of": ["u64", "String"]}, `, ": r\nretire Row 1\nset Row 0 id String", "Row has the wire shape"},
		"a type of a foreign word":  {row, `"Row": {"wire_shape": {"as": "ext1<RecordId>"}, `, "", "Row has the wire shape"},
		"bare":                      {mode, mode + `, "wire_shape": {"bare": {"On": ["nil", "bool"]}}`, "", "Mode has the wire shape"},
		"never":                     {row, `"Row": {"wire_shape": {"never": ["note"]}, `, "", "but note is still in the tables"},
		"never, retired":            {row, `"Row": {"wire_shape": {"never": ["note"]}, `, ": r\nretire Row 1", ""},
		"never, dropped":            {row, `"Row": {"wire_shape": {"never": ["note", "other"]}, `, ": r\ndrop Row 1", ""},
		"never, one of two":         {row, `"Row": {"wire_shape": {"never": ["note", "id"]}, `, ": r\nretire Row 1", "but id is still in the tables"},
		"never, under another name": {row, `"Row": {"wire_shape": {"never": ["id"]}, `, ": r\nset Row 0 number u64", "but id is still in the tables"},
		"never, a new member":       {row, `"Row": {"wire_shape": {"never": ["more"]}, `, ": r\nadd Row 9 more u64", "but more is still in the tables"},
		"never and more":            {row, `"Row": {"wire_shape": {"never": ["note"], "one_of": ["u64"]}, `, ": r\nretire Row 1", "Row has the wire shape"},
		"never a variant":           {mode, mode + `, "wire_shape": {"never": ["Off"]}`, "", "but Off is still in the tables"},
		"never a variant, gone":     {mode, mode + `, "wire_shape": {"never": ["Direct"]}`, "", ""},
		"a member":                  {id, `{"wire_shape": {"as": "ext2<u64>"}, "name": "id",`, "", "Row 0 has the wire shape"},
		"a member, another retired": {id, `{"wire_shape": {"as": "ext2<u64>"}, "name": "id",`, ": r\nretire Row 1", "Row 0 has the wire shape"},
		"a member, set":             {id, `{"wire_shape": {"as": "ext2<u64>"}, "name": "id",`, ": r\nset Row 0 id String", ""},
		"a flat member":             {note, `{"wire_shape": {"flatten": 4}, "name": "note",`, "", "Row 1 has the wire shape"},
		"a flat member, dropped":    {note, `{"wire_shape": {"flatten": 4}, "name": "note",`, ": r\ndrop Row 1", ""},
		"a member like a type":      {id, `{"wire_shape": {"never": ["id"]}, "name": "id",`, "", "a member has no wire shape"},
		"in a variant":              {`{"name": "why",`, `{"wire_shape": {"as": "nil"}, "name": "why",`, "", "Mode::off 0 has the wire shape"},
		"in a renamed variant":      {`{"name": "why",`, `{"wire_shape": {"as": "nil"}, "name": "why",`, ": r\nvariant Mode - 5 out unit", ""},
		"a variant":                 {`{"name": "On",`, `{"wire_shape": {"as": "nil"}, "name": "On",`, "", `unknown field "wire_shape"`},
	})
}

// An enum may have variants that only some places take.
func TestPlacesNeedADecision(t *testing.T) {
	const why = `["Row.mode", "Mode::Off.why"]`
	checkChanges(t, described, map[string]change{
		"a member":            {why, `["Mode::Off.why"]`, documentRules, "Row.mode takes no Off"},
		"a member, set":       {why, `["Mode::Off.why"]`, documentRules + "set Row 4 mode u8", ""},
		"a member, dropped":   {why, `["Mode::Off.why"]`, documentRules + "drop Row 4", ""},
		"in a variant":        {why, `["Row.mode"]`, documentRules, "Mode::Off.why takes no Off"},
		"in a variant, set":   {why, `["Row.mode"]`, documentRules + "set Mode::off 0 why Option<u8>", ""},
		"a variant, set":      {why, `["Row.mode"]`, documentRules + "variant Mode - 1 off newtype | 0 0 bool", ""},
		"a type":              {why, `[]`, documentRules + "type enum Mode\n- 0 on unit\n- 1 out unit", "Row.mode takes no Off"},
		"a type without it":   {why, `[]`, documentRules + "type enum Mode\n- 0 on unit", ""},
		"a value of no rule":  {`"Row.literal", `, ``, documentRules, "Row.literal takes no Executable"},
		"packed, of no rule":  {`["Row.set", "Row.sets"]`, `["Row.set"]`, documentRules, "Row 11 has the wire shape"},
		"a default of nobody": {`"default_value": 50`, `"default_value": "a b"`, documentRules, "cannot write the default"},
		"a value, no default": {`"type": "DVal", "serde": []},`, `"type": "DVal", "serde": [], "default_value": 0},`, documentRules, "without a `default`"},
	})
}
