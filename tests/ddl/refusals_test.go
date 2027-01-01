package ddl_test

import (
	"errors"
	"fmt"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/shamir-db/shamir-db-go/admin"
	"github.com/shamir-db/shamir-db-go/ddl"
	"github.com/shamir-db/shamir-db-go/internal/named/draft"
	"github.com/shamir-db/shamir-db-go/migration"
	"github.com/shamir-db/shamir-db-go/query"
	"github.com/shamir-db/shamir-db-go/receipt"
	"github.com/shamir-db/shamir-db-go/value"
)

// secretText stands in every place of a value; no refusal and no print may show it.
const secretText = "SeCrEt"

// What several refusals say.
const (
	noDefault    = "a default is a constant that is no map, or a function of constants: the server works out nothing else"
	noMode       = "which has bits without a meaning: a mode is an octal number and begins with 0o"
	noSuperuser  = "superuser is no label but a right: GrantSuperuserRequest gives it, RevokeSuperuserRequest takes it"
	noReplicator = "replicator is no label but a right: GrantReplicatorRequest gives it, RevokeReplicatorRequest takes it"
	longFilter   = "the text has more than 1024 bytes"
)

func TestRuleFromReceiptConversion(t *testing.T) {
	flag := func(value bool) *bool { return &value }
	for _, row := range []struct {
		name string
		rule receipt.Rule
		want []string
		bad  []string
	}{
		{"no default", receipt.Rule{Path: []string{"value"}, Type: "any", Required: flag(false), Nullable: flag(false)}, []string{`"required":false`, `"nullable":false`}, []string{`"default"`}},
		{"null default", receipt.Rule{Path: []string{"value"}, Type: "any", HasDefault: true, Nullable: flag(true)}, []string{`"default":null`, `"nullable":true`}, nil},
		{"literal default", receipt.Rule{Path: []string{"value"}, Type: "any", HasDefault: true, Default: "ready"}, []string{`"default":"ready"`}, nil},
		{"false default", receipt.Rule{Path: []string{"value"}, Type: "any", HasDefault: true, Default: false}, []string{`"default":false`}, nil},
		{"list default", receipt.Rule{Path: []string{"value"}, Type: "list", HasDefault: true, Default: []any{int64(1), "x"}}, []string{`"default":[1,"x"]`}, nil},
		{"nested list default", receipt.Rule{Path: []string{"value"}, Type: "list", HasDefault: true, Default: value.List{"x", value.List{int64(2)}}}, []string{`"default":["x",[2]]`}, nil},
		{"expression default", receipt.Rule{Path: []string{"value"}, Type: "int", HasDefault: true, Default: map[string]any{"$fn": "datetime/now"}}, []string{`"default":{"$fn":"datetime/now"}`}, nil},
		{"function arguments", receipt.Rule{Path: []string{"value"}, Type: "string", HasDefault: true, Default: map[string]any{"$fn": map[string]any{"name": "strings/concat", "args": []any{"a", map[string]any{"$fn": "strings/upper"}}}}}, []string{`"default":{"$fn":{"name":"strings/concat","args":["a",{"$fn":"strings/upper"}]}}`}, nil},
		{"minimum and explicit unsigned false", receipt.Rule{Path: []string{"value"}, Type: "int", Min: int64(1), Unsigned: flag(false)}, []string{`"min":1`, `"unsigned":false`}, nil},
		{"all representable constraints", receipt.Rule{
			Path: []string{"value"}, Type: "any", Required: flag(false), Nullable: flag(false), Unsigned: flag(false),
			Min: float64(-2.5), Max: int64(9), Length: uint64p(4), MaxLength: uint64p(7), MinLength: uint64p(2),
			OneOf: []any{"ready", "done"}, HasDefault: true, Default: "ready", ArrayOf: "int", Scalar: "validate/is_ipv4",
			Format: "email", Compare: &receipt.Comparison{Other: []string{"limit"}, Op: ">="},
			ForeignKey: &receipt.ForeignKey{Table: "other", Field: "id", OnDelete: "cascade", OnUpdate: "set_null"},
			Unique:     flag(false), AutoNow: true, AutoNowAdd: true,
		}, []string{`"required":false`, `"nullable":false`, `"unsigned":false`, `"min":-2.5`, `"max":9`, `"len":4`, `"max_len":7`, `"min_len":2`, `"one_of":["ready","done"]`, `"default":"ready"`, `"array_of":"int"`, `"scalar":"validate/is_ipv4"`, `"format":"email"`, `"compare":{"other":["limit"],"op":">="}`, `"foreign_key":{"ref_table":"other","ref_field":"id","on_delete":"cascade","on_update":"set_null"}`, `"unique":false`, `"auto_now":true`, `"auto_now_add":true`}, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			rule, err := ddl.RuleFromReceipt(row.rule)
			if err != nil {
				t.Fatal(err)
			}
			text := namedText(t, alone(ddl.SetTableSchema("settings", rule)))
			for _, part := range row.want {
				if !strings.Contains(text, part) {
					t.Errorf("request %s does not contain %s", text, part)
				}
			}
			for _, part := range row.bad {
				if strings.Contains(text, part) {
					t.Errorf("request %s unexpectedly contains %s", text, part)
				}
			}
		})
	}
	for _, rule := range []receipt.Rule{
		{Type: "any"},
		{Path: []string{"value"}},
		{Path: []string{"value"}, Type: "any", Default: "ready"},
		{Path: []string{"value"}, Type: "int", Min: uint64(1)},
		{Path: []string{"value"}, Type: "set"},
		{Path: []string{"value"}, Type: "map", HasDefault: true, Default: map[string]any{"place": "Paris"}},
		{Path: []string{"value"}, Type: "list", HasDefault: true, Default: []any{map[string]any{"$fn": "datetime/now"}}},
	} {
		if _, err := ddl.RuleFromReceipt(rule); err == nil {
			t.Errorf("RuleFromReceipt(%+v) succeeded", rule)
		}
	}
	for _, rule := range []receipt.Rule{
		{Path: []string{"value"}, Type: "int", HasDefault: true, Default: map[string]any{"$fn": "NOW"}},
		{Path: []string{"value"}, Type: "int", HasDefault: true, Default: map[string]any{"$fn": map[string]any{"args": []any{1}}}},
		{Path: []string{"value"}, Type: "int", HasDefault: true, Default: map[string]any{"$fn": map[string]any{"name": "strings/upper", "args": "not a list"}}},
		{Path: []string{"value"}, Type: "int", HasDefault: true, Default: map[string]any{"$fn": map[string]any{"name": "strings/upper", "args": []any{map[string]any{"$fn": map[string]any{"name": ""}}}}}},
	} {
		if _, err := ddl.RuleFromReceipt(rule); err == nil {
			t.Errorf("RuleFromReceipt(%+v) unexpectedly succeeded", rule)
		}
	}

	cycle := make([]any, 1)
	cycle[0] = cycle
	if _, err := ddl.RuleFromReceipt(receipt.Rule{Path: []string{"value"}, Type: "list", HasDefault: true, Default: cycle}); err == nil || !strings.Contains(err.Error(), "nested deeper") {
		t.Errorf("cyclic receipt default error = %v, want bounded-depth refusal", err)
	}
	wideCycle := make([]any, 1<<20)
	wideCycle[0] = wideCycle
	if _, err := ddl.RuleFromReceipt(receipt.Rule{Path: []string{"value"}, Type: "list", HasDefault: true, Default: wideCycle}); err == nil || !strings.Contains(err.Error(), "more than") {
		t.Errorf("wide cyclic receipt default error = %v, want value-count refusal", err)
	}
	selfMap := map[string]any{}
	selfMap["self"] = selfMap
	if _, err := ddl.RuleFromReceipt(receipt.Rule{Path: []string{"value"}, Type: "map", HasDefault: true, Default: selfMap}); err == nil || !strings.Contains(err.Error(), "no map") {
		t.Errorf("self-referential map default error = %v, want map refusal", err)
	}
	deep := any("end")
	for range 257 {
		deep = []any{deep}
	}
	if _, err := ddl.RuleFromReceipt(receipt.Rule{Path: []string{"value"}, Type: "list", HasDefault: true, Default: deep}); err == nil || !strings.Contains(err.Error(), "nested deeper") {
		t.Errorf("deep receipt default error = %v, want depth refusal", err)
	}
	tooMany := make([]any, 1<<21)
	if _, err := ddl.RuleFromReceipt(receipt.Rule{Path: []string{"value"}, Type: "list", HasDefault: true, Default: tooMany}); err == nil || !strings.Contains(err.Error(), "more than") {
		t.Errorf("large receipt default error = %v, want count refusal", err)
	}
}

