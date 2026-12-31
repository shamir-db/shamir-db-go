package receipt

import (
	"time"

	"github.com/shamir-db/shamir-db-go/value"
)

// BackupStarted is the answer of StartBackup.
type BackupStarted struct {
	Kind    string `shamir:"op_kind"`
	Payload struct {
		ID          string `shamir:"backup_id"`
		Destination string `shamir:"destination"`
	} `shamir:"payload"`
}

// BackupState is the answer of BackupStatus.
type BackupState struct {
	Kind    string `shamir:"op_kind"`
	Payload Backup `shamir:"payload"`
}

// Backup is the last backup of the server, or the one at work. StartedAt and the nested backup
// progress and schedule timestamps decode from Unix nanoseconds to UTC time.Time values.
type Backup struct {
	ID                 string          `shamir:"backup_id"`
	Destination        string          `shamir:"destination"`
	Directory          string          `shamir:"dest_dir,nullzero"`
	StartedAt          time.Time       `shamir:"started_at_unix_ns"`
	Running            bool            `shamir:"running"`
	CancelRequested    bool            `shamir:"cancel_requested"`
	Stage              string          `shamir:"stage"`
	Progress           BackupProgress  `shamir:"progress"`
	ExcludedRepos      []string        `shamir:"excluded_repos"`
	ReposInSnapshot    uint64          `shamir:"repos_in_snapshot"`
	ReposCreatedDuring uint64          `shamir:"repos_created_during"`
	LastError          string          `shamir:"last_error,nullzero"`
	Schedule           *BackupSchedule `shamir:"schedule"`
}

// BackupProgress is how far a backup is. StartedAt is a UTC Unix-nanosecond timestamp.
type BackupProgress struct {
	Stage       string       `shamir:"stage"`
	FailedStage string       `shamir:"failed_stage,nullzero"`
	StartedAt   time.Time    `shamir:"started_at_unix_ns"`
	Repos       []BackupRepo `shamir:"per_repo"`
	LastError   string       `shamir:"last_error,nullzero"`
}

// BackupRepo is what a backup has done for one repository.
type BackupRepo struct {
	Repo        string `shamir:"repo"`
	BytesHashed uint64 `shamir:"bytes_hashed"`
	FilesHashed uint64 `shamir:"files_hashed"`
}

// BackupSchedule is what the server does by itself. Interval is a time.Duration decoded from
// seconds; NextRun is an optional UTC time.Time decoded from Unix nanoseconds.
type BackupSchedule struct {
	Enabled    bool             `shamir:"enabled"`
	Interval   time.Duration    `shamir:"interval_seconds"`
	Window     string           `shamir:"window,nullzero"`
	KeepLast   uint64           `shamir:"keep_last"`
	RunOnStart bool             `shamir:"run_on_start"`
	NextRun    *time.Time       `shamir:"next_run_unix_ns"`
	LastRun    *ScheduledBackup `shamir:"last_run"`
	Runs       BackupRuns       `shamir:"runs"`
}

// ScheduledBackup is the last backup of a schedule. StartedAt is a UTC Unix-nanosecond timestamp.
type ScheduledBackup struct {
	StartedAt time.Time `shamir:"started_at_unix_ns"`
	Result    string    `shamir:"result"`
	Stage     string    `shamir:"stage"`
	Reason    string    `shamir:"reason,nullzero"`
}

// BackupRuns counts what a schedule has done.
type BackupRuns struct {
	Started          uint64 `shamir:"scheduled_started"`
	SkippedBusy      uint64 `shamir:"scheduled_skipped_busy"`
	SkippedWindow    uint64 `shamir:"scheduled_skipped_window"`
	Failed           uint64 `shamir:"scheduled_failed"`
	Completed        uint64 `shamir:"scheduled_completed"`
	FailureStreak    uint64 `shamir:"failure_streak"`
	RetentionDeleted uint64 `shamir:"retention_deleted"`
	RetentionFailed  uint64 `shamir:"retention_failed"`
}

// BackupCancelled is the answer of CancelBackup.
type BackupCancelled struct {
	Kind    string `shamir:"op_kind"`
	Payload struct {
		Cancelled bool `shamir:"cancelled"`
	} `shamir:"payload"`
}

// ExportStarted is the answer of StartExport.
type ExportStarted struct {
	ID string `shamir:"export_id"`
}

