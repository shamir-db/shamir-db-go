package query

import (
	"fmt"

	"github.com/shamir-db/shamir-db-go/internal/named/form"
	"github.com/shamir-db/shamir-db-go/value"
)

// Record is a record to write: a map of its fields, or a value.Object, whose fields keep
// their order. A value in it is data or an expression, see the package comment.
type Record interface {
	map[string]any | value.Object
}

// Change is a Record, or an expression that gives one: Param of a loop over records.
type Change interface {
	map[string]any | value.Object | Expr
}

// InsertOp adds records.
type InsertOp struct {
	mistake
	table    table
	records  []any
	fields   []any
	returns  bool
	conflict []any
}

// Insert adds records to a table of the repository `main`. Several Go records in a slice
// are given as Insert("users", records...).
//
// A FieldPath in a record can stand only in the arguments of a function, Fn: it reads a
// field of the same new record.
func Insert[R Record](into string, records ...R) InsertOp {
	op := InsertOp{records: make([]any, len(records))}
	op.table = op.start(into, "insert_into")
	if len(records) == 0 {
		op.note(form.Refuse("there is no record to insert"))
	}
	for i, record := range records {
		part := form.Value(record, form.Stored)
		op.note(part.Err, fmt.Sprintf("record %d", i))
		op.records[i] = part.Tree
	}
	return op
}

// Repo takes the table of this name in another repository.
func (op InsertOp) Repo(name string) InsertOp {
	op.inRepo(&op.table, name)
	return op
}

// Returning gives back only these fields of each new record. Without it, and without
// fields, a record comes back whole.
func (op InsertOp) Returning(fields ...FieldPath) InsertOp {
	op.fields, op.returns = op.returned(fields), true
	return op
}

// OnConflictSelect makes the insert a get-or-create: where a record with the same values
// of these fields exists already, that one is given back and nothing is written. They are
// exactly the fields of one unique index, and every new record has them.
func (op InsertOp) OnConflictSelect(target ...string) InsertOp {
	const step = "on_conflict"
	if len(target) == 0 {
		op.note(form.Refuse("it needs the fields of a unique index"), step)
	}
	op.conflict = make([]any, len(target))
	seen := map[string]bool{}
	for i, name := range target {
		op.note(form.Name(name, "a field"), step)
		if seen[name] {
			op.note(form.Refuse("%s is given twice", form.Quote("the field", name)), step)
		}
		seen[name] = true
		op.conflict[i] = name
	}
	return op
}

// Operation is for the packages of this module.
func (op InsertOp) Operation() form.Part {
	var o form.Object
	o.Fail(op.err)
	o.Put("insert_into", op.table.part())
	o.Set("values", op.records)
	if op.returns {
		o.Set("select", selected(op.fields))
	}
	if op.conflict != nil {
		o.Set("on_conflict", value.Object{{Name: "target", Value: op.conflict}, {Name: "action", Value: "select"}})
	}
	return o.Part()
}