func TestRuleFromReceiptNestedMutationIsolation(t *testing.T) {
	args := []any{"before", map[string]any{"$fn": "strings/upper"}}
	call := map[string]any{"$fn": map[string]any{"name": "strings/concat", "args": args}}
	rule, err := ddl.RuleFromReceipt(receipt.Rule{Path: []string{"value"}, Type: "string", HasDefault: true, Default: call})
	if err != nil {
		t.Fatal(err)
	}
	before := namedText(t, alone(ddl.SetTableSchema("settings", rule)))
	args[0] = "after"
	args[1].(map[string]any)["$fn"] = "strings/lower"
	call["extra"] = true
	after := namedText(t, alone(ddl.SetTableSchema("settings", rule)))
	if after != before {
		t.Errorf("mutating receipt default changed the built rule:\nbefore %s\nafter  %s", before, after)
	}
}

func uint64p(value uint64) *uint64 { return &value }

func checkRefusal(t *testing.T, request request, want string) {
	t.Helper()
	text, err := request.Named()
	var mistake *query.Error
	if !errors.As(err, &mistake) || err.Error() != "query: "+want {
		t.Errorf("\ngot  %s%v\nwant query: %s", text, err, want)
		return
	}
	if strings.Contains(err.Error(), secretText) {
		t.Errorf("the refusal shows a value: %v", err)
	}
}