// Export is the answer of ExportStatus. Failure says why the phase is "failed".
type Export struct {
	ID       string `shamir:"export_id"`
	Phase    string `shamir:"phase"`
	Sections uint64 `shamir:"sections"`
	Items    uint64 `shamir:"items"`
	Bytes    uint64 `shamir:"bytes"`
	Artifact string `shamir:"artifact_name,nullzero"`
	Failure  string `shamir:"failure,nullzero"`
}

// ExportCancelled is the answer of CancelExport.
type ExportCancelled struct {
	Cancelled bool `shamir:"cancelled"`
}

// Cancelled is the answer of CancelRequest, CancelTx and CancelCursor: "cancelled",
// "already_finished", "already_committing" or "not_cancellable".
type Cancelled struct {
	Outcome string `shamir:"outcome"`
}

// Activities is the answer of ListActivity.
type Activities struct {
	Page struct {
		Rows []Activity `shamir:"rows"`
		// Continuation is what the next page is asked with, empty after the last one.
		Continuation string `shamir:"continuation"`
	} `shamir:"page"`
}

// Activity is a session, a request, a transaction or a cursor, which Kind says. The members
// of the other kinds are zero. CreatedAt is a UTC Unix-nanosecond timestamp; duration fields are
// time.Duration values decoded in their named wire units.
type Activity struct {
	Kind string `shamir:"kind"`
	User string `shamir:"user"`
	// Session is the number of the session, for KickSessionRequest.
	Session          *uint64       `shamir:"session_handle"`
	Transport        string        `shamir:"transport"`
	CreatedAt        time.Time     `shamir:"created_at_ns"`
	Idle             time.Duration `shamir:"idle_ns"`
	OpenTransactions uint64        `shamir:"open_transactions"`
	OpenCursors      uint64        `shamir:"open_cursors"`
	// Request, Transaction and Cursor are what the operations that cancel them take.
	Request       uint64        `shamir:"request_exec_id"`
	Database      string        `shamir:"db"`
	Operation     string        `shamir:"op_kind"`
	State         string        `shamir:"state"`
	Elapsed       time.Duration `shamir:"elapsed_ns"`
	Transaction   uint64        `shamir:"tx_handle"`
	Cursor        uint64        `shamir:"cursor_id"`
	Table         string        `shamir:"table"`
	PinnedVersion uint64        `shamir:"pinned_version"`
	Open          time.Duration `shamir:"open_ns"`
}

// Shapes is the answer of ListShapeStats.
type Shapes struct {
	Page struct {
		Rows      []Shape `shamir:"rows"`
		Other     Cost    `shamir:"other"`
		Tracked   uint32  `shamir:"tracked"`
		Truncated bool    `shamir:"truncated"`
	} `shamir:"page"`
}

// Shape is what the queries of one form have cost.
type Shape struct {
	Shape string `shamir:"shape_hex"`
	Cost
}

// Cost is how often queries were run, how long all of that took, and how many have failed. Total
// is a time.Duration decoded from nanoseconds.
type Cost struct {
	Executions uint64        `shamir:"executions"`
	Total      time.Duration `shamir:"total_nanos"`
	Errors     uint64        `shamir:"errors"`
}

// Log is the answer of ReadLog, a page of lines. Without a continuation in the question the newest
// line is the first one. One of the ring leads to the lines that were written since, the oldest
// one first, and one of the file to the older lines.
type Log struct {
	Lines []LogLine `shamir:"records"`
	// Continuation is what ReadLogOp.After takes. For the file, check FileChange first. Only
	// when FileChange is empty does an empty continuation mean there are no older lines; a page
	// without lines may still have one. For the ring, a continuation always leads to the lines
	// written since, oldest first.
	Continuation string `shamir:"continuation"`
	// RingID names the memory that the lines are from, another one after every start of the
	// server. It is nil for the file.
	RingID *uint64 `shamir:"ring_id"`
	// Lost is how many lines after the continuation of the question the ring has not any more,
	// including lines excluded by filters.
	Lost uint64 `shamir:"lost"`
	// Restarted says that the continuation is from before the last start of the server: the page
	// begins with the first line that the ring has. Lost does not count what is gone with the
	// former one.
	Restarted bool `shamir:"restarted"`
	// FileChange is "rotated" when the file has given its name to another one while it was read,
	// and "unavailable" when no file has the name at the moment. The page has no lines then. Check
	// this before Continuation: after "rotated", restart without After; after "unavailable", wait
	// and retry, even if the page is empty or its continuation is unchanged.
	FileChange string `shamir:"file_change"`
	// Damaged and TooLong are how many lines of the file were passed over: they are none of a
	// log, or too long.
	Damaged   uint64 `shamir:"damaged_lines"`
	TooLong   uint64 `shamir:"too_long_lines"`
	BytesRead uint64 `shamir:"bytes_read"`
	// Truncated says that the ring has older lines of this kind, and that no continuation leads
	// to them: ask for more lines at once, or for fewer kinds of them.
	Truncated bool `shamir:"truncated"`
}

