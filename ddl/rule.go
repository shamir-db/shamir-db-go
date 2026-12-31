package ddl

import (
	"fmt"
	"math"
	"math/big"

	"github.com/shamir-db/shamir-db-go/internal/named/draft"
	"github.com/shamir-db/shamir-db-go/internal/named/form"
	"github.com/shamir-db/shamir-db-go/internal/named/tree"
	"github.com/shamir-db/shamir-db-go/query"
	"github.com/shamir-db/shamir-db-go/value"
)

// FieldType is the type that a rule asks of a field.
type FieldType string

// The types of a field. There is none for a decimal: it is kept as a text or as an integer
// of a smaller unit.
const (
	String FieldType = "string"
	// Int is an integer of 64 bits with a sign, Float a number of 64 bits with a fraction. An
	// integer does not pass for a Float.
	Int   FieldType = "int"
	Float FieldType = "f64"
	Bool  FieldType = "bool"
	// Bytes is a []byte, List a list of anything, see ArrayOf, and Map an object inside of the
	// record.
	Bytes FieldType = "bin"
	List  FieldType = "list"
	Map   FieldType = "map"
	// Null takes nothing but null.
	Null FieldType = "null"
	// Any takes every type, for a rule that asks something else.
	Any FieldType = "any"
)

func (t FieldType) part() form.Part {
	return draft.OneOf(t, String, Int, Float, Bool, Bytes, List, Map, Null, Any)
}

// FieldRule is what a table asks of one field of its records, on every write. Records that
// were there before are not looked at. A step may be given again: the last one counts.
type FieldRule struct {
	made draft.Object
	kind FieldType
}

// Rule begins a rule: the field may be missing, but not of another type.
//
//	ddl.Rule(query.Field("state"), ddl.String).OneOf("open", "paid", "void").Default("open")
func Rule(field query.FieldPath, kind FieldType) FieldRule {
	made := draft.Part("ddl.FieldRule",
		"path", "type", "required", "nullable", "unsigned", "min", "max", "len", "max_len", "min_len", "one_of",
		"default", "array_of", "scalar", "format", "compare", "foreign_key", "unique", "auto_now", "auto_now_add",
	)
	return FieldRule{made: made.Put("path", path(field), "field").Put("type", kind.part(), "type"), kind: kind}
}

// Format shows the type only: a rule has values.
func (r FieldRule) Format(state fmt.State, _ rune) { r.made.Show(state) }

func (r FieldRule) set(name string, tree any) FieldRule {
	r.made = r.made.Set(name, tree)
	return r
}

func (r FieldRule) put(call, name string, part form.Part) FieldRule {
	r.made = r.made.Put(name, part, call)
	return r
}

// part is the finished rule. Only now it is known which bounds count.
func (r FieldRule) part() form.Part {
	switch {
	case isAbove(r.made.Get("min"), r.made.Get("max")):
		r.made = r.made.Note(form.Refuse("Min is more than Max, so no number would do"))
	case isAbove(r.made.Get("min_len"), r.made.Get("max_len")):
		r.made = r.made.Note(form.Refuse("MinLen is more than MaxLen, so no length would do"))
	}
	return r.made.Part()
}

// isAbove reports whether both bounds are given and the least is more than the greatest.
func isAbove(least, most any) bool {
	low, high := number(least), number(most)
	return low != nil && high != nil && low.Cmp(high) > 0
}

// number gives a bound with all of its digits, which a float64 has not for every integer.
func number(bound any) *big.Float {
	switch bound := bound.(type) {
	case int64:
		return new(big.Float).SetInt64(bound)
	case uint64:
		return new(big.Float).SetUint64(bound)
	case float64:
		return big.NewFloat(bound)
	}
	return nil
}

// Required asks for the field to be there.
func (r FieldRule) Required() FieldRule { return r.set("required", true) }

// Nullable allows null beside the type.
func (r FieldRule) Nullable() FieldRule { return r.set("nullable", true) }

// Unsigned asks for an integer that is not negative.
func (r FieldRule) Unsigned() FieldRule { return r.set("unsigned", true) }

// Min asks for a number of at least this one.
func (r FieldRule) Min(least int64) FieldRule { return r.set("min", least) }

// Max asks for a number of at most this one.
func (r FieldRule) Max(most int64) FieldRule { return r.set("max", most) }

// MinFloat is Min with a fraction.
func (r FieldRule) MinFloat(least float64) FieldRule { return r.put("MinFloat", "min", finite(least)) }

// MaxFloat is Max with a fraction.
func (r FieldRule) MaxFloat(most float64) FieldRule { return r.put("MaxFloat", "max", finite(most)) }