func TestRefusalsOfOperations(t *testing.T) {
	rule := func(given ddl.FieldRule) query.Operation { return ddl.AddSchemaRule("t", given) }
	index := func(kind ddl.IndexKind) query.Operation { return ddl.CreateIndex("t", "i", kind) }
	word := ddl.FieldType("text")
	id := query.Identity()
	for _, row := range []struct {
		op   query.Operation
		want string
	}{
		{ddl.Op{}, "it is empty: a variable of its type was never set"},
		{ddl.DropTableOp{}.Repo("a").Confirm(), "it is empty: a variable of its type was never set"},
		{ddl.CreateDatabase(""), "CreateDatabase: a database has no name"},
		{ddl.CreateDatabase("\xff"), `CreateDatabase "\xff": the name "\xff" is not valid UTF-8`},
		{ddl.RenameDatabase("a", ""), `RenameDatabase "a": to: a database has no name`},
		{ddl.ListIndexes(""), "ListIndexes: a table has no name"},
		{ddl.DescribeTable("a").Repo(""), `DescribeTable "a": Repo: a repository has no name`},
		// The first mistake counts.
		{ddl.CreateTable("").Repo(""), "CreateTable: a table has no name"},

		{ddl.CreateRepo("a").Engine("mem"), `CreateRepo "a": Engine: "mem" is not one of fjall, hybrid, in_memory`},
		{ddl.CreateRepo("a").Tables("b", ""), `CreateRepo "a": Tables: name 1: a table has no name`},
		{ddl.CreateRepo("a").Durability(ddl.WALCommit("")), `CreateRepo "a": Durability: WALCommit: "" is not one of buffered, synced`},
		{ddl.AlterRepo("a"), `AlterRepo "a": no setting is given, so nothing would change`},
		{ddl.AlterRepo("a", ddl.WALMaxBytes(0)), `AlterRepo "a": WALMaxBytes: the size is at least 1, not 0`},
		{ddl.AlterRepo("a", ddl.OnWALExceeded("stop")), `AlterRepo "a": OnWALExceeded: "stop" is not one of refuse_writes, declare_gap`},
		{ddl.AlterRepo("a", ddl.ReplicationServe("all")), `AlterRepo "a": ReplicationServe: "all" is not one of durable, completed_reseed`},
		{ddl.AlterRepo("a", ddl.ChangelogMaxAge(0)), `AlterRepo "a": ChangelogMaxAge: the time is at least one second`},
		{ddl.AlterRepo("a", ddl.ChangelogMaxAge(1500*time.Millisecond)), `AlterRepo "a": ChangelogMaxAge: 1.5s is not a number of whole seconds`},
		{ddl.AlterRepo("a", ddl.ChangelogMaxBytes(0)), `AlterRepo "a": ChangelogMaxBytes: the size is at least 1, not 0`},

		{ddl.CreateTable("a").Retention(ddl.Retention{}), `CreateTable "a": Retention: it is empty: a variable of its type was never set`},
		{ddl.CreateTable("a").Retention(ddl.Keep(ddl.MinVersions(3))),
			`CreateTable "a": Retention: Keep: without MaxVersions or MaxAge no version would ever be removed: say so with KeepAll`},
		{ddl.CreateTable("a").Retention(ddl.Keep(ddl.MinVersions(3), ddl.MaxVersions(2))),
			`CreateTable "a": Retention: Keep: MinVersions is more than MaxVersions`},
		{ddl.SetRetention("a", ddl.Keep(ddl.MaxAge(-time.Second))), `SetRetention "a": retention: Keep: MaxAge: -1s is not a number of whole seconds`},
		{ddl.CreateTable("a").Schema(), `CreateTable "a": Schema: no rule is given: a table without rules is made without Schema`},
		{ddl.CreateTable("a").Schema(ddl.Rule(age, ddl.Int)).Schema([]ddl.FieldRule{}...),
			`CreateTable "a": Schema: no rule is given: a table without rules is made without Schema`},
		{ddl.SetTableSchema("a"), `SetTableSchema "a": no rule is given: ClearTableSchema removes all that the table has`},
		{ddl.ClearTableSchema(""), "ClearTableSchema: a table has no name"},
		{ddl.CreateTable("a").Schema(ddl.Rule(age, ddl.Int), ddl.FieldRule{}.Required()),
			`CreateTable "a": Schema: rule 1: it is empty: a variable of its type was never set`},
		{ddl.SetTableSchema("a", ddl.Rule(age, word)), `SetTableSchema "a": rule 0: type: "text" is not one of string, int, f64, bool, bin, list, map, null, any`},
		{ddl.PurgeHistoryBefore("a", time.Unix(-1, 0)), `PurgeHistoryBefore "a": moment: the time 1969-12-31T23:59:59Z is before 1970`},
		{ddl.PurgeHistoryBefore("a", time.Now().Add(time.Hour)),
			`PurgeHistoryBefore "a": moment: it is in the future, which would be the whole history: PurgeAllHistory removes that`},
		{ddl.PurgeHistoryOlderThan("a", time.Millisecond), `PurgeHistoryOlderThan "a": age: 1ms is not a number of whole seconds`},
		{ddl.PurgeHistoryOlderThan("a", -time.Second), `PurgeHistoryOlderThan "a": age: -1s is not a number of whole seconds`},
		{ddl.PurgeHistoryOlderThan("a", 0), `PurgeHistoryOlderThan "a": age: 0 would be the whole history: PurgeAllHistory removes that`},
		{ddl.PurgeAllHistory(""), "PurgeAllHistory: a table has no name"},
		{ddl.ChangesSince(0).Limit(0), "ChangesSince: Limit: the limit is at least 1, not 0"},
		{ddl.SetBufferConfig("a", ddl.MaxBytes(1)), `SetBufferConfig "a": it needs MaxBytes and MaxEntries: AlterBufferConfig changes only one of them`},
		{ddl.AlterBufferConfig("a"), `AlterBufferConfig "a": no setting is given, so nothing would change`},
		{ddl.AlterBufferConfig("a", ddl.TTL(0)), `AlterBufferConfig "a": TTL: a copy lives at least one millisecond: NoTTL sets no limit`},
		{ddl.AlterBufferConfig("a", ddl.TTL(time.Microsecond)), `AlterBufferConfig "a": TTL: 1µs is not a number of whole milliseconds`},
		{draft.DumpNames(""), "DumpNames: repo: a repository has no name"},
		{draft.DumpNamesSince("", 1, incarnation), "DumpNamesSince: repo: a repository has no name"},
		{draft.TouchNames("", incarnation, "a"), "TouchNames: repo: a repository has no name"},
		{draft.TouchNames("main", incarnation), "TouchNames: no name is given"},
		{draft.TouchNames("main", incarnation, "a", ""), "TouchNames: name 1: a field has no name"},
		{draft.TouchNames("main", incarnation, strings.Fields(strings.Repeat("a ", 257))...), "TouchNames: one request takes at most 256 names, not 257"},
		{draft.TouchNames("main", incarnation, strings.Repeat("a", 257)), "TouchNames: name 0: the name has more than 256 bytes"},

		{index(nil), `CreateIndex "i": kind: there is none: it is made by Hash, Unique, Sorted, FullText, Functional or Vector`},
		{index(ddl.SortedIndex{}), `CreateIndex "i": kind: there is none: it is made by Hash, Unique, Sorted, FullText, Functional or Vector`},
		{ddl.CreateIndex("", "i", ddl.Hash(age)), `CreateIndex "i": table: a table has no name`},
		{ddl.CreateIndex("t", "", ddl.Hash(age)), "CreateIndex: an index has no name"},
		{index(ddl.Hash()), `CreateIndex "i": Hash: an index has at least one field`},
		{index(ddl.Unique(age, id)), `CreateIndex "i": Unique: field 1: the record id is no field: it has neither an index nor a rule`},
		{index(ddl.Sorted(query.FieldPath{})), `CreateIndex "i": Sorted: field 0: the field is empty: a FieldPath is made by Field, Path or Identity`},
		{index(ddl.Sorted(age).Include()), `CreateIndex "i": Include: no field is given`},
		{index(ddl.Sorted(age).Include(name).Include(city)), `CreateIndex "i": Include: it is given twice: name all fields in one call`},
		{index(ddl.FullText(body, "words")), `CreateIndex "i": FullText: "words" is not one of whitespace, unicode`},
		{index(ddl.FullText(body, ddl.Ngram(1))), `CreateIndex "i": FullText: Ngram: a piece has 2 to 9 characters, not 1`},
		{index(ddl.FullText(body, ddl.Ngram(10))), `CreateIndex "i": FullText: Ngram: a piece has 2 to 9 characters, not 10`},
		{index(ddl.FullText(body, ddl.Stemmed("latin"))), `CreateIndex "i": FullText: Stemmed: "latin" is none of its languages`},
		{index(ddl.Functional(email, "")), `CreateIndex "i": Functional: "" is not one of lower, upper, trim, length`},
		{index(ddl.Functional(email, "strings/reverse")), `CreateIndex "i": Functional: "strings/reverse" is not one of lower, upper, trim, length`},
		{index(ddl.Vector(body, 0, ddl.L2)), `CreateIndex "i": Vector: the number of dimensions is at least 1, not 0`},
		{index(ddl.Vector(body, 1, "near")), `CreateIndex "i": Vector: "near" is not one of cosine, l2, dot`},
		{index(ddl.Vector(body, 1, ddl.L2).Quantized("")), `CreateIndex "i": Quantized: "" is not one of sq8`},
		{ddl.DropIndex("", "i"), `DropIndex "i": table: a table has no name`},
		{ddl.RenameIndex("t", "i", ""), `RenameIndex "i": to: an index has no name`},
		{ddl.DropIndex("t", "i").RequestID(value.RecordID{}), `DropIndex "i": RequestID: the id is empty: value.NewRecordID makes a new one`},
		{ddl.RenameIndex("t", "i", "j").RequestID(value.RecordID{}), `RenameIndex "i": RequestID: the id is empty: value.NewRecordID makes a new one`},
		// Only the dictionary knows these: the place has the same words.
		{index(ddl.Hash(age, query.Field("*"))), `CreateIndex "i": field 1: "*" cannot name a field: a name has 1 to 256 bytes, no NUL and is not "*"`},
		{index(ddl.Sorted(age).Include(query.Field("*"))), `CreateIndex "i": Include: field 0: "*" cannot name a field: a name has 1 to 256 bytes, no NUL and is not "*"`},

		{rule(ddl.Rule(id, ddl.Int)), `AddSchemaRule "t": rule: field: the record id is no field: it has neither an index nor a rule`},
		{rule(ddl.Rule(age, ddl.Float).MinFloat(math.NaN())), `AddSchemaRule "t": rule: MinFloat: NaN and the infinities are no bounds`},
		{rule(ddl.Rule(age, ddl.Float).MaxFloat(math.Inf(1))), `AddSchemaRule "t": rule: MaxFloat: NaN and the infinities are no bounds`},
		{rule(ddl.Rule(age, ddl.Int).OneOf()), `AddSchemaRule "t": rule: OneOf: no value is given, so none would be allowed`},
		{rule(ddl.Rule(name, ddl.String).OneOf([]string{secretText})),
			`AddSchemaRule "t": rule: OneOf: item 0: the field is no list: spread a slice, OneOf(query.List(values)...)`},
		{rule(ddl.Rule(age, ddl.Int).Min(3).Max(2)), `AddSchemaRule "t": rule: Min is more than Max, so no number would do`},
		{rule(ddl.Rule(age, ddl.Float).MinFloat(0.5).Max(0)), `AddSchemaRule "t": rule: Min is more than Max, so no number would do`},
		// As a float64 the two are equal.
		{rule(ddl.Rule(age, ddl.Int).Min(1<<53 + 1).MaxFloat(1 << 53)), `AddSchemaRule "t": rule: Min is more than Max, so no number would do`},
		{ddl.SetTableSchema("t", ddl.Rule(age, ddl.Int), ddl.Rule(name, ddl.String).MinLen(3).MaxLen(2)),
			`SetTableSchema "t": rule 1: MinLen is more than MaxLen, so no length would do`},
		{ddl.CreateTable("t").Schema(ddl.Rule(name, ddl.String).MaxLen(0).MinLen(math.MaxUint64)),
			`CreateTable "t": Schema: rule 0: MinLen is more than MaxLen, so no length would do`},
		{rule(ddl.Rule(age, ddl.Int).OneOf(1, query.Fn("datetime/now"))), `AddSchemaRule "t": rule: OneOf: item 1: only data may stand here, not an expression`},
		{rule(ddl.Rule(age, ddl.Any).OneOf(time.Second)), `AddSchemaRule "t": rule: OneOf: item 0: a value of the Go type time.Duration has no form in a request`},
		{rule(ddl.Rule(age, ddl.Map).Default(map[string]any{"a": secretText})),
			`AddSchemaRule "t": rule: Default: a map is no value here: only a record that is written holds maps`},
		{rule(ddl.Rule(age, ddl.Int).Default(query.Fn("NOW"))),
			`AddSchemaRule "t": rule: Default: Fn "NOW": the functions of the server itself have a folder, such as datetime/now; a stored function is called by Call`},
		{rule(ddl.Rule(age, ddl.Int).Default(query.Apply(query.OpAdd, 1, 2))), `AddSchemaRule "t": rule: Default: ` + noDefault},
		{rule(ddl.Rule(age, ddl.Int).Default(query.Cond(query.Literal(1).Eq(1), 1, 2))), `AddSchemaRule "t": rule: Default: ` + noDefault},
		{rule(ddl.Rule(age, ddl.Int).Default(total)), `AddSchemaRule "t": rule: Default: ` + noDefault},
		{rule(ddl.Rule(age, ddl.Int).Default(query.Fn("a/f", "x", query.Fn("a/g", total)))),
			`AddSchemaRule "t": rule: Default: Fn "a/f": argument 1: Fn "a/g": argument 0: ` + noDefault},
		{rule(ddl.Rule(age, ddl.List).Default([]any{"a", query.Fn("strings/upper", "b")})),
			`AddSchemaRule "t": rule: Default: item 1: a list that is a default has only constants, no function`},
		{rule(ddl.Rule(age, ddl.List).Default([]any{[]any{query.Fn("datetime/now")}})),
			`AddSchemaRule "t": rule: Default: item 0: item 0: a list that is a default has only constants, no function`},
		{rule(ddl.Rule(age, ddl.Int).Default(query.Fn("a/f", []int{1}))),
			`AddSchemaRule "t": rule: Default: Fn "a/f": argument 0: a function of a default takes no list`},
		{rule(ddl.Rule(age, ddl.Map).Default(query.Literal(map[string]any{}))), `AddSchemaRule "t": rule: Default: ` + noDefault},
		{rule(ddl.Rule(age, ddl.Map).Default(query.Literal(map[string]any{"$fn": secretText}))), `AddSchemaRule "t": rule: Default: ` + noDefault},
		{rule(ddl.Rule(age, ddl.Int).Default(query.Fn("a/f", 1, query.Param("p")))),
			`AddSchemaRule "t": rule: Default: Fn "a/f": argument 1: a default is worked out for records of later requests, which have no Result, Param or Event of this one`},
		{rule(ddl.Rule(age, ddl.List).Default([]any{query.Result("a")})),
			`AddSchemaRule "t": rule: Default: item 0: a default is worked out for records of later requests, which have no Result, Param or Event of this one`},
		{rule(ddl.Rule(age, ddl.Int).Default(uint64(math.MaxUint64))),
			`AddSchemaRule "t": rule: Default: an integer beyond i64 has no literal here: write it as a value of a record, or its decimal text to compare it`},
		{rule(ddl.Rule(age, ddl.List).ArrayOf("")), `AddSchemaRule "t": rule: ArrayOf: "" is not one of string, int, f64, bool, bin, list, map, null, any`},
		{rule(ddl.Rule(age, ddl.Int).Scalar("")), `AddSchemaRule "t": rule: Scalar: a function has no name`},
		{rule(ddl.Rule(age, ddl.Int).Scalar("is_even")),
			`AddSchemaRule "t": rule: Scalar: the functions of the server itself have a folder, such as validate/is_ipv4; a stored function cannot be asked here`},
		{rule(ddl.Rule(name, ddl.String).TextFormat("phone")), `AddSchemaRule "t": rule: TextFormat: "phone" is not one of email, url, uuid, date`},
		{rule(ddl.Rule(age, ddl.Int).Compare("=", total)), `AddSchemaRule "t": rule: Compare: how: "=" is not one of <, <=, ==, !=, >=, >`},
		{rule(ddl.Rule(age, ddl.Int).Compare(ddl.Less, id)),
			`AddSchemaRule "t": rule: Compare: other: the record id is no field: it has neither an index nor a rule`},
		{rule(ddl.Rule(age, ddl.Int).ForeignKey("", total)), `AddSchemaRule "t": rule: ForeignKey: table: a table has no name`},
		{rule(ddl.Rule(age, ddl.Int).ForeignKey("a", city)),
			`AddSchemaRule "t": rule: ForeignKey: field: it points at a field of the record itself, not at one inside of it`},
		{rule(ddl.Rule(age, ddl.Int).ForeignKey("a", total, ddl.OnDelete("drop"))),
			`AddSchemaRule "t": rule: ForeignKey: OnDelete: "drop" is not one of restrict, cascade, set_null, no_action`},
		{rule(ddl.Rule(age, ddl.Int).ForeignKey("a", total, ddl.OnUpdate(""))),
			`AddSchemaRule "t": rule: ForeignKey: OnUpdate: "" is not one of restrict, cascade, set_null, no_action`},
		{ddl.CreateTable("a").Schema(ddl.Rule(age, ddl.Int), ddl.Rule(query.Field("*"), ddl.Int)),
			`CreateTable "a": Schema: rule 1: field: "*" cannot name a field: a name has 1 to 256 bytes, no NUL and is not "*"`},
		{ddl.SetTableSchema("a", ddl.Rule(age, ddl.Map).OneOf(map[string]any{"a": map[string]any{"*": 1}})),
			`SetTableSchema "a": rule 0: OneOf: item 0: "a": "*": "*" cannot name a field: a name has 1 to 256 bytes, no NUL and is not "*"`},
		{ddl.RemoveSchemaRule("t", query.FieldPath{}), `RemoveSchemaRule "t": field: the field is empty: a FieldPath is made by Field, Path or Identity`},

		{ddl.CreateFunction("f", ddl.Code{}), `CreateFunction "f": code: the code is empty: it is made by Module or Source`},
		{ddl.CreateFunction("f", ddl.Module(nil)), `CreateFunction "f": Module: the module is empty`},
		{ddl.CreateValidator("f", ddl.Source("")), `CreateValidator "f": Source: the source is empty`},
		{ddl.CheckFunction(ddl.Source(secretText + "\xff")), "CheckFunction: Source: the text is not valid UTF-8"},
		{ddl.CheckFunction(ddl.Source("a")).Optimize("fast"), `CheckFunction: Optimize: "fast" is not one of auto, now, never`},
		{ddl.CreateFunction("f", ddl.Source("a")).Visibility("all"), `CreateFunction "f": Visibility: "all" is not one of private, public`},
		{ddl.CreateFunction("f", ddl.Source("a")).Security("root"), `CreateFunction "f": Security: "root" is not one of invoker, definer`},
		{ddl.CreateFunction("f", ddl.Source("a")).SecretGrants(""), `CreateFunction "f": SecretGrants: name 0: a secret has no name`},
		{ddl.CreateFunction("f", ddl.Source("a")).NetGrants(""), `CreateFunction "f": NetGrants: name 0: a host has no name`},
		{ddl.AlterFunction("f", ""), `AlterFunction "f": how: "" is not one of auto, now, never`},
		{ddl.CreateFunctionFolder(""), "CreateFunctionFolder: a folder has no name"},
		{ddl.CreateFunctionFolder("a//b"), `CreateFunctionFolder: a folder in the path "a//b" has no name`},
		{ddl.CreateFunctionFolder("/a"), `CreateFunctionFolder: a folder in the path "/a" has no name`},
		{ddl.RenameFunctionFolder("a", "b/"), `RenameFunctionFolder: to: a folder in the path "b/" has no name`},
		{ddl.RenameFunctionFolder("", "b"), "RenameFunctionFolder: from: a folder has no name"},
		{ddl.ListFunctionsIn("a/"), `ListFunctionsIn: a folder in the path "a/" has no name`},
		{ddl.ListFunctionFoldersIn(""), "ListFunctionFoldersIn: a folder has no name"},
		{ddl.BindValidator("v", "d", "t", 1000), `BindValidator "v": writes: it sees no kind of write`},
		{ddl.BindValidator("v", "d", "t", 1000, ddl.Inserts, "read"), `BindValidator "v": writes: kind 1: "read" is not one of insert, update, upsert, delete`},
		{ddl.BindValidator("v", "d", "t", 100, ddl.Inserts), `BindValidator "v": priority: it is from 1000 to 9999, not 100`},
		{ddl.BindValidator("v", "", "t", 1000, ddl.Inserts), `BindValidator "v": db: a database has no name`},

		{admin.CreateUser("", secretText), "CreateUser: a user has no name"},
		{admin.CreateUser("a", ""), `CreateUser "a": password: the password is empty`},
		{admin.CreateUser("a", secretText+"\xff"), `CreateUser "a": password: the text is not valid UTF-8`},
		{admin.CreateUser("a", secretText).Roles("b", ""), `CreateUser "a": Roles: name 1: a role has no name`},
		{admin.CreateUser("a", secretText).Roles("b", "superuser"), `CreateUser "a": Roles: name 1: ` + noSuperuser},
		{admin.CreateUser("a", secretText).Roles("replicator"), `CreateUser "a": Roles: name 0: ` + noReplicator},
		{admin.GrantRole("a", ""), `GrantRole "a": user: a user has no name`},
		{admin.GrantRole("superuser", "a"), `GrantRole "superuser": ` + noSuperuser},
		{admin.GrantRole("replicator", "a").Confirm(), `GrantRole "replicator": ` + noReplicator},
		{admin.RevokeRole("superuser", "a").Confirm(), `RevokeRole "superuser": ` + noSuperuser},
		{admin.RevokeRole("", "a"), "RevokeRole: a role has no name"},
		{admin.DropGroup(admin.Group{}), "DropGroup: group: it is empty: it is made by GroupNamed or GroupWithID"},
		{admin.RenameGroup(admin.GroupNamed(""), "a"), "RenameGroup: group: a group has no name"},
		{admin.Chmod(admin.Resource{}, 0), "Chmod: resource: it is empty: it is made by Database, Repo, Table, Function, FunctionFolder, FunctionNamespace or Compiler"},
		{admin.Chmod(admin.Table("a", "", "b"), 0), "Chmod: resource: a repository has no name"},
		{admin.Chmod(admin.Database("a"), 0o10000), "Chmod: mode: 4096 is 0o10000, " + noMode},
		{admin.Chmod(admin.Database("a"), 750), "Chmod: mode: 750 is 0o1356, " + noMode},
		{admin.Chmod(admin.Database("a"), 600), "Chmod: mode: 600 is 0o1130, " + noMode},
		{admin.Chmod(admin.Database("a"), 777), "Chmod: mode: 777 is 0o1411, " + noMode},
		{admin.Chmod(admin.Database("a"), 0o2750), "Chmod: mode: 1512 is 0o2750, " + noMode},
		{admin.Chown(admin.FunctionFolder(""), 1), "Chown: resource: a folder has no name"},
		{admin.Chown(admin.Database("a"), 0), "Chown: owner: 0 is no user but the system: ChownSystem gives something to it"},
		{admin.ChownSystem(admin.Resource{}), "ChownSystem: resource: it is empty: it is made by Database, Repo, Table, Function, FunctionFolder, FunctionNamespace or Compiler"},
		{admin.AccessTree().Database(""), "AccessTree: Database: a database has no name"},
		{admin.CreateReplicationProfile("a"), `CreateReplicationProfile "a": no stream is given`},
		{admin.CreateReplicationProfile("a", admin.Stream{}), `CreateReplicationProfile "a": stream 0: it is empty: a variable of its type was never set`},
		{admin.CreateReplicationProfile("a", admin.StreamOf(admin.Scope{})),
			`CreateReplicationProfile "a": stream 0: scope: it is empty: it is made by WholeDatabase, WholeRepo or OneTable`},
		{admin.CreateReplicationProfile("a", admin.StreamOf(admin.WholeRepo("a", "b")).Mode("")),
			`CreateReplicationProfile "a": stream 0: Mode: "" is not one of read_only, read_write`},
		{admin.CreatePublication("a"), `CreatePublication "a": no scope is given`},
		{admin.CreatePublication("a", admin.OneTable("a", "", "b")), `CreatePublication "a": scope 0: OneTable: a repository has no name`},
		{admin.CreateSubscription("a", admin.Subscription{Publication: "b", Profile: "c"}),
			`CreateSubscription "a": Upstream: the address of the other server is missing`},
		{admin.CreateSubscription("a", admin.Subscription{Upstream: "u", Profile: "c"}), `CreateSubscription "a": Publication: a publication has no name`},
		{admin.CreateSubscription("a", admin.Subscription{Upstream: "u", Publication: "b"}), `CreateSubscription "a": Profile: a profile has no name`},
		{admin.SetSubscriptionProfile("a", ""), `SetSubscriptionProfile "a": profile: a profile has no name`},
		{admin.CancelJournalHold("main", ""), "CancelJournalHold: a hold has no name"},
		{admin.StartBackup(""), "StartBackup: to: no directory is given"},
		{admin.StartExport(admin.Scope{}), "StartExport: scope: it is empty: it is made by WholeDatabase, WholeRepo or OneTable"},
		{admin.StartExport(admin.WholeRepo("a", "")), "StartExport: WholeRepo: a repository has no name"},
		{admin.ListActivity("", admin.Sessions), `ListActivity: scope: "" is not one of own, all`},
		{admin.ListActivity(admin.Own, "tx"), `ListActivity: kind: "tx" is not one of sessions, requests, transactions, cursors, all`},
		{admin.ListActivity(admin.Own, admin.Sessions).Limit(0), "ListActivity: Limit: the limit is at least 1, not 0"},
		{admin.ListActivity(admin.Own, admin.Sessions).After(""), "ListActivity: After: the continuation is empty: the last page has none"},
		{admin.ListShapeStats("").Limit(0), "ListShapeStats: a repository has no name"},
		{admin.ReadLogOp{}, "it is empty: a variable of its type was never set"},
		{admin.ReadLog().Source(""), `ReadLog: Source: "" is not one of ring, file`},
		{admin.ReadLog().MinLevel("fatal"), `ReadLog: MinLevel: "fatal" is not one of trace, debug, info, warn, error`},
		{admin.ReadLog().Target(strings.Repeat("a", 1025)), "ReadLog: Target: " + longFilter},
		{admin.ReadLog().Containing("\xff"), `ReadLog: Containing: the text is not valid UTF-8`},
		{admin.ReadLog().Since(time.Time{}), "ReadLog: Since: the time 0001-01-01T00:00:00Z is not between 1970 and 2262"},
		{admin.ReadLog().Until(time.Unix(-1, 0)), "ReadLog: Until: the time 1969-12-31T23:59:59Z is not between 1970 and 2262"},
		{admin.ReadLog().Until(time.Date(2262, 4, 12, 0, 0, 0, 0, time.UTC)), "ReadLog: Until: the time 2262-04-12T00:00:00Z is not between 1970 and 2262"},
		{admin.ReadLog().Limit(0), "ReadLog: Limit: the limit is at least 1, not 0"},
		{admin.ReadLog().After(""), "ReadLog: After: the continuation is empty: the last page has none"},
		{admin.ReadLog().Limit(0).After(""), "ReadLog: Limit: the limit is at least 1, not 0"},
		{admin.ReadAudit().Since(time.Unix(-1, 0)), "ReadAudit: Since: the time 1969-12-31T23:59:59Z is not between 1970 and 2262"},
		{admin.ReadAudit().Until(time.Unix(-1, 0)), "ReadAudit: Until: the time 1969-12-31T23:59:59Z is not between 1970 and 2262"},
		{admin.ReadAudit().User(strings.Repeat("a", 1025)), "ReadAudit: User: " + longFilter},
		{admin.ReadAudit().Event(strings.Repeat("a", 1025)), "ReadAudit: Event: " + longFilter},
		{admin.ReadAudit().Result(strings.Repeat("a", 1025)), "ReadAudit: Result: " + longFilter},
		{admin.ReadAudit().Limit(0), "ReadAudit: Limit: the limit is at least 1, not 0"},
		{admin.ReadAudit().After(""), "ReadAudit: After: the continuation is empty: the last page has none"},
		{admin.ServerMetrics().NamePrefix(strings.Repeat("a", 1025)), "ServerMetrics: NamePrefix: " + longFilter},
		{admin.ServerMetrics().Limit(0), "ServerMetrics: Limit: the limit is at least 1, not 0"},
	} {
		checkRefusal(t, alone(row.op), `operation "a": `+row.want)
	}
	// The longest filter that the server takes.
	for _, op := range []query.Operation{
		admin.ReadLog().Target(strings.Repeat("a", 1024)).Containing(strings.Repeat("a", 1024)),
		admin.ReadAudit().User(strings.Repeat("a", 1024)), admin.ServerMetrics().NamePrefix(strings.Repeat("a", 1024)),
	} {
		namedText(t, alone(op))
	}
}

