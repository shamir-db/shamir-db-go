package ddl

import (
	"fmt"
	"time"

	"github.com/shamir-db/shamir-db-go/internal/named/draft"
	"github.com/shamir-db/shamir-db-go/internal/named/form"
	"github.com/shamir-db/shamir-db-go/value"
)

// CreateTableOp is the operation that CreateTable makes.
type CreateTableOp struct {
	operation
	step
}

// CreateTable makes a table in the repository `main`. A record is a document and may have
// any fields, so a table needs no more than its name.
func CreateTable(name string) CreateTableOp {
	made := draft.Operation("ddl.CreateTableOp", "CreateTable", "create_table", "repo", "if_not_exists", "retention", "schema")
	return CreateTableOp{operation: operation{made.Named("create_table", name, "a table").Set("repo", mainRepo)}}
}

// Repo makes the table in another repository.
func (op CreateTableOp) Repo(name string) CreateTableOp {
	op.made = inRepo(op.made, name)
	return op
}

// IfNotExists makes it no error that there is one already, whatever its rules are; the
// reply says which it was. In a migration it has no effect.
func (op CreateTableOp) IfNotExists() CreateTableOp {
	op.made = op.made.Set("if_not_exists", true)
	return op
}

// Schema adds rules for the records, at least one. The table appears with them or not at
// all. It has no index yet, so Unique and a ForeignKey to itself have to wait for
// AddSchemaRule.
func (op CreateTableOp) Schema(rules ...FieldRule) CreateTableOp {
	op.made = op.made.Append("schema", ruleList(rules, "a table without rules is made without Schema"), "Schema")
	return op
}

// Retention keeps old versions of the records. Without it only the present one is kept.
func (op CreateTableOp) Retention(retention Retention) CreateTableOp {
	op.made = op.made.Put("retention", retention.made.Part(), "Retention")
	return op
}

// DropTableOp is the operation that DropTable makes. It needs Confirm.
type DropTableOp struct{ operation }

// DropTable removes a table with its records. It needs Confirm. A table that a foreign key
// of another one points at stays.
func DropTable(name string) DropTableOp {
	made := draft.Operation("ddl.DropTableOp", "DropTable", "drop_table", "repo", "hmac", "if_exists", "cascade")
	return DropTableOp{operation{made.Named("drop_table", name, "a table").Set("repo", mainRepo)}}
}

// Repo removes the table of this name in another repository.
func (op DropTableOp) Repo(name string) DropTableOp {
	op.made = inRepo(op.made, name)
	return op
}

// IfExists makes it no error that there is none; the reply says which it was.
func (op DropTableOp) IfExists() DropTableOp {
	op.made = op.made.Set("if_exists", true)
	return op
}

// Cascade first removes what belongs to the table: validators, rules and indexes.
func (op DropTableOp) Cascade() DropTableOp {
	op.made = op.made.Set("cascade", true)
	return op
}

// Confirm says that the operation is meant, see the package comment.
func (op DropTableOp) Confirm() DropTableOp {
	op.made = op.made.Set("hmac", draft.Confirmed)
	return op
}

// RenameTableOp is the operation that RenameTable makes.
type RenameTableOp struct {
	operation
	step
}

// RenameTable gives a table another name in its repository. A table with schema rules, or
// one that a foreign key points at, keeps its name.
func RenameTable(from, to string) RenameTableOp {
	made := draft.Operation("ddl.RenameTableOp", "RenameTable", "rename_table", "to", "repo").Named("rename_table", from, "a table")
	return RenameTableOp{operation: operation{made.Put("to", draft.Name(to, "a table"), "to")}}
}

// Repo renames the table of this name in another repository.
func (op RenameTableOp) Repo(name string) RenameTableOp {
	op.made = inRepo(op.made, name)
	return op
}

// DescribeTable tells of a table: rules, indexes, validators, history, owner and mode.
func DescribeTable(name string) ScopedOp {
	return ScopedOp{operation{newScoped("DescribeTable", "describe_table", "repo").Named("describe_table", name, "a table")}}
}

// SetBufferConfig sets how much of a table is kept in memory for reads: MaxBytes and
// MaxEntries, both of them, and TTL.
func SetBufferConfig(table string, options ...BufferOption) ScopedOp {
	made := newScoped("SetBufferConfig", "set_buffer_config", "repo", "config").Named("set_buffer_config", table, "a table")
	config := newBuffer(options).made
	if !config.Has("max_bytes") || !config.Has("max_entries") {
		made = made.Note(form.Refuse("it needs MaxBytes and MaxEntries: AlterBufferConfig changes only one of them"))
	}
	return ScopedOp{operation{made.Put("config", config.Part())}}
}