// LogLine is one line of the log. Time is nil when the line has no timestamp; otherwise it is a
// UTC time.Time decoded from Unix nanoseconds.
type LogLine struct {
	// Seq is the number of a line of the ring: the same one with the same Log.RingID is the same
	// line. Two pages may both have it.
	Seq *uint64 `shamir:"seq"`
	// Offset is where a line of the file begins, in bytes.
	Offset *uint64 `shamir:"offset"`
	// Time is the timestamp of the line, nil when it has none.
	Time *time.Time `shamir:"time_ns"`
	// Level is that of admin.LogLevel, such as "warn".
	Level string `shamir:"level"`
	// Target is the part of the server that has written the line.
	Target string `shamir:"target"`
	// Message is the text of the line; it may contain user data.
	Message string `shamir:"message"`
	// Truncated says that the line was too long for the ring, which has its beginning.
	Truncated bool `shamir:"truncated"`
}

// Audit is the answer of ReadAudit, a page of records. The newest one is the first one.
type Audit struct {
	Records []AuditRecord `shamir:"records"`
	// Continuation leads to the older records, by ReadAuditOp.After. Only an empty one says that
	// there are none: a page without records may have one.
	Continuation string `shamir:"continuation"`
	// Damaged and TooLong are how many lines were passed over, and DamagedFiles the names of
	// their files. The files of UnreadableFiles were passed over as a whole.
	Damaged         uint64   `shamir:"damaged_lines"`
	TooLong         uint64   `shamir:"too_long_lines"`
	DamagedFiles    []string `shamir:"damaged_files"`
	UnreadableFiles []string `shamir:"unreadable_files"`
	BytesRead       uint64   `shamir:"bytes_read"`
}

// AuditRecord is one event of the audit log. Time is a UTC Unix-nanosecond timestamp.
type AuditRecord struct {
	// Seq grows by one with every record.
	Seq uint64 `shamir:"seq"`
	// Time is the UTC timestamp of the audit event, converted from Unix nanoseconds.
	Time  time.Time `shamir:"time_ns"`
	Event string    `shamir:"event"`
	// Transport is how the user was connected, "offline" for a command beside the server.
	Transport string `shamir:"transport"`
	// User is empty for an event without one.
	User string `shamir:"user"`
	// Subnet is the network of the client, not its whole address.
	Subnet string `shamir:"ip_subnet"`
	// Session is the beginning of the id of the session, eight bytes, or none.
	Session []byte `shamir:"session_id_prefix"`
	Result  string `shamir:"result"`
	// Details is what the event says beyond that, most often a map[string]any, and nil for
	// nothing. A map with "details_left_out_bytes" stands for details of that many bytes, which
	// were too many. []byte is what this client can not read.
	Details any `shamir:"details"`
}

// Metrics is the answer of ServerMetrics, ordered by name and labels.
type Metrics struct {
	Samples []Metric `shamir:"samples"`
	// Total is how many there are of the kind that was asked for, also when Truncated says that
	// they are not all here.
	Total     uint64 `shamir:"total"`
	Truncated bool   `shamir:"truncated"`
}

// Metric is one value that the server counts or measures. A histogram has Buckets, and a summary
// Quantiles, and both have Sum and Count. The others have a Value.
type Metric struct {
	Name   string        `shamir:"name"`
	Labels []MetricLabel `shamir:"labels"`
	// Kind is "counter", "gauge", "histogram" or "summary".
	Kind      string           `shamir:"kind"`
	Value     *MetricValue     `shamir:"value"`
	Buckets   []MetricBucket   `shamir:"buckets"`
	Sum       *float64         `shamir:"sum"`
	Count     *uint64          `shamir:"count"`
	Quantiles []MetricQuantile `shamir:"quantiles"`
}

// MetricLabel tells one metric of a name from the others.
type MetricLabel struct {
	Name  string `shamir:"name"`
	Value string `shamir:"value"`
}

