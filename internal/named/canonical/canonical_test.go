package canonical

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/shamir-db/shamir-db-go/internal/named/tree"
	"github.com/shamir-db/shamir-db-go/value"
)

// steps reads operations in their named form.
func steps(t *testing.T, texts ...string) []value.Object {
	t.Helper()
	operations := make([]value.Object, len(texts))
	for i, text := range texts {
		node, err := tree.Parse([]byte(text))
		if err != nil {
			t.Fatalf("%v in %s", err, text)
		}
		operations[i] = node.(value.Object)
	}
	return operations
}

// everyStep has each operation once, with what the server repository says of its first
// shared vector.
func everyStep(t *testing.T) Migration {
	return Migration{ID: "id", Ordinal: 1, Name: "n", Steps: steps(t,
		`{"create_table": "t", "repo": "main"}`,
		`{"drop_table": "t", "repo": "main", "if_exists": true}`,
		`{"rename_table": "t", "to": "u"}`,
		`{"create_index": "ix", "table": "t", "fields": [["a"]], "unique": false, "sorted": false, "repo": "main", "index_type": "fts", "fts_tokenizer": "whitespace"}`,
		`{"drop_index": "ix", "table": "t", "if_exists": true}`,
		`{"rename_index": "ix", "to": "iy", "table": "t"}`,
		`{"set_table_schema": "t", "repo": "main", "schema": []}`,
		`{"add_schema_rule": "t", "repo": "main", "rule": {"path": ["a"], "type": "f64", "min": {"$f64": "1"}, "max": {"$f64": "-0"}}}`,
		`{"remove_schema_rule": "t", "repo": "main", "path": ["a"]}`,
		`{"create_function": "f", "source": "fn f() {}"}`,
		`{"drop_function": "f", "if_exists": true}`,
		`{"rename_function": "f", "to": "g"}`,
		`{"check_function": {"source": "fn f() {}"}}`,
		`{"alter_function": "f", "optimize": "never"}`,
		`{"create_validator": "v", "source": "fn validate() {}", "replace": false}`,
		`{"drop_validator": "v", "if_exists": true}`,
		`{"rename_validator": "v", "to": "w"}`,
		`{"bind_validator": "v", "db": "db", "repo": "main", "table": "t", "ops": ["insert", "update"], "priority": 1500}`,
		`{"unbind_validator": "v", "db": "db", "table": "t"}`,
	)}
}

