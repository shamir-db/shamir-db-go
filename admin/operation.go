package admin

import (
	"github.com/shamir-db/shamir-db-go/internal/named/draft"
	"github.com/shamir-db/shamir-db-go/internal/named/form"
)

// StartBackup begins a copy of all data of this server into a directory of it, while it
// goes on working. There is one at a time. BackupStatus says how far it is, Client.WaitBackup
// waits for its end; only one that has come to that can be restored. It is for a superuser.
func StartBackup(to string) Op {
	made := newOp("StartBackup", "start_backup", "to").Set("start_backup", true)
	return Op{operation{made.Put("to", directory(to), "to")}}
}

// BackupStatus tells of the backup that runs, or of the last one.
func BackupStatus() Op { return flagged("BackupStatus", "backup_status") }

// CancelBackup ends the backup that runs.
func CancelBackup() Op { return flagged("CancelBackup", "cancel_backup") }

// StartExportOp is the operation that StartExport makes.
type StartExportOp struct{ operation }

// StartExport begins an export of a part of the data into the directory that the server
// is configured with. It is the only operation of its batch, and the database is that of the
// request. ExportStatus of the same session says how far it is and names the file, and
// Client.WaitExport waits for that. It is for a superuser.
//
// The server exports less than there is, and fails rather than leave something out in silence. A
// table of the Scope must have no index, no rules and no group, and its repository must be a
// durable one with the durability of the server. And the whole server must have no group, no
// function, no validator, and no database to which a migration was ever applied. A backup takes
// everything.
func StartExport(scope Scope) StartExportOp {
	made := draft.Operation("admin.StartExportOp", "StartExport",
		"start_export", "database", "repo", "table", "schema_only",
	)
	return StartExportOp{operation{scope.put(made.Set("start_export", true), "database")}}
}

// SchemaOnly leaves the records out. The same is refused as without it.
func (op StartExportOp) SchemaOnly() StartExportOp {
	op.made = op.made.Set("schema_only", true)
	return op
}

// ExportStatus tells of the export that this session has begun. It is the only operation
// of its batch.
func ExportStatus() Op { return flagged("ExportStatus", "export_status") }

// CancelExport ends the export of this session. It is the only operation of its batch.
func CancelExport() Op { return flagged("CancelExport", "cancel_export") }

// ActivityScope says whose work ListActivity shows.
type ActivityScope string

// The scopes.
const (
	// Own is the work of the user of this session.
	Own ActivityScope = "own"
	// Everybody is that of all users, for a superuser.
	Everybody ActivityScope = "all"
)

// ActivityKind says what ListActivity shows: whose sessions there are, or what they have open.
type ActivityKind string

// The kinds.
const (
	Sessions     ActivityKind = "sessions"
	Requests     ActivityKind = "requests"
	Transactions ActivityKind = "transactions"
	Cursors      ActivityKind = "cursors"
	// Everything is all of these.
	Everything ActivityKind = "all"
)

// ListActivityOp is the operation that ListActivity makes.
type ListActivityOp struct{ operation }

// ListActivity shows what is running on this server, page by page: for CancelRequest,
// CancelTx, CancelCursor and KickSessionRequest. It is the only operation of its batch,
// which is not transactional.
func ListActivity(scope ActivityScope, kind ActivityKind) ListActivityOp {
	made := draft.Operation("admin.ListActivityOp", "ListActivity", "list_activity", "scope", "kind", "limit", "continuation")
	made = made.Set("list_activity", true).Put("scope", draft.OneOf(scope, Own, Everybody), "scope").
		Put("kind", draft.OneOf(kind, Sessions, Requests, Transactions, Cursors, Everything), "kind")
	return ListActivityOp{operation{made}}
}

// Limit gives at most so many rows. The server gives no more than 256 at once.
func (op ListActivityOp) Limit(rows uint32) ListActivityOp {
	op.made = op.made.Put("limit", draft.Positive(uint64(rows), "the limit"), "Limit")
	return op
}

// After goes on where another page has ended, by the continuation that it has.
func (op ListActivityOp) After(continuation string) ListActivityOp {
	part := form.Part{Tree: continuation, Err: form.Text(continuation)}
	if continuation == "" {
		part.Err = form.Refuse("the continuation is empty: the last page has none")
	}
	op.made = op.made.Put("continuation", part, "After")
	return op
}

// CancelRequest ends a request that is running, by the number that ListActivity shows. The
// reply says what became of it: it may have been done already. It is the only operation of
// its batch.
func CancelRequest(id uint64) Op { return numbered("CancelRequest", "cancel_request", id) }

// CancelTx ends an open transaction, by the handle that ListActivity shows. It is the only
// operation of its batch.
func CancelTx(handle uint64) Op { return numbered("CancelTx", "cancel_tx", handle) }

// CancelCursor closes a cursor of any session, by the number that ListActivity shows:
// query.CancelCursorRequest closes one of its own. It is the only operation of its batch.
func CancelCursor(id uint64) Op { return numbered("CancelCursor", "cancel_cursor_admin", id) }

func numbered(call, member string, number uint64) Op {
	return Op{operation{newOp(call, member).Set(member, number)}}
}

// ListShapeStatsOp shows how long requests take.
type ListShapeStatsOp struct{ operation }

// ListShapeStats shows how often requests of each form were run in a repository and how
// long they took. It is the only operation of its batch.
func ListShapeStats(repo string) ListShapeStatsOp {
	made := draft.Operation("admin.ListShapeStatsOp", "ListShapeStats", "list_shape_stats", "repo", "limit")
	return ListShapeStatsOp{operation{made.Set("list_shape_stats", true).Named("repo", repo, "a repository")}}
}

// Limit gives at most so many forms, 50 without it and 256 at most.
func (op ListShapeStatsOp) Limit(shapes uint32) ListShapeStatsOp {
	op.made = op.made.Put("limit", draft.Positive(uint64(shapes), "the limit"), "Limit")
	return op
}

// ResetShapeStats forgets what ListShapeStats has shown of a repository. It is the only
// operation of its batch.
func ResetShapeStats(repo string) Op {
	made := newOp("ResetShapeStats", "reset_shape_stats", "repo").Set("reset_shape_stats", true)
	return Op{operation{made.Named("repo", repo, "a repository")}}
}

// directory takes a path on the server, which is no name and is not shown.
func directory(path string) form.Part {
	if path == "" {
		return form.Part{Err: form.Refuse("no directory is given")}
	}
	return form.Part{Tree: path, Err: form.Text(path)}
}
