package query

import (
	"fmt"

	"github.com/shamir-db/shamir-db-go/internal/ids/layout/writing"
	"github.com/shamir-db/shamir-db-go/internal/named/form"
	"github.com/shamir-db/shamir-db-go/internal/named/tree"
	"github.com/shamir-db/shamir-db-go/value"
)

// Record is a record to write: a map of its fields, a value.Object, whose fields keep their
// order, a struct whose fields have the tag `shamir`, or a pointer to one of these. A value in it
// is data or an expression, see the package comment.
//
// The type system of Go has no word for such a struct, so any type is accepted here, and one that
// is no record is a mistake like others: the request is refused before it is sent.
type Record any

// InsertOp is the operation that Insert makes. Its answer has the new records.
type InsertOp struct {
	first    form.First
	table    form.Table
	records  []any
	fields   []any
	returns  bool
	conflict []any
}

// Insert adds records, at least one, to a table of the repository `main`. A slice of them is
// given as Insert("users", records...), or as it is, Insert("users", records).
//
// A FieldPath in a record can stand only in the arguments of a function, Fn: it reads a
// field of the same new record. The record id, `_id`, is given by the server and refused as
// a field of a map here, in Update and in Upsert: leave it out of a record that came from a
// reply. In a struct the field for the id has to be empty here: a record that was read is
// changed by Update or Upsert, and to add a copy of it clear the field.
// The server also takes no new record with a field `$ref`, `$query`, `$fn`, `$expr`, `$cond`,
// `$param` or `$event`, however deep.
func Insert[R Record](into string, records ...R) InsertOp {
	var op InsertOp
	op.table = op.first.Table(into, "Insert")
	trees, err := writing.NewRecords(records)
	if err == nil && len(trees) == 0 {
		op.first.Note(form.Refuse("there is no record to insert"), "Insert")
	}
	op.first.Note(err)
	op.records = trees
	return op
}

// Repo takes the table of this name in another repository.
func (op InsertOp) Repo(name string) InsertOp {
	op.table = op.first.InRepo(op.table, name)
	return op
}

// Returning gives back only these fields of each new record. Without it, and without
// fields, a record comes back whole.
func (op InsertOp) Returning(fields ...FieldPath) InsertOp {
	op.fields, op.returns = returned(&op.first, fields, true), true
	return op
}

// OnConflictSelect makes the insert a get-or-create: where a record with the same values
// of these fields exists already, that one is given back and nothing is written. They are
// exactly the fields of one unique index, and every new record has them.
func (op InsertOp) OnConflictSelect(target ...FieldPath) InsertOp {
	const step = "OnConflictSelect"
	if len(target) == 0 {
		op.first.Note(form.Refuse("it needs the fields of a unique index"), step)
	}
	op.conflict = make([]any, len(target))
	seen := map[string]bool{}
	for i, field := range target {
		name, err := field.single()
		switch {
		case field.identity:
			err = form.Refuse("no unique index has it")
		case err == nil && seen[field.names[0]]:
			err = form.Refuse("the field is given twice")
		case err == nil:
			seen[field.names[0]] = true
		}
		op.first.Note(err, step, field.step())
		op.conflict[i] = name
	}
	return op
}

// Format shows the table, and none of the values.
func (op InsertOp) Format(state fmt.State, _ rune) {
	form.Show(state, "query.InsertOp", op.table.String())
}

// Operation is for the packages of this module.
func (op InsertOp) Operation() form.Part {
	var o form.Object
	o.Fail(op.first.Err)
	o.Put("insert_into", op.table.Part(), "Insert")
	o.Set("values", op.records)
	if op.returns {
		o.Set("select", selected(op.fields))
	}
	if op.conflict != nil {
		o.Set("on_conflict", value.Object{{Name: "target", Value: op.conflict}, {Name: "action", Value: "select"}})
	}
	return o.Part()
}

// returned are the fields that a write gives back. Only an insert has the record id.
func returned(first *form.First, fields []FieldPath, isInsert bool) []any {
	names := make([]any, len(fields))
	for i, field := range fields {
		name, err := field.single()
		if field.identity && !isInsert {
			err = form.Refuse("only Insert gives the record id back; here the server would leave it out: read it before")
		}
		first.Note(err, "Returning", field.step())
		names[i] = name
	}
	return names
}

// selected is the choice of returned fields; none is the whole record.
func selected(fields []any) value.Object {
	if len(fields) == 0 {
		return value.Object{}
	}
	return value.Object{{Name: "fields", Value: fields}}
}

// ReturnMode says which records an update gives back.
type ReturnMode string