// AlterBufferConfig changes some of these settings, at least one.
func AlterBufferConfig(table string, options ...BufferOption) ScopedOp {
	made := newScoped("AlterBufferConfig", "alter_buffer_config", "repo", "patch").Named("alter_buffer_config", table, "a table")
	if len(options) == 0 {
		made = made.Note(form.Refuse("no setting is given, so nothing would change"))
	}
	patch := newBuffer(options)
	if patch.noTTL {
		// Left out, it would stay as it is.
		patch.made = patch.made.Set("ttl_ms", nil)
	}
	return ScopedOp{operation{made.Put("patch", patch.made.Part())}}
}

// GetBufferConfig gives the settings that SetBufferConfig has made.
func GetBufferConfig(table string) ScopedOp {
	made := newScoped("GetBufferConfig", "get_buffer_config", "repo")
	return ScopedOp{operation{made.Named("get_buffer_config", table, "a table")}}
}

// BufferOption is one setting of the memory that a table takes for reads.
type BufferOption func(*buffer)

type buffer struct {
	made  draft.Object
	noTTL bool
}

func newBuffer(options []BufferOption) buffer {
	b := buffer{made: draft.Part("ddl.BufferOption", "max_bytes", "max_entries", "ttl_ms")}
	form.Apply(&b, options)
	return b
}

// MaxBytes is how many bytes are kept in memory. With 0 nothing is.
func MaxBytes(bytes uint64) BufferOption {
	return func(b *buffer) { b.made = b.made.Set("max_bytes", bytes) }
}

// MaxEntries is how many records are kept in memory. With 0 none is.
func MaxEntries(records uint64) BufferOption {
	return func(b *buffer) { b.made = b.made.Set("max_entries", records) }
}

// TTL is how long a copy in memory is used, in whole milliseconds. It removes no data.
func TTL(life time.Duration) BufferOption {
	return func(b *buffer) {
		part := draft.Whole(life, time.Millisecond, "milliseconds")
		if part.Err == nil && life == 0 {
			part.Err = form.Refuse("a copy lives at least one millisecond: NoTTL sets no limit")
		}
		b.made, b.noTTL = b.made.Put("ttl_ms", part, "TTL"), false
	}
}

// NoTTL uses a copy in memory for as long as there is room for it.
func NoTTL() BufferOption { return func(b *buffer) { b.noTTL = true } }

// Retention says how many old versions of each record a table keeps, for History, AsOf and
// changes that somebody looks for later.
type Retention struct{ made draft.Object }

func newRetention() Retention {
	return Retention{draft.Part("ddl.Retention", "max_age_secs", "max_count", "min_count")}
}

// Format shows the type only.
func (r Retention) Format(state fmt.State, _ rune) { r.made.Show(state) }

// KeepAll keeps every version for ever.
func KeepAll() Retention { return newRetention() }

// KeepCurrent keeps the present version and no old one, as a table does by itself.
func KeepCurrent() Retention {
	r := newRetention()
	r.made = r.made.Set("max_count", uint64(0))
	return r
}

// Keep keeps an old version as long as one of the limits keeps it: MaxVersions, MaxAge or
// MinVersions. So with MaxVersions(10) and a MaxAge of 30 days a record has its last ten old
// versions, however old they are, and besides all others of the last 30 days, however many
// they are. For an upper bound on either, only that limit is given.
func Keep(limits ...RetentionOption) Retention {
	r := newRetention()
	form.Apply(&r, limits)
	if !r.made.Has("max_count") && !r.made.Has("max_age_secs") {
		r.made = r.made.Note(form.Refuse("without MaxVersions or MaxAge no version would ever be removed: say so with KeepAll"), "Keep")
	}
	least, hasLeast := r.made.Get("min_count").(uint64)
	if most, hasMost := r.made.Get("max_count").(uint64); hasLeast && hasMost && least > most {
		r.made = r.made.Note(form.Refuse("MinVersions is more than MaxVersions"), "Keep")
	}
	return r
}

// RetentionOption is one limit of Keep.
type RetentionOption func(*Retention)

// MaxVersions keeps the last so many old versions of a record. Others stay only as long as
// MaxAge keeps them.
func MaxVersions(versions uint64) RetentionOption {
	return func(r *Retention) { r.made = r.made.Set("max_count", versions) }
}

// MaxAge keeps a version for so long after it was replaced, in whole seconds. Older ones
// stay only while they are among those of MaxVersions or MinVersions.
func MaxAge(age time.Duration) RetentionOption {
	return func(r *Retention) { r.made = r.made.Put("max_age_secs", draft.Seconds(age), "Keep", "MaxAge") }
}

// MinVersions keeps the last so many old versions of a record beside a MaxAge, however old
// they are. Beside MaxVersions, which keeps as many or more, it changes nothing.
func MinVersions(versions uint64) RetentionOption {
	return func(r *Retention) { r.made = r.made.Set("min_count", versions) }
}