func TestOperationsThatAreAlone(t *testing.T) {
	list := ddl.ListTables()
	controls := []struct {
		call       string
		op         query.Operation
		allowsWhen bool
	}{
		{"ListActivity", admin.ListActivity(admin.Own, admin.Sessions), true},
		{"CancelRequest", admin.CancelRequest(1), false},
		{"CancelTx", admin.CancelTx(1), false},
		{"CancelCursor", admin.CancelCursor(1), false},
		{"ListShapeStats", admin.ListShapeStats("main"), true},
		{"ResetShapeStats", admin.ResetShapeStats("main"), false},
		{"ReadLog", admin.ReadLog(), false},
		{"ReadAudit", admin.ReadAudit(), false},
		{"ServerMetrics", admin.ServerMetrics(), false},
	}
	for _, control := range controls {
		call, op := control.call, control.op
		single := query.NewBatch().Add("d", op)
		inside := `operation "d": ` + call + " stands in a batch of its own, not in a nested one, a loop, a subscription or a transaction"
		type row struct {
			batch query.Batch
			want  string
		}
		rows := []row{
			{query.NewBatch().Add("a", list).Add("d", op), `operation "d": ` + call + " has to be the only operation of its batch"},
			{single.Add("a", list), `operation "d": ` + call + " has to be the only operation of its batch"},
			{query.NewBatch().Add("d", op).Transactional(), `operation "d": ` + call + " is no part of a transaction"},
			{query.NewBatch().Add("a", query.SubBatch(single)), `operation "a": ` + inside},
			{query.NewBatch().Add("a", query.ForEach([]any{1}, "x", single)), `operation "a": ` + inside},
			{query.NewBatch().Add("a", query.Subscribe(query.Watch("t")).DeliverBatch(query.SubBatch(single))), `operation "a": DeliverBatch: ` + inside},
		}
		if !control.allowsWhen {
			rows = append(rows,
				row{query.NewBatch().Add("a", list).Add("d", op, query.DependsOn("a")), `operation "d": ` + call + " does not support execution conditions or dependencies"},
				row{query.NewBatch().Add("d", op, query.When(query.Literal(1).Eq(1))), `operation "d": ` + call + " does not support execution conditions or dependencies"},
			)
		} else {
			request := query.ExecuteRequest("app", query.NewBatch().Add("d", op, query.When(query.Literal(1).Eq(1))))
			if _, err := request.Named(); err != nil {
				t.Errorf("%s should allow When: %v", call, err)
			}
		}
		for _, row := range rows {
			checkRefusal(t, query.ExecuteRequest("app", row.batch), row.want)
		}
	}
}