// The checksums are those of the server repository: the first five of
// schema_migration_canonical_vectors.json, the others of canonical_tests.rs beside
// canonical/body.rs.
func TestChecksum(t *testing.T) {
	oldDefaults := Migration{ID: "old-001", Ordinal: 1, Name: "old defaults", Steps: steps(t,
		`{"create_table": "old_items", "repo": "main", "schema": [
			{"path": ["title"], "type": "string", "default": "untitled"},
			{"path": ["blob"], "type": "bin", "default": {"$bin": "AQID"}}
		]}`,
		`{"add_schema_rule": "old_items", "repo": "main", "rule": {"path": ["tags"], "type": "list", "default": ["new", "draft"]}}`,
	)}
	oldConstraints := Migration{ID: "old-001", Ordinal: 1, Name: "old defaults", Steps: steps(t,
		`{"create_table": "old_child", "repo": "main", "schema": [
			{"path": ["parent_id"], "type": "int", "foreign_key": {"ref_table": "old_parent", "ref_field": "id", "on_delete": "cascade"}},
			{"path": ["code"], "type": "string", "unique": true},
			{"path": ["state"], "type": "string", "one_of": ["open", "closed"], "default": "open"},
			{"path": ["extra"], "type": "map", "one_of": [{"b": 1, "a": [true]}]}
		]}`,
	)}
	for _, row := range []struct {
		name      string
		migration Migration
		form      Form
		want      string
	}{
		{"every step", everyStep(t), Current, "fcfcbe95d320ddcde662c4fb23d505e2e8db0d33121b747a14c96c9ba7ef913a"},
		{"dependencies in another order", Migration{
			ID: "dep-order", Ordinal: 1, Name: "dependency sort",
			Dependencies: []Dependency{{Function: "zeta_fn", On: []string{"b_dep", "a_dep"}}, {Function: "alpha_fn", On: []string{"solo"}}},
			Steps: steps(t,
				`{"create_function": "zeta_fn", "source": "fn zeta_fn() {}", "replace": false}`,
				`{"create_validator": "alpha_v", "source": "fn alpha_v() {}", "replace": false}`,
			),
		}, Current, "0ed3e8d46b65c639740c361e24eae5e40ab30ea43d5a5dc2eb8c0d29785fe4b3"},
		{"optional members", Migration{ID: "optional-fields", Ordinal: 1, Name: "optional fields", Steps: steps(t,
			`{"create_table": "opts_t", "repo": "main", "if_not_exists": true, "retention": {"max_age_secs": 3600, "min_count": 10}}`,
			`{"create_function": "opts_f", "source": "fn opts_f() {}", "replace": true, "visibility": "public", "optimize": "now"}`,
			`{"set_table_schema": "opts_t", "repo": "main", "schema": [], "expected_version": 7}`,
			`{"bind_validator": "opts_v", "db": "db", "table": "opts_t", "repo": "main", "ops": ["delete", "upsert"], "priority": 2000}`,
			`{"drop_table": "opts_t", "repo": "main"}`,
		)}, Current, "b2968119a401717867a115075c3e4c10ac25f0c39b7563fa58cad07d0d4f25b6"},
		{"first of two", Migration{ID: "order-a", Ordinal: 1, Name: "order first", Steps: steps(t,
			`{"rename_table": "oa", "to": "ob", "repo": "main"}`,
			`{"rename_function": "oa_f", "to": "oa_g"}`,
			`{"unbind_validator": "oa_v", "db": "db", "table": "oa_t", "repo": "main"}`,
		)}, Current, "67d2f010ee63482657da3d826b22e3b9936c191ba5760745ece0fdc3a89f5115"},
		{"second of two", Migration{ID: "order-b", Ordinal: 2, Name: "order second", Steps: steps(t,
			`{"unbind_validator": "ob_v", "db": "db", "table": "ob_t", "repo": "main"}`,
			`{"rename_function": "ob_f", "to": "ob_g"}`,
			`{"rename_table": "ob", "to": "oc", "repo": "main"}`,
		)}, Current, "183f792b9fced8dd569084486157152d32f907313213d33d227b2ccb13535dfc"},
		{"no field", Migration{ID: "field_free", Ordinal: 1, Name: "Field-free create table", Steps: steps(t,
			`{"create_table": "t", "repo": "main"}`,
		)}, Current, "15f5240430dbf153e24a68c09ea137356ec0feed5e4c7fb68180bed2af3736d8"},
		{"defaults", oldDefaults, Current, "e4010e14a42358e2a4a5dcd33431bf178651ff0256b7b9bad0eba3f421557b4b"},
		{"defaults before field ids", oldDefaults, BeforeFieldIDs, "706c680f444522077c942ca6bdfdb9360868bd2efc87708c927668e0fc61a563"},
		{"constraints before field ids", oldConstraints, BeforeFieldIDs, "a671f820c031275b4165bf728d36ca72741661db6ec7f0185efa05a7fd4bde28"},
	} {
		sum, err := row.migration.Checksum(row.form)
		if got := hex.EncodeToString(sum[:]); err != nil || got != row.want {
			t.Errorf("%s: got %s, %v, want %s", row.name, got, err, row.want)
		}
	}
	if oldDefaults.IsOlder() || !oldConstraints.IsOlder() || everyStep(t).IsOlder() {
		t.Error("only a rule with OneOf, ForeignKey or Unique makes a migration an old one")
	}
	var refused *StepError
	if _, err := oldConstraints.Checksum(Current); !errors.As(err, &refused) || refused.Step != 0 || !errors.Is(err, errOnlyOlder) {
		t.Errorf("an old migration as a new one: got %v", err)
	}
}