// SetRetentionOp changes how many old versions a table keeps.
type SetRetentionOp struct{ operation }

// SetRetention changes how many old versions a table keeps. It needs Confirm. Those that are
// there already and that nothing keeps any more go too, with the next write of their
// record. A replica does not take this over: it is set there too.
func SetRetention(table string, retention Retention) SetRetentionOp {
	made := draft.Operation("ddl.SetRetentionOp", "SetRetention", "set_retention", "repo", "retention", "hmac")
	made = made.Named("set_retention", table, "a table").Set("repo", mainRepo)
	return SetRetentionOp{operation{made.Put("retention", retention.made.Part(), "retention")}}
}

// Repo takes the table of this name in another repository.
func (op SetRetentionOp) Repo(name string) SetRetentionOp {
	op.made = inRepo(op.made, name)
	return op
}

// Confirm says that the operation is meant, see the package comment.
func (op SetRetentionOp) Confirm() SetRetentionOp {
	op.made = op.made.Set("hmac", draft.Confirmed)
	return op
}

// PurgeHistoryOp removes old versions of the records of a table.
type PurgeHistoryOp struct{ operation }

func purge(call, table, kind, member string, before form.Part, what string) PurgeHistoryOp {
	made := draft.Operation("ddl.PurgeHistoryOp", call, "purge_history", "repo", "scope", "hmac")
	made = made.Named("purge_history", table, "a table").Set("repo", mainRepo).Note(before.Err, what)
	return PurgeHistoryOp{operation{made.Set("scope", value.Object{{Name: kind, Value: value.Object{{Name: member, Value: before.Tree}}}})}}
}

// PurgeHistoryBefore removes the versions that were replaced before a moment of the past,
// once and for good. It needs Confirm. It looks neither at MaxVersions nor at MinVersions.
// The moment is counted in milliseconds, and what is less than one is cut off.
func PurgeHistoryBefore(table string, moment time.Time) PurgeHistoryOp {
	before := draft.Moment(moment)
	if moment.After(time.Now()) {
		before.Err = form.Refuse("it is in the future, which would be the whole history: PurgeAllHistory removes that")
	}
	return purge("PurgeHistoryBefore", table, "older_than", "timestamp", before, "moment")
}

// PurgeHistoryOlderThan does the same with the versions that were replaced so long ago, in
// whole seconds and at least one.
func PurgeHistoryOlderThan(table string, age time.Duration) PurgeHistoryOp {
	before := draft.Seconds(age)
	if age == 0 {
		before.Err = form.Refuse("0 would be the whole history: PurgeAllHistory removes that")
	}
	return purge("PurgeHistoryOlderThan", table, ofAge, ageSeconds, before, "age")
}

// PurgeAllHistory removes all old versions of the records of a table, once and for good, and
// keeps the present ones. It needs Confirm. What an open transaction or cursor still reads
// stays.
func PurgeAllHistory(table string) PurgeHistoryOp {
	return purge("PurgeAllHistory", table, ofAge, ageSeconds, form.Part{Tree: uint64(0)}, "")
}

const (
	ofAge      = "older_than_age"
	ageSeconds = "age_secs"
)

// Repo takes the table of this name in another repository.
func (op PurgeHistoryOp) Repo(name string) PurgeHistoryOp {
	op.made = inRepo(op.made, name)
	return op
}

// Confirm says that the operation is meant, see the package comment.
func (op PurgeHistoryOp) Confirm() PurgeHistoryOp {
	op.made = op.made.Set("hmac", draft.Confirmed)
	return op
}

// ChangesSinceOp is the operation that ChangesSince makes. Client.ChangesSince asks it page after
// page, and finds a gap.
type ChangesSinceOp struct{ operation }

// ChangesSince gives what was committed in a repository after this version, as far as its
// journal goes back; 0 is the beginning. The reply says when a part is missing. It is for a
// superuser.
func ChangesSince(version uint64) ChangesSinceOp {
	made := draft.Operation("ddl.ChangesSinceOp", "ChangesSince", "changes_since", "repo", "limit", "incarnations")
	return ChangesSinceOp{operation{made.Set("changes_since", version).Set("repo", mainRepo)}}
}

// Repo reads another repository.
func (op ChangesSinceOp) Repo(name string) ChangesSinceOp {
	op.made = inRepo(op.made, name)
	return op
}

// Limit gives at most so many commits.
func (op ChangesSinceOp) Limit(commits uint64) ChangesSinceOp {
	op.made = op.made.Put("limit", draft.Positive(commits, "the limit"), "Limit")
	return op
}

// Incarnations names with each change which table of that name it belongs to, so that one
// that was dropped and created again shows.
func (op ChangesSinceOp) Incarnations() ChangesSinceOp {
	op.made = op.made.Set("incarnations", true)
	return op
}