func TestRefusalsOfRequests(t *testing.T) {
	for _, row := range []struct {
		request request
		want    string
	}{
		{admin.Request{}, "the request is empty: a variable of the type Request was never set"},
		{admin.Request{}.Confirm(), "the request is empty: a variable of the type Request was never set"},
		{admin.StatusRequest().Confirm(), "StatusRequest: Confirm: the server asks for no confirmation of this request"},
		{admin.DDLOpStatusRequest("", "b", "c", recordID), `DDLOpStatusRequest "c": db: a database has no name`},
		{admin.DDLOpStatusRequest("a", "b", "c", value.RecordID{}), `DDLOpStatusRequest "c": id: the id is empty: it is the one given to RequestID, or the one in the reply`},
		{admin.CreateScramUserRequest("a", ""), `CreateScramUserRequest "a": password: the password is empty`},
		{admin.CreateScramUserRequest("a", secretText, "").Confirm(), `CreateScramUserRequest "a": roles: name 0: a role has no name`},
		{admin.CreateScramUserRequest("a", secretText, "b", "replicator").Confirm(), `CreateScramUserRequest "a": roles: name 1: ` + noReplicator},
		{admin.CreateScramUserRequest("a", secretText, "superuser"), `CreateScramUserRequest "a": roles: name 0: ` + noSuperuser},
		{admin.GrantSuperuserRequest(""), "GrantSuperuserRequest: a user has no name"},
		{admin.RevokeSuperuserRequest(""), "RevokeSuperuserRequest: a user has no name"},
		{admin.GrantReplicatorRequest(""), "GrantReplicatorRequest: a user has no name"},
		{admin.RevokeReplicatorRequest(""), "RevokeReplicatorRequest: a user has no name"},
		{admin.KickSessionRequest("", 1), "KickSessionRequest: a user has no name"},
		{admin.ListAuthKeysRequest(admin.ForUser("")), "ListAuthKeysRequest: ForUser: a user has no name"},
		{admin.RevokeAuthKeyRequest("a b"), "RevokeAuthKeyRequest: id: the id of a key has 1 to 64 of the characters A-Z, a-z, 0-9, _ and -"},
		{admin.RevokeAuthKeyRequest("é"), "RevokeAuthKeyRequest: id: the id of a key has 1 to 64 of the characters A-Z, a-z, 0-9, _ and -"},
		{admin.RevokeAuthKeyRequest(strings.Repeat("a", 65)), "RevokeAuthKeyRequest: id: the id of a key has 1 to 64 of the characters A-Z, a-z, 0-9, _ and -"},
		{admin.ReplHelloRequest(""), "ReplHelloRequest: a node has no name"},
		{admin.ReplHelloRequest("a", ""), `ReplHelloRequest "a": capabilities: name 0: a capability has no name`},
		{admin.ReplPullRequest("a", "b", 0, 0), `ReplPullRequest "b": limit: it is at least 1, not 0`},
		{admin.ReplPullRequest("a", "b", 0, 1, admin.WaitForChanges(time.Microsecond)),
			`ReplPullRequest "b": WaitForChanges: 1µs is not a number of whole milliseconds`},
		{admin.ReplPullRequest("a", "b", 0, 1, admin.WaitForChanges(50*24*time.Hour)), `ReplPullRequest "b": WaitForChanges: 1200h0m0s is too long`},
	} {
		checkRefusal(t, row.request, row.want)
	}
}