// The modes of UpdateOp.Returning.
const (
	// ReturnChanged gives the records that the update has changed.
	ReturnChanged ReturnMode = "changed"
	// ReturnUnchanged gives those that were chosen and that had the values already.
	ReturnUnchanged ReturnMode = "unchanged"
	// ReturnAll gives both.
	ReturnAll ReturnMode = "all"
)

// UpdateOp is the operation that Update and UpdateAll make. Its answer has no records unless
// Returning asks for them.
type UpdateOp struct {
	first   form.First
	table   form.Table
	changes any
	// where is nil when every record is changed.
	where   *Filter
	mode    ReturnMode
	fields  []any
	version *uint64
}

// Update sets fields of the records that the filter chooses and keeps their other fields.
// A map or a list is one value: the new one replaces the old one whole.
//
// Fields in the changes are not those of the stored record. A FieldPath can stand only in
// the arguments of Fn, and reads what this very call sets: {"name": "New", "old":
// Fn("strings/lower", Field("name"))} stores "new" as `old`. To go on from a stored value,
// such as a counter, read the record first: take the value from its Result in the same
// batch, or calculate and write with ExpectedVersion.
//
// The changes are a Record, or an expression that gives one: Param in a loop over records, or a
// row of a Result, which sets all of its fields. That row has to be read without Select, and when
// there is none the update fails. A whole Result is one record only when it is that of a Call.
//
// A struct sets all of its fields, empty ones too unless they have the option omitzero. So it is
// for a record that was read whole into this type, without Select: what the read has not given is
// written as zero or null. Fields that nobody has changed are written back in the kind of their
// Go type, an integer that was read into a float64 as a float. A struct inside replaces the stored
// object, with all members that it has no field for. For a few fields take a map. The record id
// that Decode has put into the struct is left out; it does not choose the record, the filter does.
func Update(name string, changes any, where Filter) UpdateOp {
	op := UpdateAll(name, changes)
	op.where = &where
	op.first.Note(where.Condition().Err, "where")
	return op
}

// UpdateAll is Update for every record of the table.
func UpdateAll(name string, changes any) UpdateOp {
	var op UpdateOp
	op.table = op.first.Table(name, "Update")
	part := writing.Record(changes, writing.Changed)
	op.first.Note(part.Err, "changes")
	op.changes = part.Tree
	return op
}

// Repo takes the table of this name in another repository.
func (op UpdateOp) Repo(name string) UpdateOp {
	op.table = op.first.InRepo(op.table, name)
	return op
}

// Returning gives records back: which ones, and which of their fields. Without fields a
// record comes back whole. The record id is not among them.
func (op UpdateOp) Returning(mode ReturnMode, fields ...FieldPath) UpdateOp {
	if mode == "" {
		op.first.Note(form.Refuse("the mode is empty: give ReturnChanged, ReturnUnchanged or ReturnAll"), "Returning")
	}
	op.mode, op.fields = mode, returned(&op.first, fields, false)
	return op
}

// ExpectedVersion refuses the whole update when a record that it would change has another
// version by now. The version is that of a read with WithVersion.
func (op UpdateOp) ExpectedVersion(version uint64) UpdateOp {
	op.version = &version
	return op
}

// Format shows the table, and none of the values.
func (op UpdateOp) Format(state fmt.State, _ rune) {
	form.Show(state, "query.UpdateOp", op.table.String())
}

// Operation is for the packages of this module.
func (op UpdateOp) Operation() form.Part {
	var o form.Object
	o.Fail(op.first.Err)
	o.Put("update", op.table.Part(), "Update")
	o.Set("set", op.changes)
	if op.where != nil {
		o.Put("where", op.where.Condition())
	}
	if op.mode != "" {
		o.Set("select", append(value.Object{{Name: "return_mode", Value: string(op.mode)}}, selected(op.fields)...))
	}
	if op.version != nil {
		o.Set("expected_version", *op.version)
	}
	return o.Part()
}

// UpsertOp is the operation that Upsert makes: it changes the record of a key, or adds it.
type UpsertOp struct {
	first       form.First
	table       form.Table
	key, record any
}

// Upsert sets the fields of the record whose fields are equal to those of the key, and
// adds a new record when there is none. The key is not added to the new record by itself.
// Without a unique index on the key two of these at once may add two records.
//
// The key is a map, a value.Object or an expression that gives one, with at least one field and
// without lists and objects in it. It is no struct: all of its fields have to be equal, so the
// empty ones of a struct would find nothing, and each call would add another record. For the record, and for fields in both, the same holds as for the changes
// of Update.
func Upsert(name string, key, record any) UpsertOp {
	var op UpsertOp
	op.table = op.first.Table(name, "Upsert")
	part := writing.Record(key, writing.Key)
	op.first.Note(part.Err, "key")
	op.key = part.Tree
	part = writing.Record(record, writing.Changed)
	op.first.Note(part.Err, "record")
	op.record = part.Tree
	return op
}