// returned are the fields that a write gives back.
func (m *mistake) returned(fields []FieldPath) []any {
	names := make([]any, len(fields))
	for i, field := range fields {
		name, err := field.single()
		m.note(err, "returning", field.step())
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
	// ReturnUnchanged gives those that Where has chosen and that had the values already.
	ReturnUnchanged ReturnMode = "unchanged"
	// ReturnAll gives both.
	ReturnAll ReturnMode = "all"
)

// UpdateOp changes records.
type UpdateOp struct {
	mistake
	table   table
	changes any
	where   *Filter
	mode    ReturnMode
	fields  []any
	version *uint64
}

// Update sets fields of the records that Where chooses and keeps their other fields. A
// map or a list is one value: the new one replaces the old one whole.
//
// Without Where every record of the table is changed.
func Update[C Change](name string, changes C) UpdateOp {
	var op UpdateOp
	op.table = op.start(name, "update")
	part := form.Value(changes, form.Stored)
	op.note(part.Err, "set")
	op.changes = part.Tree
	return op
}

// Repo takes the table of this name in another repository.
func (op UpdateOp) Repo(name string) UpdateOp {
	op.inRepo(&op.table, name)
	return op
}

// Where adds conditions: a record has to meet all that were given.
func (op UpdateOp) Where(filters ...Filter) UpdateOp {
	op.where = op.add(op.where, filters, "where")
	return op
}

// Returning gives records back: which ones, and which of their fields. Without fields a
// record comes back whole.
func (op UpdateOp) Returning(mode ReturnMode, fields ...FieldPath) UpdateOp {
	if mode == "" {
		op.note(form.Refuse("the mode is empty: give ReturnChanged, ReturnUnchanged or ReturnAll"), "returning")
	}
	op.mode, op.fields = mode, op.returned(fields)
	return op
}

// ExpectedVersion refuses the whole update when a record that it would change has another
// version by now. The version is that of a read with WithVersion.
func (op UpdateOp) ExpectedVersion(version uint64) UpdateOp {
	op.version = &version
	return op
}

// Operation is for the packages of this module.
func (op UpdateOp) Operation() form.Part {
	var o form.Object
	o.Fail(op.err)
	o.Put("update", op.table.part())
	o.Set("set", op.changes)
	if op.where != nil {
		o.Put("where", op.where.part())
	}
	if op.mode != "" {
		o.Set("select", append(value.Object{{Name: "return_mode", Value: string(op.mode)}}, selected(op.fields)...))
	}
	if op.version != nil {
		o.Set("expected_version", *op.version)
	}
	return o.Part()
}

// SetOp changes the record of a key, or adds it.
type SetOp struct {
	mistake
	table      table
	key, value any
}

// Upsert sets the fields of the record whose fields are equal to those of the key, and
// adds a new record when there is none. The key is not added to the new record by itself.
// Without a unique index on the key two of these at once may add two records.
func Upsert[K, V Change](name string, key K, record V) SetOp {
	var op SetOp
	op.table = op.start(name, "set")
	part := form.Value(key, form.Stored)
	op.note(part.Err, "key")
	op.key = part.Tree
	part = form.Value(record, form.Stored)
	op.note(part.Err, "value")
	op.value = part.Tree
	return op
}

// Repo takes the table of this name in another repository.
func (op SetOp) Repo(name string) SetOp {
	op.inRepo(&op.table, name)
	return op
}

// Operation is for the packages of this module.
func (op SetOp) Operation() form.Part {
	var o form.Object
	o.Fail(op.err)
	o.Put("set", op.table.part())
	o.Set("key", op.key)
	o.Set("value", op.value)
	return o.Part()
}

// DeleteOp removes records.
type DeleteOp struct {
	mistake
	table   table
	where   Filter
	fields  []any
	returns bool
	version *uint64
}

// Delete removes the records of a table that the filter chooses.
func Delete(from string, where Filter) DeleteOp {
	op := DeleteOp{where: where}
	op.table = op.start(from, "delete_from")
	op.note(where.part().Err, "where")
	return op
}

// Repo takes the table of this name in another repository.
func (op DeleteOp) Repo(name string) DeleteOp {
	op.inRepo(&op.table, name)
	return op
}

// Returning gives the removed records back, whole or only these fields of them.
func (op DeleteOp) Returning(fields ...FieldPath) DeleteOp {
	op.fields, op.returns = op.returned(fields), true
	return op
}

// ExpectedVersion refuses the whole delete when one of the records has another version by
// now, see UpdateOp.ExpectedVersion.
func (op DeleteOp) ExpectedVersion(version uint64) DeleteOp {
	op.version = &version
	return op
}

// Operation is for the packages of this module.
func (op DeleteOp) Operation() form.Part {
	var o form.Object
	o.Fail(op.err)
	o.Put("delete_from", op.table.part())
	o.Put("where", op.where.part())
	if op.returns {
		o.Set("select", selected(op.fields))
	}
	if op.version != nil {
		o.Set("expected_version", *op.version)
	}
	return o.Part()
}

// CallOp calls a stored function.
type CallOp struct {
	mistake
	name, repo string
	args       []any
}

// Call runs a stored procedure with these arguments. The functions that are built in,
// such as `strings/upper`, are called by Fn inside of a query.
func Call(name string, args ...any) CallOp {
	op := CallOp{name: name, repo: mainRepo}
	op.note(form.Name(name, "a function"))
	items, err := form.Values(args, "argument")
	op.note(err)
	op.args = items
	return op
}

// Repo is the repository in which the function works, `main` without it.
func (op CallOp) Repo(name string) CallOp {
	op.note(form.Name(name, "a repository"), "repo")
	op.repo = name
	return op
}

// Operation is for the packages of this module.
func (op CallOp) Operation() form.Part {
	var o form.Object
	o.Fail(form.In(op.err, form.Quote("call", op.name)))
	o.Set("call", op.name)
	o.Set("repo", op.repo)
	if len(op.args) > 0 {
		o.Set("params", op.args)
	}
	return o.Part()
}