// Nothing that a log may get has a value in it, and every type says what it is.
func TestPrinting(t *testing.T) {
	secret := ddl.Rule(name, ddl.String).OneOf(secretText).Default(secretText)
	for _, row := range []struct {
		given any
		want  string
	}{
		{ddl.Op{}, "empty{}"},
		{ddl.CreateTable("a").Repo("b").Schema(secret), `ddl.CreateTableOp{CreateTable "b", "a"}`},
		{ddl.CreateTable("a").Repo("main"), `ddl.CreateTableOp{CreateTable "a"}`},
		{ddl.RenameDatabase("a", "b"), `ddl.Op{RenameDatabase "a"}`},
		{ddl.ListDatabases(), "ddl.Op{ListDatabases}"},
		{ddl.DescribeTable("a"), `ddl.ScopedOp{DescribeTable "a"}`},
		{ddl.CreateRepo("a"), `ddl.CreateRepoOp{CreateRepo "a"}`},
		{ddl.AddSchemaRule("a", secret), `ddl.AddSchemaRuleOp{AddSchemaRule "a"}`},
		{ddl.CreateFunction("a", ddl.Source(secretText)).SecretGrants(secretText), `ddl.CreateFunctionOp{CreateFunction "a"}`},
		{ddl.CheckFunction(ddl.Source(secretText)), "ddl.CheckFunctionOp{CheckFunction}"},
		{ddl.Source(secretText), "ddl.Code{source}"},
		{ddl.Module([]byte(secretText)), "ddl.Code{wasm}"},
		{ddl.CreateIndex("a", "b", ddl.Hash(age)), `ddl.CreateIndexOp{CreateIndex "b"}`},
		{ddl.Sorted(age), "ddl.IndexKind{Sorted}"},
		{secret, "ddl.FieldRule{}"},
		{ddl.KeepAll(), "ddl.Retention{}"},
		{ddl.ChangesSince(5), "ddl.ChangesSinceOp{ChangesSince}"},
		{admin.CreateUser("a", secretText).Confirm(), `admin.CreateUserOp{CreateUser "a"}`},
		{admin.GrantRole("a", "b"), `admin.GatedOp{GrantRole "a"}`},
		{admin.DropGroup(admin.GroupWithID(5)), "admin.DropOp{DropGroup}"},
		{admin.GroupWithID(5), "admin.Group{id 5}"},
		{admin.GroupNamed("a"), `admin.Group{name "a"}`},
		{admin.Database("a"), "admin.Resource{database}"},
		{admin.WholeDatabase("a"), "admin.Scope{WholeDatabase}"},
		{admin.StreamOf(admin.WholeDatabase("a")), "admin.Stream{}"},
		{admin.Subscription{Upstream: secretText, Publication: "a", Profile: "b"}, `admin.Subscription{publication "a", profile "b"}`},
		{admin.StartBackup(secretText), "admin.Op{StartBackup}"},
		{admin.ListShapeStats("a"), `admin.ListShapeStatsOp{ListShapeStats "a"}`},
		{admin.ReadLog().Containing(secretText), "admin.ReadLogOp{ReadLog}"},
		{admin.ReadAudit().User(secretText), "admin.ReadAuditOp{ReadAudit}"},
		{admin.ServerMetrics().NamePrefix(secretText), "admin.ServerMetricsOp{ServerMetrics}"},
		{admin.CreateScramUserRequest("a", secretText), `admin.Request{CreateScramUserRequest "a"}`},
		{admin.DDLOpStatusRequest("a", "b", "c", recordID), `admin.Request{DDLOpStatusRequest "b", "c"}`},
		{draft.TouchNames("a", incarnation, secretText), "draft.DictionaryOp{TouchNames}"},
		{admin.StatusRequest(), "admin.Request{StatusRequest}"},
		{admin.Request{}, "empty{}"},
	} {
		for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%q", "%x"} {
			if got := fmt.Sprintf(verb, row.given); got != row.want {
				t.Errorf("%s: got %s, want %s", verb, got, row.want)
			}
		}
	}
}

