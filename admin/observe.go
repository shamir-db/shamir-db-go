package admin

import (
	"time"

	"github.com/shamir-db/shamir-db-go/internal/named/draft"
	"github.com/shamir-db/shamir-db-go/internal/named/form"
)

// LogSource says which lines ReadLog reads.
type LogSource string

// The sources.
const (
	// LogRing are the newest lines, 1024 at most, which the server keeps in memory from its
	// start on. ReadLog reads them when nobody says anything else.
	LogRing LogSource = "ring"
	// LogFile is the log file of the settings of the server, `logging.file`. Without one the
	// answer is not_found.
	LogFile LogSource = "file"
)

// LogLevel is how severe a line is.
type LogLevel string

// The levels, from the least severe one on.
const (
	LogTrace LogLevel = "trace"
	LogDebug LogLevel = "debug"
	LogInfo  LogLevel = "info"
	LogWarn  LogLevel = "warn"
	LogError LogLevel = "error"
)

// ReadLogOp is the operation that ReadLog makes. Its `from_time_ns` and `through_time_ns`
// bounds are Unix nanoseconds.
type ReadLogOp struct{ operation }

// ReadLog reads the log of the server that answers, a page at a time, as a receipt.Log: the
// newest lines, the newest one first. The database name is only part of the request; the answer
// is about the server that the client is connected to. It is for a superuser, and the only
// operation of its batch, without a condition and outside of a transaction. The server asks for no
// confirmation. Log messages and a returned cause may contain request data.
//
// After goes on where another page has ended. FollowLog makes a follower that polls for new lines.
func ReadLog() ReadLogOp {
	return ReadLogOp{operation{draft.Operation("admin.ReadLogOp", "ReadLog",
		"read_log", "source", "min_level", "target_prefix", "substring", "from_time_ns", "through_time_ns", "limit", "continuation",
	).Set("read_log", true)}}
}

// Source says whether the lines come from the memory of the server or from its log file. In the
// file After goes back to the older ones.
func (op ReadLogOp) Source(source LogSource) ReadLogOp {
	op.made = op.made.Put("source", draft.OneOf(source, LogRing, LogFile), "Source")
	return op
}

// MinLevel leaves out the lines that are less severe.
func (op ReadLogOp) MinLevel(level LogLevel) ReadLogOp {
	op.made = op.made.Put("min_level", draft.OneOf(level, LogTrace, LogDebug, LogInfo, LogWarn, LogError), "MinLevel")
	return op
}

// Target gives only lines of a part of the server, by how its name begins: `shamir_server`.
func (op ReadLogOp) Target(prefix string) ReadLogOp {
	op.made = op.made.Put("target_prefix", filter(prefix), "Target")
	return op
}

// Containing gives only lines whose message has this text in it.
func (op ReadLogOp) Containing(text string) ReadLogOp {
	op.made = op.made.Put("substring", filter(text), "Containing")
	return op
}

// Since leaves out the lines from before this UTC nanosecond timestamp.
func (op ReadLogOp) Since(moment time.Time) ReadLogOp {
	op.made = op.made.Put("from_time_ns", draft.Nanoseconds(moment), "Since")
	return op
}

// Until leaves out the lines from after this UTC nanosecond timestamp.
func (op ReadLogOp) Until(moment time.Time) ReadLogOp {
	op.made = op.made.Put("through_time_ns", draft.Nanoseconds(moment), "Until")
	return op
}

// Limit gives at most so many lines, 100 without it. The server has at most 1024 lines in its
// ring, across all levels, and bounds each reply too; filters or a short reply may leave fewer.
func (op ReadLogOp) Limit(lines uint32) ReadLogOp {
	op.made = op.made.Put("limit", draft.Positive(uint64(lines), "the limit"), "Limit")
	return op
}

// After goes on where another page of the same source has ended, by the continuation that it
// has. It has none of the filters, which are given again. Of the ring the lines come that were
// written since, the oldest one first.
//
// shamir.ErrCursorExpired says that the file has given its name to another one since: begin again
// without After. A continuation of the ring stays right when the server is started again, see
// receipt.Log.Restarted. For the file, check FileChange before Continuation: "rotated" means
// restart without passing a continuation; "unavailable" means wait and retry, even when the page
// is empty or its continuation is unchanged.
func (op ReadLogOp) After(continuation string) ReadLogOp {
	op.made = op.made.Put("continuation", continued(continuation), "After")
	return op
}