// Everything that a member can say changes the bytes, and what does not belong to the
// identity of a migration does not.
func TestWhatCounts(t *testing.T) {
	base := `{"add_schema_rule": "t", "rule": {"path": ["a"], "type": "any"%s}}`
	seen := map[string]string{}
	for _, members := range []string{
		``, `, "required": true`, `, "required": false`, `, "nullable": true`, `, "unsigned": true`,
		`, "min": 1`, `, "min": {"$f64": "1"}`, `, "min": -1`, `, "max": 1`, `, "len": 1`, `, "max_len": 1`, `, "min_len": 1`,
		`, "default": 1`, `, "default": {"$f64": "1"}`, `, "default": "1"`, `, "default": true`, `, "default": {"$bin": "MQ"}`,
		`, "default": [1]`, `, "default": [[1]]`, `, "default": {"$dec": "1.5"}`,
		`, "array_of": "int"`, `, "format": "date"`, `, "auto_now": true`, `, "auto_now_add": true`,
	} {
		bytes, err := step(steps(t, strings.Replace(base, "%s", members, 1))[0], Current)
		if err != nil {
			t.Errorf("%s: %v", members, err)
			continue
		}
		if other, twice := seen[string(bytes)]; twice {
			t.Errorf("%q and %q have the same bytes", members, other)
		}
		seen[string(bytes)] = members
	}
	for _, same := range [][2]string{
		{`{"drop_table": "t", "repo": "main", "hmac": "aa"}`, `{"drop_table": "t"}`},
		{`{"drop_index": "i", "table": "t", "request_id": "8DfbjXLth7APvt3qQPgtf"}`, `{"drop_index": "i", "table": "t"}`},
		{`{"create_function": "f", "wasm": "AQ==", "lang": "wasm", "optimize": "auto", "security": "invoker"}`, `{"create_function": "f", "wasm": "AQ=="}`},
		{`{"create_validator": "v", "source": "s", "lang": "shamir"}`, `{"create_validator": "v", "source": "s"}`},
		{`{"add_schema_rule": "t", "rule": {"path": ["a"], "type": "any", "default": {"$dec": "1.5"}}}`, `{"add_schema_rule": "t", "rule": {"path": ["a"], "type": "any", "default": "1.5"}}`},
	} {
		first, err := step(steps(t, same[0])[0], Current)
		second, again := step(steps(t, same[1])[0], Current)
		if err != nil || again != nil || !bytes.Equal(first, second) {
			t.Errorf("%s: got %x, %v and %x, %v", same[0], first, err, second, again)
		}
	}
}

func TestRefusals(t *testing.T) {
	deep := strings.Repeat("[", maxDepth+1) + "1" + strings.Repeat("]", maxDepth+1)
	for text, want := range map[string]error{
		`{"add_schema_rule": "t", "rule": {"path": ["a"], "type": "any", "scalar": "f"}}`:                               errNever,
		`{"add_schema_rule": "t", "rule": {"path": ["a"], "type": "any", "compare": {"other": ["b"], "op": "<"}}}`:      errNever,
		`{"add_schema_rule": "t", "rule": {"path": ["a"], "type": "any", "default": {"$fn": "datetime/now"}}}`:          errDynamic,
		`{"add_schema_rule": "t", "rule": {"path": ["a"], "type": "any", "default": [1, [null]]}}`:                      errNull,
		`{"add_schema_rule": "t", "rule": {"path": ["a"], "type": "any", "nullable": true, "default": null}}`:           errNull,
		`{"add_schema_rule": "t", "rule": {"path": ["a"], "type": "any", "default": {"$ref": ["b"]}}}`:                  errDynamic,
		`{"add_schema_rule": "t", "rule": {"path": ["a"], "type": "any", "default": {"$u64": "18446744073709551615"}}}`: errNoLiteral,
		`{"add_schema_rule": "t", "rule": {"path": ["a"], "type": "any", "default": ` + deep + `}}`:                     errDepth,
		`{"set_table_schema": "t", "schema": [{"path": ["a"], "type": "any", "unique": true}]}`:                         errOnlyOlder,
		`{"set_table_schema": "t", "schema": [{"path": ["a"], "type": "any", "one_of": [1]}]}`:                          errOnlyOlder,
	} {
		if _, err := step(steps(t, text)[0], Current); !errors.Is(err, want) {
			t.Errorf("%s: got %v, want %v", text, err, want)
		}
	}
	for _, text := range []string{
		`{"create_db": "app"}`, `{"create_index": "i", "table": "t", "fields": [["a"]], "functional_args": [1]}`,
		`{"rename_table": "t"}`, `{"rename_table": "t", "to": 5}`, `{"add_schema_rule": "t"}`, `{"check_function": 1}`,
		`{"bind_validator": "v", "db": "d", "table": "t", "ops": ["read"], "priority": 1}`,
		`{"bind_validator": "v", "db": "d", "table": "t", "ops": [], "priority": 70000}`,
		`{"add_schema_rule": "t", "rule": {"path": ["a"], "type": "any", "min": "1"}}`,
	} {
		if bytes, err := step(steps(t, text)[0], Current); err == nil {
			t.Errorf("%s: got %x", text, bytes)
		}
	}
}