func finite(number float64) form.Part {
	if math.IsNaN(number) || math.IsInf(number, 0) {
		return form.Part{Err: form.Refuse("NaN and the infinities are no bounds")}
	}
	return form.Part{Tree: number}
}

// Len asks for a text, a list or a map of exactly this length.
func (r FieldRule) Len(length uint64) FieldRule { return r.set("len", length) }

// MinLen asks for a length of at least this one.
func (r FieldRule) MinLen(least uint64) FieldRule { return r.set("min_len", least) }

// MaxLen asks for a length of at most this one.
func (r FieldRule) MaxLen(most uint64) FieldRule { return r.set("max_len", most) }

// OneOf allows only these values, which are data as in a record. A slice is spread:
// OneOf(query.List(states)...).
func (r FieldRule) OneOf(values ...any) FieldRule {
	part := form.Value(values, form.Data)
	items, _ := part.Tree.([]any)
	if len(values) == 0 {
		part.Err = form.Refuse("no value is given, so none would be allowed")
	}
	for i, item := range items {
		if _, isList := item.([]any); isList && part.Err == nil && r.kind != List && r.kind != Any {
			part.Err = form.In(form.Refuse("the field is no list: spread a slice, OneOf(query.List(values)...)"), form.Item("item", i))
		}
	}
	return r.put("OneOf", "one_of", part)
}

// Default is stored when an inserted record has no such field: a constant, which may be a
// list of constants, or a function of constants, such as query.Fn("datetime/now"), which
// gives milliseconds since 1970. It works only for a field of the record itself, and in a
// migration only with a constant that is not null.
//
// Default(nil) stores null, so that the field is there: a rule without a default leaves it out.
// The rule has to be Nullable then, or no record without the field would be taken.
func (r FieldRule) Default(given any) FieldRule {
	part := form.Value(given, form.Operand)
	if part.Err == nil {
		part.Err = noDefault(part.Tree, "")
	}
	return r.put("Default", "default", part)
}

// Where a part of a default stands: an argument of a function, or an item of a list.
const (
	asArgument = "argument"
	asItem     = "item"
)

// noDefault says why the server would refuse a default. All that it works out are functions
// of constants, and none inside of a list.
func noDefault(node any, inside string) error {
	switch node := node.(type) {
	case []any:
		if inside == asArgument {
			return form.Refuse("a function of a default takes no list")
		}
		return noDefaults(node, asItem)
	case value.Object:
		if call, isCall := form.Single(node, "$fn"); isCall {
			if inside == asItem {
				return form.Refuse("a list that is a default has only constants, no function")
			}
			// Without arguments the call is only the name.
			called, _ := tree.Get(call, "name")
			given, _ := tree.Get(call, "args")
			name, _ := called.(string)
			items, _ := given.([]any)
			return form.In(noDefaults(items, asArgument), form.Quote("Fn", name))
		}
		for _, member := range node {
			switch member.Name {
			case "$query", "$param", "$event":
				return form.Refuse("a default is worked out for records of later requests, which have no Result, Param or Event of this one")
			}
		}
		return form.Refuse("a default is a constant that is no map, or a function of constants: the server works out nothing else")
	}
	return nil
}

func noDefaults(parts []any, inside string) error {
	for i, part := range parts {
		if err := noDefault(part, inside); err != nil {
			return form.In(err, form.Item(inside, i))
		}
	}
	return nil
}

// ArrayOf asks for a list of items of this type.
func (r FieldRule) ArrayOf(kind FieldType) FieldRule {
	return r.put("ArrayOf", "array_of", kind.part())
}

// Scalar asks a scalar function of the server, one that query.Fn knows and that says true or
// false to a value: `validate/is_ipv4`. When there is no such function every value is
// refused.
func (r FieldRule) Scalar(function string) FieldRule {
	err := form.Function(function, "validate/is_ipv4", "cannot be asked here")
	return r.put("Scalar", "scalar", form.Part{Tree: function, Err: err})
}

// TextFormat is a form that a text may have.
type TextFormat string

// The forms of a text.
const (
	Email TextFormat = "email"
	// URL begins with http:// or https://.
	URL  TextFormat = "url"
	UUID TextFormat = "uuid"
	// Date is a day, 2026-12-31, or a time as time.RFC3339 writes it.
	Date TextFormat = "date"
)

// TextFormat asks for a text of this form.
func (r FieldRule) TextFormat(format TextFormat) FieldRule {
	return r.put("TextFormat", "format", draft.OneOf(format, Email, URL, UUID, Date))
}