// ReadAuditOp is the operation that ReadAudit makes.
type ReadAuditOp struct{ operation }

// ReadAudit reads the audit log of the server that answers, a page at a time, as a
// receipt.Audit: who has logged in, and who has done what an administrator can do. The newest
// record is the first one. The server writes a record of its own for each such request, before it
// answers. What is said of ReadLog about the rights and batch holds here too; the database name is
// only part of the request and does not select which audit log is read.
//
// The records are read as they are: whether somebody has changed the file, the server finds when
// it is started.
func ReadAudit() ReadAuditOp {
	return ReadAuditOp{operation{draft.Operation("admin.ReadAuditOp", "ReadAudit",
		"read_audit", "from_time_ns", "through_time_ns", "user", "event", "result", "limit", "continuation",
	).Set("read_audit", true)}}
}

// Since leaves out the records from before this UTC nanosecond timestamp.
func (op ReadAuditOp) Since(moment time.Time) ReadAuditOp {
	op.made = op.made.Put("from_time_ns", draft.Nanoseconds(moment), "Since")
	return op
}

// Until leaves out the records from after this UTC nanosecond timestamp.
func (op ReadAuditOp) Until(moment time.Time) ReadAuditOp {
	op.made = op.made.Put("through_time_ns", draft.Nanoseconds(moment), "Until")
	return op
}

// User gives only the records of this user. An empty name stands for the events without one.
func (op ReadAuditOp) User(name string) ReadAuditOp {
	op.made = op.made.Put("user", filter(name), "User")
	return op
}

// Event gives only the records of this event, such as `auth_failed` or `read_audit`.
func (op ReadAuditOp) Event(name string) ReadAuditOp {
	op.made = op.made.Put("event", filter(name), "Event")
	return op
}

// Result gives only the records with this result, such as `ok`.
func (op ReadAuditOp) Result(result string) ReadAuditOp {
	op.made = op.made.Put("result", filter(result), "Result")
	return op
}

// Limit gives at most so many records, 100 without it. The server gives no more than 1000 at
// once, and fewer when they are more than it sends in one answer.
func (op ReadAuditOp) Limit(records uint32) ReadAuditOp {
	op.made = op.made.Put("limit", draft.Positive(uint64(records), "the limit"), "Limit")
	return op
}

// After goes on to the older records where another page has ended, by the continuation that it
// has. The filters are given again. shamir.ErrCursorExpired says that the log has got another
// file since: begin again without After.
func (op ReadAuditOp) After(continuation string) ReadAuditOp {
	op.made = op.made.Put("continuation", continued(continuation), "After")
	return op
}

// ServerMetricsOp is the operation that ServerMetrics makes.
type ServerMetricsOp struct{ operation }

// ServerMetrics gives what the server that answers counts and measures of itself, as a
// receipt.Metrics: the same as its page /metrics, also when that is turned off. What is said of
// ReadLog about the rights and batch holds here too; the database name is only part of the request.
func ServerMetrics() ServerMetricsOp {
	return ServerMetricsOp{operation{draft.Operation("admin.ServerMetricsOp", "ServerMetrics",
		"server_metrics", "name_prefix", "limit",
	).Set("server_metrics", true)}}
}

// NamePrefix gives only the metrics whose names begin so: `shamir_active_`.
func (op ServerMetricsOp) NamePrefix(prefix string) ServerMetricsOp {
	op.made = op.made.Put("name_prefix", filter(prefix), "NamePrefix")
	return op
}

// Limit gives at most so many metrics, 1000 without it and 10000 at most. There is no way to the
// others but a longer NamePrefix.
func (op ServerMetricsOp) Limit(samples uint32) ServerMetricsOp {
	op.made = op.made.Put("limit", draft.Positive(uint64(samples), "the limit"), "Limit")
	return op
}

// maxFilterBytes is the longest text that the server looks for.
const maxFilterBytes = 1024

// filter takes a text that the server looks for. An empty one is a text too.
func filter(text string) form.Part {
	part := form.Part{Tree: text, Err: form.Text(text)}
	if len(text) > maxFilterBytes {
		part.Err = form.Refuse("the text has more than %d bytes", maxFilterBytes)
	}
	return part
}

// continued takes the continuation of a page.
func continued(continuation string) form.Part {
	part := form.Part{Tree: continuation, Err: form.Text(continuation)}
	if continuation == "" {
		part.Err = form.Refuse("the continuation is empty: the last page has none")
	}
	return part
}