// hidden is a struct of a program that has a builder in a field without a capital letter.
// Package fmt prints such a field without asking the builder for its Format.
type hidden struct{ held any }

func TestPrintingInsideOfAStruct(t *testing.T) {
	user := admin.CreateUser("ann", secretText).Confirm()
	code := ddl.Source(secretText)
	batch := query.NewBatch().Add("a", user)
	watch := query.Subscribe(query.Watch("t").Where(name.Eq(secretText)))
	changed := migration.New("m", 1, "", ddl.CreateFunction("f", code), ddl.CreateTable("t").Schema(ddl.Rule(name, ddl.String).Default(secretText)))
	for _, builder := range []any{
		user, &user, []admin.CreateUserOp{user},
		admin.CreateScramUserRequest("ann", secretText),
		query.ExecuteRequest("app", batch), batch, &batch, query.NewBatch().TextID(secretText),
		query.SubBatch(batch), query.SubBatch(query.NewBatch()).Bind("x", secretText), query.NewBatch().Add("b", query.SubBatch(batch)),
		query.ForEach([]any{1}, "x", batch), query.ForEach([]any{secretText}, "x", query.NewBatch()),
		watch, watch.DeliverBatch(query.SubBatch(batch)), query.Branch{Alias: "a", Op: user},
		code, ddl.CreateFunction("f", code), ddl.CheckFunction(code),
		ddl.Rule(name, ddl.String).OneOf(secretText),
		changed, migration.Apply(recordID, migration.NoneApplied(), 0, changed),
	} {
		inside := hidden{builder}
		for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%q"} {
			if got := fmt.Sprintf(verb, inside); strings.Contains(got, secretText) || strings.Contains(got, "password") {
				t.Errorf("%s of %T: %s", verb, inside.held, got)
			}
		}
	}
}