// sharedVectors is the file that the Rust and the TypeScript client read too.
const sharedVectors = "../../../testdata/contract/crates/query/shamir-query-builder/tests/fixtures/schema_migration_canonical_vectors.json"

// Every migration of the shared file has its bytes and its checksum.
func TestSharedVectors(t *testing.T) {
	content, err := os.ReadFile(sharedVectors)
	if err != nil {
		t.Fatal(err)
	}
	var file struct {
		Cases []struct {
			Name       string
			Migrations []struct {
				ID           string
				Ordinal      uint64
				DisplayName  string `json:"display_name"`
				Dependencies []struct {
					Function  string
					DependsOn []string `json:"depends_on"`
				} `json:"function_dependencies"`
				Operations []struct {
					Variant string
					Args    map[string]any
				}
				Bytes    string `json:"expected_canonical_bytes_hex"`
				Checksum string `json:"expected_checksum_hex"`
			}
		}
	}
	decoder := json.NewDecoder(bytes.NewReader(content))
	decoder.UseNumber()
	if err := decoder.Decode(&file); err != nil {
		t.Fatal(err)
	}
	compared := 0
	for _, row := range file.Cases {
		for _, given := range row.Migrations {
			m := Migration{ID: given.ID, Ordinal: given.Ordinal, Name: given.DisplayName}
			for _, dependency := range given.Dependencies {
				m.Dependencies = append(m.Dependencies, Dependency{Function: dependency.Function, On: dependency.DependsOn})
			}
			for _, operation := range given.Operations {
				m.Steps = append(m.Steps, stepOf(t, operation.Variant, operation.Args))
			}
			got, err := m.Bytes(Current)
			if err != nil || hex.EncodeToString(got) != given.Bytes {
				t.Errorf("%s, %s: got %x, %v, want %s", row.Name, given.ID, got, err, given.Bytes)
			}
			if sum, err := m.Checksum(Current); err != nil || hex.EncodeToString(sum[:]) != given.Checksum {
				t.Errorf("%s, %s: got the checksum %x, %v, want %s", row.Name, given.ID, sum, err, given.Checksum)
			}
			compared++
		}
	}
	if compared == 0 {
		t.Error("the file has no migration")
	}
}

// stepOf makes the named form of an operation of the shared file, which has the members of
// a rule and of a checked function under names of its own.
func stepOf(t *testing.T, variant string, args map[string]any) value.Object {
	t.Helper()
	first, rest := value.Object{}, value.Object{}
	var rule, code value.Object
	for name, given := range args {
		member := value.Member{Name: name, Value: nodeOf(t, given)}
		switch {
		case name == variant:
			first = value.Object{member}
		case strings.HasPrefix(name, "rule_"):
			member.Name = strings.TrimPrefix(name, "rule_")
			if number, isWhole := member.Value.(int64); isWhole {
				member.Value = float64(number)
			}
			rule = append(rule, member)
		case strings.HasPrefix(name, "check_"):
			member.Name = strings.TrimPrefix(name, "check_")
			code = append(code, member)
		default:
			rest = append(rest, member)
		}
	}
	if rule != nil {
		rest = append(rest, value.Member{Name: "rule", Value: rule})
	}
	if code != nil {
		first = value.Object{{Name: variant, Value: code}}
	}
	return slices.Concat(first, rest)
}

func nodeOf(t *testing.T, given any) any {
	t.Helper()
	switch given := given.(type) {
	case []any:
		items := make([]any, len(given))
		for i, item := range given {
			items[i] = nodeOf(t, item)
		}
		return items
	case map[string]any:
		var members value.Object
		for name, inner := range given {
			members = append(members, value.Member{Name: name, Value: nodeOf(t, inner)})
		}
		return members
	case json.Number:
		if whole, err := given.Int64(); err == nil {
			return whole
		}
		number, err := strconv.ParseFloat(given.String(), 64)
		if err != nil {
			t.Fatal(err)
		}
		return number
	}
	return given
}