// Comparison is how a field compares with another one.
type Comparison string

// The comparisons.
const (
	Less           Comparison = "<"
	LessOrEqual    Comparison = "<="
	Equal          Comparison = "=="
	NotEqual       Comparison = "!="
	GreaterOrEqual Comparison = ">="
	Greater        Comparison = ">"
)

// Compare asks for a value that compares so with another field of the same record: the end
// of something is Compare(GreaterOrEqual, query.Field("begin")).
func (r FieldRule) Compare(how Comparison, other query.FieldPath) FieldRule {
	compared := draft.Part("ddl.FieldRule", "other", "op").Put("other", path(other), "other").
		Put("op", draft.OneOf(how, Less, LessOrEqual, Equal, NotEqual, GreaterOrEqual, Greater), "how")
	return r.put("Compare", "compare", compared.Part())
}

// Unique lets no two records have the same value. It works only for a field of the record
// itself, which needs a Hash or a Unique index first; while it has one, a write is quick.
func (r FieldRule) Unique() FieldRule { return r.set("unique", true) }

// AutoNowAdd stores the time of the insert unless the record has a value. It counts in
// nanoseconds since 1970, a million times as many as query.Fn("datetime/now"), and works
// only for a field of the record itself.
func (r FieldRule) AutoNowAdd() FieldRule { return r.set("auto_now_add", true) }

// AutoNow stores the time of every write, whatever the record has. The number and the field
// are as with AutoNowAdd.
func (r FieldRule) AutoNow() FieldRule { return r.set("auto_now", true) }

// ReferenceAction is what becomes of a record when the one that it points at changes.
type ReferenceAction string

// The actions.
const (
	// Restrict refuses the change.
	Restrict ReferenceAction = "restrict"
	// Cascade removes the record too, or gives it the new value.
	Cascade ReferenceAction = "cascade"
	// SetNull empties the field.
	SetNull ReferenceAction = "set_null"
	// NoAction does nothing: the field then points at nothing.
	NoAction ReferenceAction = "no_action"
)

func (a ReferenceAction) part() form.Part {
	return draft.OneOf(a, Restrict, Cascade, SetNull, NoAction)
}

// ReferenceOption says what a foreign key does when the other record changes.
type ReferenceOption func(*reference)

type reference struct{ made draft.Object }

// OnDelete is what happens when the other record is removed: Restrict without it.
func OnDelete(action ReferenceAction) ReferenceOption {
	return func(r *reference) { r.made = r.made.Put("on_delete", action.part(), "OnDelete") }
}

// OnUpdate is what happens when the other field gets another value: NoAction without it.
func OnUpdate(action ReferenceAction) ReferenceOption {
	return func(r *reference) { r.made = r.made.Put("on_update", action.part(), "OnUpdate") }
}

// ForeignKey asks for a value that a record of another table has in this field. That table
// is in the same repository, and its field needs a Hash or a Unique index first. A table may
// point at itself, but then not with OnDelete(Cascade).
func (r FieldRule) ForeignKey(table string, field query.FieldPath, options ...ReferenceOption) FieldRule {
	other := path(field)
	if names, _ := other.Tree.([]any); other.Err == nil {
		if len(names) > 1 {
			other.Err = form.Refuse("it points at a field of the record itself, not at one inside of it")
		} else {
			other.Tree = names[0]
		}
	}
	key := reference{draft.Part("ddl.ReferenceOption", "ref_table", "ref_field", "on_delete", "on_update")}
	key.made = key.made.Put("ref_table", draft.Name(table, "a table"), "table").Put("ref_field", other, "field").Set("on_delete", string(Restrict))
	form.Apply(&key, options)
	return r.put("ForeignKey", "foreign_key", key.made.Part())
}

// ruleList takes the rules of a table, at least one; instead says what is done without any.
func ruleList(rules []FieldRule, instead string) form.Part {
	if len(rules) == 0 {
		return form.Part{Err: form.Refuse("no rule is given: %s", instead)}
	}
	list := make([]any, len(rules))
	for i, rule := range rules {
		part := rule.part()
		if part.Err != nil {
			return form.Part{Err: form.In(part.Err, form.Item("rule", i))}
		}
		list[i] = part.Tree
	}
	return form.Part{Tree: list}
}

// SetTableSchemaOp replaces the rules of a table.
type SetTableSchemaOp struct {
	operation
	step
}

// SetTableSchema gives a table exactly these rules, at least one. The rules that it had
// before and that are not among them are gone, and the server asks for no confirmation.
func SetTableSchema(table string, rules ...FieldRule) SetTableSchemaOp {
	return tableSchema("SetTableSchema", table, ruleList(rules, "ClearTableSchema removes all that the table has"))
}

