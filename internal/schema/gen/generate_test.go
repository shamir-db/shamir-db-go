package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The paths of main.go are those of the package above.
func fromSchema(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", filepath.FromSlash(path)))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestCommittedTablesAreThoseOfTheDictionary(t *testing.T) {
	got, err := generate(fromSchema(t, dictionaryPath), string(fromSchema(t, correctionsPath)))
	if err != nil {
		t.Fatal(err)
	}
	committed := strings.Split(string(fromSchema(t, tablesPath)), "\n")
	for index, line := range strings.Split(got, "\n") {
		if index >= len(committed) || committed[index] != line {
			t.Fatalf("data/tables.txt:%d is not what the generator writes, run go generate ./...\nwant %s", index+1, line)
		}
	}
	if got != strings.Join(committed, "\n") {
		t.Fatal("data/tables.txt has lines the generator does not write")
	}
}

const small = `{"types": {
	"Row": {"kind": "struct", "impl": "derived", "fields": [
		{"name": "id", "type": "u64", "serde": []},
		{"name": "note", "type": "Option<String>", "serde": [{"name": "default"}, {"name": "skip_serializing_if", "value": "Option::is_none"}]},
		{"name": "key", "type": "crate::RecordId", "serde": [{"name": "with", "value": "crate::wire::record_id_string"}]}
	]},
	"RecordId": {"kind": "newtype", "impl": "derived", "fields": [{"name": "0", "type": "[u8; 16]", "serde": []}]},
	"RecordIdText": {"kind": "newtype", "impl": "derived", "fields": [{"name": "0", "type": "String", "serde": []}]},
	"Mode": {"kind": "enum", "impl": "derived", "reserved": [3], "serde": [{"name": "tag", "value": "mode"}], "variants": [
		{"name": "On", "wire": "on", "shape": "unit", "serde": []},
		{"name": "Off", "id": 5, "wire": "off", "shape": "struct", "serde": [], "fields": [{"name": "why", "type": "Vec<Row>", "serde": []}]}
	]}
}}`

func TestGenerate(t *testing.T) {
	got, err := generate([]byte(small), `
: a reason
set Row 0 number u32
add Row 7 more Mode
retire Row 1
mark bare Mode
mark strict Mode::off
`)
	if err != nil {
		t.Fatal(err)
	}
	want := `# Generated from wire-dictionary.json and corrections.txt; DO NOT EDIT.
enum Mode tag=mode bare
- 0 on unit
- 5 off struct strict | 0 why Vec<Row>
newtype RecordId | 0 0 [u8;16]
newtype RecordIdText | 0 0 String
struct Row | 0 number u32 | 1 note tombstone | 2 key RecordIdText | 7 more Mode
`
	if got != want {
		t.Fatalf("got\n%s\nwant\n%s", got, want)
	}
}

// A correction the dictionary has caught up with, or that has lost its place,
// fails the generation, so that it does not stay.
func TestCorrectionsThatNoLongerApply(t *testing.T) {
	for name, test := range map[string]struct{ lines, words string }{
		"set to the same":         {": r\nset Row 0 id u64", "says the same"},
		"set without a member":    {": r\nset Row 9 id u64", "no member of this number"},
		"add a known number":      {": r\nadd Row 0 other u64", "says the same"},
		"add a known name":        {": r\nadd Row 9 id u64", "says the same"},
		"drop nothing":            {": r\ndrop Row 9", "says the same"},
		"the same form":           {": r\nform Mode tag=mode", "says the same"},
		"the same variant":        {": r\nvariant Mode - 0 on unit", "says the same"},
		"the same type":           {": r\ntype newtype RecordIdText | 0 0 String", "says the same"},
		"no such type":            {": r\nset Other 0 id u64", "no type Other"},
		"no such variant":         {": r\nset Mode::none 0 id u64", "no variant"},
		"a flag twice":            {": r\nmark bare Mode Mode", "already"},
		"a type named before":     {": r\nmark bare Mode\ntype enum Mode\n- 0 on unit", "earlier line"},
		"no reason":               {"set Row 0 number u32", "without a reason"},
		"the reason ended":        {": r\n\nset Row 0 number u32", "without a reason"},
		"an unknown word":         {": r\nmove Row 0 1", "no such line"},
		"a member of no type":     {": r\nset Row 0 id Strange", "no type Strange"},
		"a skipped type is used":  {": r\nskip Mode Row RecordIdText\ntype struct New | 0 a Mode", "no type Mode"},
		"flatten over a number":   {": r\nflatten Row Row 0", "there already"},
		"include a known variant": {": r\ninclude Mode Mode", "there already"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := generate([]byte(small), test.lines)
			if err == nil || !strings.Contains(err.Error(), test.words) {
				t.Fatalf("got %v, want a refusal with %q", err, test.words)
			}
		})
	}
}