// MetricValue has the one of the two that Metric.Kind says. A gauge may be infinite or no number.
type MetricValue struct {
	Counter *uint64  `shamir:"counter"`
	Gauge   *float64 `shamir:"gauge"`
}

// MetricBucket is how many values were not above a bound, those of the smaller ones among them.
type MetricBucket struct {
	// UpperBound is nil for the last bucket, which has every value.
	UpperBound *float64 `shamir:"upper_bound"`
	Count      uint64   `shamir:"count"`
}

// MetricQuantile is the value that a part of all values, from 0 to 1, is not above.
type MetricQuantile struct {
	Quantile float64 `shamir:"quantile"`
	Value    float64 `shamir:"value"`
}

// Status is the reply to StatusRequest. Uptime is a time.Duration decoded from milliseconds;
// replication and WAL duration fields decode from nanoseconds.
type Status struct {
	Status struct {
		ServerVersion string              `shamir:"server_version"`
		FormatEpoch   uint64              `shamir:"format_epoch"`
		StampOutcome  string              `shamir:"stamp_outcome"`
		Uptime        time.Duration       `shamir:"uptime_ms"`
		Role          string              `shamir:"role"`
		NodeID        string              `shamir:"node_id,nullzero"`
		Replication   []ReplicationStatus `shamir:"replication"`
		Repositories  []RepoStatus        `shamir:"repositories"`
	} `shamir:"status"`
}

// ReplicationStatus is how far a repository of a replica is. ReceiptAge is a duration in
// nanoseconds, or nil when the server has no observation receipt. The server's legacy age member
// is always null and is not exposed.
type ReplicationStatus struct {
	Database          string         `shamir:"db"`
	Repo              string         `shamir:"repo"`
	GapVersionsMerged uint64         `shamir:"gap_versions_merged"`
	ReceiptAge        *time.Duration `shamir:"receipt_age_ns"`
}

// RepoStatus is the state of a repository.
type RepoStatus struct {
	Database  string      `shamir:"db"`
	Repo      string      `shamir:"repo"`
	Effective Durability  `shamir:"effective"`
	Stored    *Durability `shamir:"stored"`
	WAL       WALStatus   `shamir:"wal"`
}

// WALStatus is the state of the journal that writes go to first. FirstPendingAge and SyncDuration
// are time.Duration values decoded from nanoseconds.
type WALStatus struct {
	InMemory            bool           `shamir:"backend_mem"`
	Watermark           uint64         `shamir:"watermark_w"`
	RecoverableThrough  uint64         `shamir:"recoverable_through"`
	PendingVersions     uint64         `shamir:"pending_versions"`
	FirstPendingVersion *uint64        `shamir:"first_pending_version"`
	FirstPendingAge     *time.Duration `shamir:"first_pending_age_ns"`
	SyncCalls           uint64         `shamir:"sync_now_calls"`
	SyncRounds          uint64         `shamir:"sync_rounds"`
	SyncCoalesced       uint64         `shamir:"sync_coalesced"`
	SyncErrors          uint64         `shamir:"sync_errors"`
	SyncDuration        time.Duration  `shamir:"sync_duration_ns"`
}

// IndexWork is the reply to DDLOpStatusRequest. Status is nil for an operation that the
// server does not know, for example because it is long done.
type IndexWork struct {
	Status *IndexOperation `shamir:"status"`
}

// IndexOperation is the typed DDL status, with kind-specific and state-specific data.
type IndexOperation struct {
	ID    value.RecordID `shamir:"op_id"`
	Kind  IndexWorkKind  `shamir:"kind"`
	State IndexWorkState `shamir:"state"`
}

// IndexWorkKind is the typed operation-family union used by DDLOpStatus.
type IndexWorkKind struct {
	Kind      string `shamir:"kind,nullzero"`
	IndexName string `shamir:"index_name,nullzero"`
	TableName string `shamir:"table_name,nullzero"`
	OldName   string `shamir:"old_name,nullzero"`
	NewName   string `shamir:"new_name,nullzero"`
}

// IndexWorkState is the state of an index operation. State is one of "in_progress",
// "succeeded", "succeeded_via_crash_recovery", "failed" or "unknown". CompletedAt is
// the UTC completion time for either succeeded state, decoded from Unix milliseconds. Fault
// is set only for a failed operation.
type IndexWorkState struct {
	State       string         `shamir:"state"`
	CompletedAt *time.Time     `shamir:"completed_at"`
	Fault       map[string]any `shamir:"fault"`
}