// ClearTableSchema removes all rules of a table, foreign keys and uniqueness included. The
// server asks for no confirmation.
func ClearTableSchema(table string) SetTableSchemaOp {
	return tableSchema("ClearTableSchema", table, form.Part{Tree: []any{}})
}

func tableSchema(call, table string, rules form.Part) SetTableSchemaOp {
	made := draft.Operation("ddl.SetTableSchemaOp", call, "set_table_schema", "repo", "schema", "expected_version")
	made = made.Named("set_table_schema", table, "a table").Set("repo", mainRepo)
	return SetTableSchemaOp{operation: operation{made.Put("schema", rules)}}
}

// Repo takes the table of this name in another repository.
func (op SetTableSchemaOp) Repo(name string) SetTableSchemaOp {
	op.made = inRepo(op.made, name)
	return op
}

// ExpectedVersion refuses the change when the rules have another version by now. The
// version is that of a reply to GetTableSchema.
func (op SetTableSchemaOp) ExpectedVersion(version uint64) SetTableSchemaOp {
	op.made = op.made.Set("expected_version", version)
	return op
}

// AddSchemaRuleOp adds a rule to a table.
type AddSchemaRuleOp struct {
	operation
	step
}

// AddSchemaRule adds a rule to a table. It replaces the one that the field had.
func AddSchemaRule(table string, rule FieldRule) AddSchemaRuleOp {
	made := draft.Operation("ddl.AddSchemaRuleOp", "AddSchemaRule", "add_schema_rule", "repo", "rule")
	made = made.Named("add_schema_rule", table, "a table").Set("repo", mainRepo)
	return AddSchemaRuleOp{operation: operation{made.Put("rule", rule.part(), "rule")}}
}

// Repo takes the table of this name in another repository.
func (op AddSchemaRuleOp) Repo(name string) AddSchemaRuleOp {
	op.made = inRepo(op.made, name)
	return op
}

// RemoveSchemaRuleOp removes a rule of a table.
type RemoveSchemaRuleOp struct {
	operation
	step
}

// RemoveSchemaRule removes the rule for a field. The server asks for no confirmation.
func RemoveSchemaRule(table string, field query.FieldPath) RemoveSchemaRuleOp {
	made := draft.Operation("ddl.RemoveSchemaRuleOp", "RemoveSchemaRule", "remove_schema_rule", "repo", "path")
	made = made.Named("remove_schema_rule", table, "a table").Set("repo", mainRepo)
	return RemoveSchemaRuleOp{operation: operation{made.Put("path", path(field), "field")}}
}

// Repo takes the table of this name in another repository.
func (op RemoveSchemaRuleOp) Repo(name string) RemoveSchemaRuleOp {
	op.made = inRepo(op.made, name)
	return op
}

// GetTableSchema gives the rules of a table and their version.
func GetTableSchema(table string) ScopedOp {
	made := newScoped("GetTableSchema", "get_table_schema", "repo")
	return ScopedOp{operation{made.Named("get_table_schema", table, "a table")}}
}

// A refusal of what only the server knows, such as a name that no field can have, is
// placed in the same words as the mistakes above.
func init() {
	rule := map[string]form.Word{
		"path": {Step: "field"}, "one_of": {Step: "OneOf", Inside: form.InsideRecord},
		"default": {Step: "Default", Inside: form.InsideValue},
		"compare": {Step: "Compare"}, "foreign_key": {Step: "ForeignKey"},
	}
	schema := form.Word{Step: "Schema", Item: "rule", Members: rule}
	form.Speak("create_table", form.Vocabulary{Call: "CreateTable", Named: true, Members: map[string]form.Word{"schema": schema}})
	schema.Step = ""
	form.Speak("set_table_schema", form.Vocabulary{Call: "SetTableSchema", Named: true, Members: map[string]form.Word{"schema": schema}})
	form.Speak("add_schema_rule", form.Vocabulary{Call: "AddSchemaRule", Named: true, Members: map[string]form.Word{
		"rule": {Step: "rule", Members: rule},
	}})
	form.Speak("remove_schema_rule", form.Vocabulary{Call: "RemoveSchemaRule", Named: true, Members: map[string]form.Word{"path": {Step: "field"}}})
	form.Speak("create_index", form.Vocabulary{Call: "CreateIndex", Named: true, Members: map[string]form.Word{
		"fields": {Item: "field"}, "include": {Step: "Include", Item: "field"},
	}})
}