// A form or a number that the dictionary gives up is not passed over.
func TestShapesAndReservedNumbersNeedADecision(t *testing.T) {
	const spare = ": the codec has forgotten it\nspare Row 4"
	for name, test := range map[string]struct {
		change [2]string
		lines  string
		words  string
	}{
		"shape of a type":              {[2]string{`"kind": "newtype", "impl": "derived", "fields": [{"name": "0", "type": "[u8; 16]"`, `"kind": "newtype", "impl": "derived", "wire_shape": {"as": "bin16"}, "fields": [{"name": "0", "type": "[u8; 16]"`}, "", `RecordId has the wire shape {"as": "bin16"}`},
		"shape of a type, plain":       {[2]string{`"Mode": {`, `"Mode": {"wire_shape": 1, `}, ": r\nplain Mode", "Mode has the wire shape"},
		"shape of a type, described":   {[2]string{`"Mode": {`, `"Mode": {"wire_shape": 1, `}, ": r\ntype enum Mode\n- 0 on unit", ""},
		"shape of a type, a rule":      {[2]string{`"Mode": {`, `"Mode": {"wire_shape": 1, `}, ": r\nrule Mode", ""},
		"shape of a type, retired":     {[2]string{`"Row": {`, `"Row": {"wire_shape": {"never": ["note"]}, `}, ": r\nretire Row 1", ""},
		"shape of a member":            {[2]string{`{"name": "id",`, `{"wire_shape": "text", "name": "id",`}, "", "Row 0 has the wire shape"},
		"shape of a member, retired":   {[2]string{`{"name": "id",`, `{"wire_shape": "text", "name": "id",`}, ": r\nretire Row 1", "Row 0 has the wire shape"},
		"shape of a member, set":       {[2]string{`{"name": "id",`, `{"wire_shape": "text", "name": "id",`}, ": r\nset Row 0 id String", ""},
		"shape of a variant":           {[2]string{`{"name": "On",`, `{"wire_shape": "text", "name": "On",`}, "", "Mode::on has the wire shape"},
		"shape of a variant, set":      {[2]string{`{"name": "On",`, `{"wire_shape": "text", "name": "On",`}, ": r\nvariant Mode - 0 on newtype | 0 0 bool", ""},
		"shape in a variant":           {[2]string{`{"name": "why",`, `{"wire_shape": "text", "name": "why",`}, "", "Mode::off 0 has the wire shape"},
		"reserved member":              {[2]string{`"Row": {`, `"Row": {"reserved": [4], `}, "", "Row: member 4 is reserved: say"},
		"reserved member, retired":     {[2]string{`"Row": {`, `"Row": {"reserved": [4], `}, ": r\nretire Row 4", ""},
		"reserved member, spared":      {[2]string{`"Row": {`, `"Row": {"reserved": [4], `}, spare, ""},
		"spared but not reserved":      {[2]string{`"Row": {`, `"Row": {"reserved": [5], `}, spare, "does not reserve 4"},
		"reserved member that is used": {[2]string{`"Row": {`, `"Row": {"reserved": [2], `}, "", "Row: member 2 is reserved and used"},
		"a fact that is new":           {[2]string{`"Row": {`, `"Row": {"bytes": 4, `}, "", `unknown field "bytes"`},
	} {
		t.Run(name, func(t *testing.T) {
			changed := strings.Replace(small, test.change[0], test.change[1], 1)
			if changed == small {
				t.Fatal("the change does not apply")
			}
			_, err := generate([]byte(changed), test.lines)
			if test.words == "" && err != nil {
				t.Fatal(err)
			}
			if test.words != "" && (err == nil || !strings.Contains(err.Error(), test.words)) {
				t.Fatalf("got %v, want a refusal with %q", err, test.words)
			}
		})
	}
}

// Whoever writes a codec by hand has to say what it does.
func TestHandWrittenTypesNeedADecision(t *testing.T) {
	hand := strings.Replace(small, `"Row": {"kind": "struct", "impl": "derived"`, `"Row": {"kind": "struct", "impl": "hand_written"`, 1)
	if _, err := generate([]byte(hand), ""); err == nil || !strings.Contains(err.Error(), "Row has a hand-written codec") {
		t.Fatalf("got %v", err)
	}
	if _, err := generate([]byte(hand), ": it does what the dictionary says\nplain Row"); err != nil {
		t.Fatal(err)
	}
}

func TestDictionariesThatAreRefused(t *testing.T) {
	for name, change := range map[string][2]string{
		"an unknown adapter":      {"crate::wire::record_id_string", "some_new_wire"},
		"an adapter out of place": {"crate::RecordId", "String"},
		"a reserved number":       {`"reserved": [3]`, `"reserved": [5]`},
		"a number twice":          {`"id": 5`, `"id": 0`},
		"no types":                {`"types"`, `"other"`},
	} {
		t.Run(name, func(t *testing.T) {
			changed := strings.Replace(small, change[0], change[1], 1)
			if changed == small {
				t.Fatal("the change does not apply")
			}
			if text, err := generate([]byte(changed), ""); err == nil {
				t.Fatalf("accepted:\n%s", text)
			}
		})
	}
}