// Repo takes the table of this name in another repository.
func (op UpsertOp) Repo(name string) UpsertOp {
	op.table = op.first.InRepo(op.table, name)
	return op
}

// Format shows the table, and none of the values.
func (op UpsertOp) Format(state fmt.State, _ rune) {
	form.Show(state, "query.UpsertOp", op.table.String())
}

// Operation is for the packages of this module.
func (op UpsertOp) Operation() form.Part {
	var o form.Object
	o.Fail(op.first.Err)
	o.Put("set", op.table.Part(), "Upsert")
	o.Set("key", op.key)
	o.Set("value", op.record)
	return o.Part()
}

// DeleteOp is the operation that Delete and DeleteAll make. Its answer has no records unless
// Returning asks for them.
type DeleteOp struct {
	first   form.First
	table   form.Table
	where   Filter
	fields  []any
	returns bool
	version *uint64
}

// Delete removes the records of a table that the filter chooses.
func Delete(from string, where Filter) DeleteOp {
	op := DeleteOp{where: where}
	op.table = op.first.Table(from, "Delete")
	op.first.Note(where.Condition().Err, "where")
	return op
}

// DeleteAll is Delete for every record of the table. The request always has a filter, so
// this one compares a constant with itself.
func DeleteAll(from string) DeleteOp { return Delete(from, Literal(true).Eq(true)) }

// Repo takes the table of this name in another repository.
func (op DeleteOp) Repo(name string) DeleteOp {
	op.table = op.first.InRepo(op.table, name)
	return op
}

// Returning gives the removed records back, whole or only these fields of them. The record
// id is not among them.
func (op DeleteOp) Returning(fields ...FieldPath) DeleteOp {
	op.fields, op.returns = returned(&op.first, fields, false), true
	return op
}

// ExpectedVersion refuses the whole delete when one of the records has another version by
// now, see UpdateOp.ExpectedVersion.
func (op DeleteOp) ExpectedVersion(version uint64) DeleteOp {
	op.version = &version
	return op
}

// Format shows the table, and none of the values.
func (op DeleteOp) Format(state fmt.State, _ rune) {
	form.Show(state, "query.DeleteOp", op.table.String())
}

// Operation is for the packages of this module.
func (op DeleteOp) Operation() form.Part {
	var o form.Object
	o.Fail(op.first.Err)
	o.Put("delete_from", op.table.Part(), "Delete")
	o.Put("where", op.where.Condition())
	if op.returns {
		o.Set("select", selected(op.fields))
	}
	if op.version != nil {
		o.Set("expected_version", *op.version)
	}
	return o.Part()
}

// CallOp is the operation that Call makes. What the function returns is the Value of the
// result.
type CallOp struct {
	first form.First
	name  string
	// repo is empty for `main`.
	repo string
	args []any
}

// Call runs a stored procedure with these arguments. The functions that are built in,
// such as `strings/upper`, are called by Fn inside of a query.
func Call(name string, args ...any) CallOp {
	op := CallOp{name: name}
	op.first.Note(form.Name(name, "a function"))
	items, err := form.Values(args, "argument")
	op.first.Note(err)
	op.args = items
	return op
}

// Repo is the repository in which the function works, `main` without it.
func (op CallOp) Repo(name string) CallOp {
	op.first.Note(form.Name(name, "a repository"), "Repo")
	op.repo = name
	return op
}

// Format shows the function, and none of the values.
func (op CallOp) Format(state fmt.State, _ rune) {
	form.Show(state, "query.CallOp", tree.Quote(op.name))
}

// Operation is for the packages of this module.
func (op CallOp) Operation() form.Part {
	if op.name == "" && op.first.Err == nil {
		return form.Part{Err: form.Refuse("the call is empty: a CallOp is made by Call")}
	}
	var o form.Object
	o.Fail(form.In(op.first.Err, form.Quote("Call", op.name)))
	o.Set("call", op.name)
	if op.repo == "" {
		op.repo = mainRepo
	}
	o.Set("repo", op.repo)
	if len(op.args) > 0 {
		o.Set("params", op.args)
	}
	return o.Part()
}

// mainRepo is the repository of what names none.
const mainRepo = "main"
