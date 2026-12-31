package shamir_test

import (
	"encoding/json"
	"errors"
	"math"
	"math/big"
	"reflect"
	"strings"
	"testing"
	"time"

	shamir "github.com/shamir-db/shamir-db-go"
	"github.com/shamir-db/shamir-db-go/ddl"
	"github.com/shamir-db/shamir-db-go/query"
	"github.com/shamir-db/shamir-db-go/receipt"
	"github.com/shamir-db/shamir-db-go/value"
)

var ada = value.RecordID{15: 7}

func rows(rows ...map[string]any) *shamir.Result {
	result := &shamir.Result{Alias: "people", Rows: []shamir.Row{}}
	for _, fields := range rows {
		result.Rows = append(result.Rows, shamir.Row{ID: ada, Fields: fields})
	}
	return result
}

type address struct {
	City string `shamir:"city"`
	Zip  *int32 `shamir:"zip"`
}

type stamps struct {
	Created time.Time `shamir:"created_at"`
	Version uint8     `shamir:"version"`
}

type temporalRecord struct {
	Created time.Time     `shamir:"created_at_ns"`
	Elapsed time.Duration `shamir:"elapsed_ns"`
}

type temporalUserFields struct {
	TTL       time.Duration `shamir:"ttl_ms"`
	CreatedAt time.Time     `shamir:"created_at_ns"`
}

type temporalUserMap map[string]temporalUserFields

type temporalUserOptions struct {
	OneOf []temporalUserFields `shamir:"one_of"`
}

type typedJournalValueChange struct {
	Value temporalUserFields `shamir:"value"`
}

type typedJournalValueEvent struct {
	Timestamp time.Time                 `shamir:"timestamp_ns"`
	Changes   []typedJournalValueChange `shamir:"changes"`
}

type typedJournalUserValues struct {
	Events []typedJournalValueEvent `shamir:"events"`
}

type defaultUserRule struct {
	Default temporalUserFields `shamir:"default"`
}

type defaultUserValues struct {
	Rules []defaultUserRule `shamir:"schema"`
}

type auditUserRecord struct {
	Time    time.Time          `shamir:"time_ns"`
	Details temporalUserFields `shamir:"details"`
}

type auditUserValues struct {
	Records []auditUserRecord `shamir:"records"`
}

type timeTextRecord struct {
	At time.Time `shamir:"at"`
}

type durationRecord struct {
	Wait time.Duration `shamir:"wait"`
}

type level string

type person struct {
	stamps
	ID       value.RecordID   `shamir:"_id"`
	Name     string           `shamir:"name"`
	Nick     string           `shamir:"nick,nullzero"`
	Age      *int             `shamir:"age"`
	Level    level            `shamir:"level"`
	Score    float64          `shamir:"score"`
	Share    float32          `shamir:"share"`
	Balance  value.Decimal    `shamir:"balance"`
	Huge     big.Int          `shamir:"huge"`
	Friend   *value.RecordID  `shamir:"friend"`
	Key      []byte           `shamir:"key"`
	Digest   [2]byte          `shamir:"digest"`
	Home     address          `shamir:"home"`
	Others   []address        `shamir:"others"`
	Counts   map[string]int64 `shamir:"counts"`
	Anything any              `shamir:"anything"`
	Rest     map[string]any   `shamir:",rest"`
	Local    func()           `shamir:"-"`
	hidden   int
}

func TestDecodeARecord(t *testing.T) {
	got, err := shamir.Decode[person](rows(map[string]any{
		"_id": int64(99), "name": "Ada", "nick": nil, "age": int64(37), "level": "high", "score": int64(5), "share": 0.1,
		"balance": "12.50", "huge": uint64(math.MaxUint64), "friend": ada.String(), "key": []byte{1, 2}, "digest": []byte{3, 4},
		"home":   map[string]any{"city": "Paris", "zip": nil, "street": "not asked for"},
		"others": []any{map[string]any{"city": "Bonn", "zip": int64(53)}, map[string]any{}},
		"counts": map[string]any{"a": int64(1)}, "anything": []any{int64(1), "b"},
		"created_at": "2026-12-30T10:00:00Z", "version": int64(255), "later": true,
	}))
	if err != nil {
		t.Fatal(err)
	}
	age, zip, friend := 37, int32(53), ada
	var huge big.Int
	huge.SetUint64(math.MaxUint64)
	want := person{
		stamps: stamps{Created: time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC), Version: 255},
		ID:     ada, Name: "Ada", Age: &age, Level: "high", Score: 5, Share: 0.1, Balance: "12.50", Huge: huge, Friend: &friend,
		Key: []byte{1, 2}, Digest: [2]byte{3, 4}, Home: address{City: "Paris"}, Others: []address{{City: "Bonn", Zip: &zip}, {}},
		Counts: map[string]int64{"a": 1}, Anything: []any{int64(1), "b"}, Rest: map[string]any{"later": true},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got  %+v\nwant %+v", got, want)
	}
	if got.hidden != 0 {
		t.Error("a field that is not exported was written")
	}
}

func TestDecodeIDWinsOverStoredField(t *testing.T) {
	row := shamir.Row{ID: ada, Fields: map[string]any{"_id": int64(7), "name": "Ada"}}
	got, err := shamir.Decode[person](row)
	if err != nil {
		t.Fatal(err)
	}
	if got.ID != ada {
		t.Errorf("record ID = %v, want %v", got.ID, ada)
	}
	if !reflect.DeepEqual(row.Fields, map[string]any{"_id": int64(7), "name": "Ada"}) {
		t.Errorf("row fields changed: got %#v, want %#v", row.Fields, map[string]any{"_id": int64(7), "name": "Ada"})
	}
}

func TestDecodeTemporalReceipts(t *testing.T) {
	got, err := shamir.Decode[receipt.Activity](&shamir.Result{Receipt: map[string]any{
		"created_at_ns": uint64(1_700_000_000_000_000_001), "idle_ns": uint64(2_500_000_000),
		"elapsed_ns": uint64(3_000_000_000), "open_ns": uint64(4_000_000_000),
	}})
	if err != nil || !got.CreatedAt.Equal(time.Unix(0, 1_700_000_000_000_000_001).UTC()) || got.Idle != 2500*time.Millisecond || got.Elapsed != 3*time.Second || got.Open != 4*time.Second {
		t.Fatalf("activity is %+v, %v", got, err)
	}
	absent, err := shamir.Decode[receipt.Backup](&shamir.Result{Receipt: map[string]any{}})
	if err != nil || !absent.StartedAt.IsZero() {
		t.Errorf("absent timestamp is %+v, %v", absent, err)
	}
	line, err := shamir.Decode[receipt.LogLine](&shamir.Result{Receipt: map[string]any{}})
	if err != nil || line.Time != nil {
		t.Errorf("absent optional timestamp is %+v, %v", line, err)
	}
	nullLine, err := shamir.Decode[receipt.LogLine](&shamir.Result{Receipt: map[string]any{"time_ns": nil}})
	if err != nil || nullLine.Time != nil {
		t.Errorf("null optional timestamp is %+v, %v", nullLine, err)
	}
	maxTime, err := shamir.Decode[struct {
		At time.Time `shamir:"created_at_ns"`
	}](&shamir.Result{Receipt: map[string]any{"created_at_ns": uint64(math.MaxUint64)}})
	if err != nil || !maxTime.At.Equal(time.Unix(18_446_744_073, 709_551_615).UTC()) {
		t.Errorf("maximum timestamp is %+v, %v", maxTime, err)
	}
	started, err := shamir.Decode[receipt.Backup](&shamir.Result{Receipt: map[string]any{"started_at_unix_ns": uint64(1_700_000_000_000_000_123)}})
	if err != nil || !started.StartedAt.Equal(time.Unix(0, 1_700_000_000_000_000_123).UTC()) {
		t.Errorf("Unix-nanosecond start is %+v, %v", started, err)
	}
	restSessionExpiry, err := shamir.Decode[struct {
		ExpiresAt time.Time `shamir:"expires_at_ns"`
	}](&shamir.Reply{Kind: "rest_session_opened", Members: map[string]any{"expires_at_ns": uint64(1_700_000_000_000_000_456)}})
	if err != nil || !restSessionExpiry.ExpiresAt.Equal(time.Unix(0, 1_700_000_000_000_000_456).UTC()) || restSessionExpiry.ExpiresAt.Location() != time.UTC {
		t.Errorf("rest-session expiry is %+v, %v", restSessionExpiry, err)
	}
	enrollmentExpiry, err := shamir.Decode[struct {
		ExpiresAt time.Time `shamir:"expires_at_ns"`
	}](&shamir.Reply{Kind: "auth_key_enrollment_challenge", Members: map[string]any{"expires_at_ns": uint64(1_700_000_000_000_000_789)}})
	if err != nil || !enrollmentExpiry.ExpiresAt.Equal(time.Unix(0, 1_700_000_000_000_000_789).UTC()) || enrollmentExpiry.ExpiresAt.Location() != time.UTC {
		t.Errorf("auth-key enrollment expiry is %+v, %v", enrollmentExpiry, err)
	}
	buffer, err := shamir.Decode[receipt.BufferSize](&shamir.Result{Receipt: map[string]any{"ttl_ms": uint64(1250)}})
	if err != nil || buffer.TTL == nil || *buffer.TTL != 1250*time.Millisecond {
		t.Errorf("millisecond duration is %+v, %v", buffer, err)
	}
	maxDuration := time.Duration(math.MaxInt64)
	table, err := shamir.Decode[receipt.Table](&shamir.Result{Receipt: map[string]any{
		"retention": map[string]any{"max_age_secs": uint64(math.MaxUint64)},
		"buffer":    map[string]any{"ttl_ms": uint64(math.MaxUint64)},
	}})
	if err != nil || table.Retention == nil || table.Retention.MaxAge == nil || *table.Retention.MaxAge != maxDuration ||
		table.Buffer == nil || table.Buffer.TTL == nil || *table.Buffer.TTL != maxDuration {
		t.Errorf("nested table retention and buffer saturation is %+v, %v", table, err)
	}
	status, err := shamir.Decode[receipt.Status](&shamir.Reply{Kind: "status", Members: map[string]any{
		"status": map[string]any{"repositories": []any{map[string]any{
			"effective": map[string]any{"changelog_retention_max_age_secs": uint64(math.MaxUint64)},
		}}},
	}})
	if err != nil || len(status.Status.Repositories) != 1 ||
		status.Status.Repositories[0].Effective.ChangelogRetentionMaxAge == nil ||
		*status.Status.Repositories[0].Effective.ChangelogRetentionMaxAge != maxDuration {
		t.Errorf("nested effective durability saturation is %+v, %v", status, err)
	}
	type bounded struct {
		Wait time.Duration `shamir:"idle_ns"`
	}
	if _, err := shamir.Decode[bounded](&shamir.Result{Receipt: map[string]any{"idle_ns": uint64(math.MaxInt64) + 1}}); !errors.Is(err, shamir.ErrDecode) {
		t.Errorf("overflowing duration: %v", err)
	}
	type seconds struct {
		Wait time.Duration `shamir:"interval_seconds"`
	}
	if _, err := shamir.Decode[seconds](&shamir.Result{Receipt: map[string]any{"interval_seconds": uint64(math.MaxInt64/int64(time.Second)) + 1}}); !errors.Is(err, shamir.ErrDecode) {
		t.Errorf("overflowing seconds duration: %v", err)
	}
	missing, err := shamir.Decode[receipt.BackupSchedule](&shamir.Result{Receipt: map[string]any{}})
	if err != nil || missing.Interval != 0 || missing.NextRun != nil {
		t.Errorf("absent schedule fields are %+v, %v", missing, err)
	}
	nullSchedule, err := shamir.Decode[receipt.BackupSchedule](&shamir.Result{Receipt: map[string]any{"next_run_unix_ns": nil}})
	if err != nil || nullSchedule.NextRun != nil {
		t.Errorf("null schedule time is %+v, %v", nullSchedule, err)
	}
	present, err := shamir.Decode[receipt.BackupSchedule](&shamir.Result{Receipt: map[string]any{"interval_seconds": uint64(3600), "next_run_unix_ns": "1700000000000000001"}})
	if err != nil || present.Interval != time.Hour || present.NextRun == nil || !present.NextRun.Equal(time.Unix(0, 1_700_000_000_000_000_001).UTC()) {
		t.Errorf("schedule fields are %+v, %v", present, err)
	}
	for _, test := range []struct {
		name  string
		value any
		want  time.Time
	}{
		{"microseconds", uint64(1_700_000_000_000_001), time.Unix(1_700_000_000, 1_000).UTC()},
		{"maximum", ^uint64(0), time.Unix(18_446_744_073_709, 551_615_000).UTC()},
	} {
		got, err := shamir.Decode[receipt.MigrationResult](&shamir.Result{Receipt: map[string]any{"applied_at_unix_micros": test.value}})
		if err != nil || got.AppliedAt == nil || !got.AppliedAt.Equal(test.want) {
			t.Errorf("%s microsecond timestamp is %+v, %v; want %v", test.name, got, err, test.want)
		}
	}
	missingApplied, err := shamir.Decode[receipt.MigrationResult](&shamir.Result{Receipt: map[string]any{"applied_at_unix_micros": nil}})
	if err != nil || missingApplied.AppliedAt != nil {
		t.Errorf("missing migration applied time is %+v, %v", missingApplied, err)
	}
	absentApplied, err := shamir.Decode[receipt.MigrationResult](&shamir.Result{Receipt: map[string]any{}})
	if err != nil || absentApplied.AppliedAt != nil {
		t.Errorf("absent migration applied time is %+v, %v", absentApplied, err)
	}
	authKey, err := shamir.Decode[receipt.AuthKey](&shamir.Result{Receipt: map[string]any{
		"created_at_ns": uint64(1_700_000_000_000_000_001), "revoked_at_ns": uint64(1_700_000_000_000_000_002),
	}})
	if err != nil || !authKey.CreatedAt.Equal(time.Unix(0, 1_700_000_000_000_000_001).UTC()) || authKey.RevokedAt == nil || !authKey.RevokedAt.Equal(time.Unix(0, 1_700_000_000_000_000_002).UTC()) {
		t.Errorf("auth-key times are %+v, %v", authKey, err)
	}
	activeKey, err := shamir.Decode[receipt.AuthKey](&shamir.Result{Receipt: map[string]any{
		"created_at_ns": uint64(1_700_000_000_000_000_001), "revoked_at_ns": nil,
	}})
	if err != nil || activeKey.RevokedAt != nil {
		t.Errorf("nil optional revocation time is %+v, %v", activeKey, err)
	}
	auditPage, err := shamir.Decode[receipt.Audit](&shamir.Reply{Kind: "read_audit", Members: map[string]any{
		"records": []any{map[string]any{"time_ns": uint64(1_700_000_000_000_000_005)}},
	}})
	if err != nil || len(auditPage.Records) != 1 || !auditPage.Records[0].Time.Equal(time.Unix(0, 1_700_000_000_000_000_005).UTC()) {
		t.Errorf("nested root audit time is %+v, %v", auditPage, err)
	}
	userTime, err := shamir.Decode[temporalRecord](rows(map[string]any{
		"created_at_ns": uint64(1_700_000_000_000_000_001), "elapsed_ns": uint64(time.Second),
	}))
	if !errors.Is(err, shamir.ErrDecode) || !userTime.Created.IsZero() || userTime.Elapsed != 0 {
		t.Errorf("timestamp-shaped user fields were converted: %+v, %v", userTime, err)
	}
	retention, err := shamir.Decode[receipt.Retention](&shamir.Result{Receipt: map[string]any{"max_age_secs": uint64(90)}})
	if err != nil || retention.MaxAge == nil || *retention.MaxAge != 90*time.Second {
		t.Errorf("seconds retention is %+v, %v", retention, err)
	}
	changelog, err := shamir.Decode[receipt.Durability](&shamir.Result{Receipt: map[string]any{"changelog_retention_max_age_secs": uint64(90)}})
	if err != nil || changelog.ChangelogRetentionMaxAge == nil || *changelog.ChangelogRetentionMaxAge != 90*time.Second {
		t.Errorf("seconds changelog retention is %+v, %v", changelog, err)
	}
	total, err := shamir.Decode[receipt.Cost](&shamir.Result{Receipt: map[string]any{"total_nanos": uint64(3_000_000_123)}})
	if err != nil || total.Total != 3*time.Second+123*time.Nanosecond {
		t.Errorf("nanosecond total is %+v, %v", total, err)
	}
	if _, err := shamir.Decode[receipt.Cost](&shamir.Result{Receipt: map[string]any{"total_nanos": uint64(math.MaxInt64) + 1}}); !errors.Is(err, shamir.ErrDecode) {
		t.Errorf("overflowing total_nanos was not refused: %v", err)
	}
	hold, err := shamir.Decode[receipt.JournalHold](&shamir.Result{Receipt: map[string]any{"expires_in_secs": uint64(61)}})
	if err != nil || hold.ExpiresIn != 61*time.Second {
		t.Errorf("seconds expiry duration is %+v, %v", hold, err)
	}
	if _, err := shamir.Decode[receipt.JournalHold](&shamir.Result{Receipt: map[string]any{"expires_in_secs": uint64(math.MaxInt64/int64(time.Second)) + 1}}); !errors.Is(err, shamir.ErrDecode) {
		t.Errorf("overflowing expires_in_secs was not refused: %v", err)
	}
	if _, err := shamir.Decode[receipt.Durability](&shamir.Result{Receipt: map[string]any{"changelog_retention_max_age_secs": uint64(math.MaxInt64/int64(time.Second)) + 1}}); err != nil {
		t.Errorf("overflowing changelog retention was not saturated: %v", err)
	}
	change, err := shamir.Decode[receipt.ChangeEvent](&shamir.Result{Receipt: map[string]any{"timestamp_ns": uint64(1_700_000_000_000_000_004)}})
	if err != nil || !change.Timestamp.Equal(time.Unix(0, 1_700_000_000_000_000_004).UTC()) {
		t.Errorf("change event time is %+v, %v", change, err)
	}
	status, err = shamir.Decode[receipt.Status](&shamir.Reply{Kind: "status", Members: map[string]any{
		"status": map[string]any{
			"uptime_ms":   uint64(2500),
			"replication": []any{map[string]any{"receipt_age_ns": uint64(125)}},
			"repositories": []any{map[string]any{"wal": map[string]any{
				"first_pending_age_ns": uint64(250), "sync_duration_ns": uint64(500),
			}}},
		},
	}})
	if err != nil || status.Status.Uptime != 2500*time.Millisecond || status.Status.Replication[0].ReceiptAge == nil ||
		*status.Status.Replication[0].ReceiptAge != 125*time.Nanosecond ||
		status.Status.Repositories[0].WAL.FirstPendingAge == nil || *status.Status.Repositories[0].WAL.FirstPendingAge != 250*time.Nanosecond ||
		status.Status.Repositories[0].WAL.SyncDuration != 500*time.Nanosecond {
		t.Errorf("nested root status durations are %+v, %v", status, err)
	}
	userTextTime, err := shamir.Decode[timeTextRecord](rows(map[string]any{"at": "2026-12-30T10:00:00Z"}))
	if err != nil || !userTextTime.At.Equal(time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)) {
		t.Errorf("user text timestamp decode changed: %+v, %v", userTextTime, err)
	}
	userDuration, err := shamir.Decode[durationRecord](rows(map[string]any{"wait": int64(time.Second)}))
	if err != nil || userDuration.Wait != time.Second {
		t.Errorf("user duration decode changed: %+v, %v", userDuration, err)
	}
}

func TestDecodeIndexWorkStates(t *testing.T) {
	completed := time.Unix(1_700_000_000, 123_000_000).UTC()
	recovered := time.Unix(1_700_000_001, 456_000_000).UTC()
	fault := map[string]any{"code": "internal"}
	for _, test := range []struct {
		name      string
		wire      any
		state     string
		completed *time.Time
		fault     map[string]any
	}{
		{name: "in progress", wire: "in_progress", state: "in_progress"},
		{name: "succeeded", wire: map[string]any{"succeeded": map[string]any{"state": "failed", "fault": fault, "completed_at": uint64(1_700_000_000_123)}}, state: "succeeded", completed: &completed},
		{name: "succeeded after restart", wire: map[string]any{"succeeded_via_crash_recovery": map[string]any{"completed_at_restart": uint64(1_700_000_001_456)}}, state: "succeeded_via_crash_recovery", completed: &recovered},
		{name: "failed", wire: map[string]any{"failed": map[string]any{"state": "succeeded", "completed_at": uint64(1_700_000_000_123), "fault": fault}}, state: "failed", fault: fault},
		{name: "unknown", wire: "unknown", state: "unknown"},
	} {
		t.Run(test.name, func(t *testing.T) {
			got, err := shamir.Decode[receipt.IndexWork](&shamir.Reply{Kind: "ddl_op_status", Members: map[string]any{
				"status": map[string]any{
					"op_id": "8DfbjXLth7APvt3qQPgtf", "kind": "other", "state": test.wire,
				},
			}})
			if err != nil || got.Status == nil || got.Status.State.State != test.state || !reflect.DeepEqual(got.Status.State.Fault, test.fault) {
				t.Fatalf("index work state = %+v, %v; want %q and fault %+v", got, err, test.state, test.fault)
			}
			if test.completed == nil {
				if got.Status.State.CompletedAt != nil {
					t.Errorf("unexpected completion time %v", got.Status.State.CompletedAt)
				}
			} else if got.Status.State.CompletedAt == nil || !got.Status.State.CompletedAt.Equal(*test.completed) || got.Status.State.CompletedAt.Location() != time.UTC {
				t.Errorf("completion time = %v, want UTC %v", got.Status.State.CompletedAt, test.completed)
			}
		})
	}
	missing, err := shamir.Decode[receipt.IndexWork](&shamir.Reply{Kind: "ddl_op_status", Members: map[string]any{"status": nil}})
	if err != nil || missing.Status != nil {
		t.Errorf("missing index work = %+v, %v", missing, err)
	}

	type customCompletion struct {
		At time.Time `shamir:"completed_at_restart"`
	}
	custom, err := shamir.Decode[customCompletion](&shamir.Result{Receipt: map[string]any{"completed_at_restart": uint64(1_700_000_001_456)}})
	if err != nil || !custom.At.Equal(recovered) || custom.At.Location() != time.UTC {
		t.Errorf("custom completion target = %+v, %v", custom, err)
	}
	if _, err := shamir.Decode[customCompletion](&shamir.Result{Receipt: map[string]any{"completed_at_restart": "not milliseconds"}}); err == nil || !strings.Contains(err.Error(), "unsigned millisecond count") {
		t.Errorf("invalid custom restart completion target diagnostic = %v, want unsigned millisecond count", err)
	}
	type directCompletion struct {
		At time.Time `shamir:"completed_at"`
	}
	if _, err := shamir.Decode[directCompletion](&shamir.Result{Receipt: map[string]any{"completed_at": "not milliseconds"}}); err == nil || !strings.Contains(err.Error(), "unsigned millisecond count") {
		t.Errorf("invalid custom completion target diagnostic = %v, want unsigned millisecond count", err)
	}
}

func TestDecodeTemporalReceiptPayloads(t *testing.T) {
	userFields := map[string]any{"ttl_ms": int64(1250), "created_at_ns": "2026-12-30T10:00:00Z"}
	row, err := shamir.Decode[temporalUserFields](rows(userFields))
	want := temporalUserFields{TTL: 1250, CreatedAt: time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)}
	if err != nil || !reflect.DeepEqual(row, want) {
		t.Fatalf("ordinary user fields = %+v, %v; want %+v", row, err, want)
	}

	typedJournal, typedJournalErr := shamir.Decode[typedJournalUserValues](&shamir.Result{Receipt: map[string]any{
		"events": []any{map[string]any{
			"timestamp_ns": uint64(1_700_000_000_000_000_001),
			"changes":      []any{map[string]any{"value": userFields}},
		}},
	}})
	if typedJournalErr != nil ||
		!typedJournal.Events[0].Timestamp.Equal(time.Unix(0, 1_700_000_000_000_000_001).UTC()) ||
		!reflect.DeepEqual(typedJournal.Events[0].Changes[0].Value, row) {
		t.Errorf("typed journal protocol and payload fields = %+v, %v; ordinary row = %+v", typedJournal, typedJournalErr, row)
	}

	defaults, defaultErr := shamir.Decode[defaultUserValues](&shamir.Result{Receipt: map[string]any{
		"schema": []any{map[string]any{"default": userFields}},
	}})
	if defaultErr != nil || !reflect.DeepEqual(defaults.Rules[0].Default, row) {
		t.Errorf("schema default = %+v, %v; ordinary row = %+v", defaults, defaultErr, row)
	}
	function, functionErr := shamir.Decode[temporalUserFields](&shamir.Result{Value: userFields})
	if functionErr != nil || !reflect.DeepEqual(function, row) {
		t.Errorf("function result = %+v, %v; ordinary row = %+v", function, functionErr, row)
	}
	audit, auditErr := shamir.Decode[auditUserValues](&shamir.Reply{Kind: "read_audit", Members: map[string]any{
		"records": []any{map[string]any{
			"time_ns": uint64(1_700_000_000_000_000_005), "details": userFields,
		}},
	}})
	if auditErr != nil || !reflect.DeepEqual(audit.Records[0].Details, row) ||
		!audit.Records[0].Time.Equal(time.Unix(0, 1_700_000_000_000_000_005).UTC()) {
		t.Errorf("audit details = %+v, %v; ordinary row = %+v", audit, auditErr, row)
	}

	options, optionsErr := shamir.Decode[temporalUserOptions](&shamir.Result{Receipt: map[string]any{
		"one_of": []any{userFields},
	}})
	if optionsErr != nil || !reflect.DeepEqual(options.OneOf, []temporalUserFields{row}) {
		t.Errorf("one_of user payload = %+v, %v; ordinary row = %+v", options, optionsErr, row)
	}
	mapEdge, mapEdgeErr := shamir.Decode[temporalUserMap](&shamir.Result{Receipt: map[string]any{
		"value": userFields,
	}})
	if mapEdgeErr != nil || !reflect.DeepEqual(mapEdge["value"], row) {
		t.Errorf("map value user payload = %+v, %v; ordinary row = %+v", mapEdge, mapEdgeErr, row)
	}

}

func TestDecodeSchemaDefaultPresenceRoundTrips(t *testing.T) {
	got, err := shamir.Decode[receipt.Schema](&shamir.Result{Receipt: map[string]any{
		"get_table_schema": "settings", "repo": "main", "schema_version": uint64(4),
		"schema": []any{
			map[string]any{"path": []any{"missing"}, "type": "any"},
			map[string]any{"path": []any{"null"}, "type": "any", "nullable": true, "default": nil},
			map[string]any{"path": []any{"set"}, "type": "any", "default": "ready"},
		},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if got.Rules[0].HasDefault || !got.Rules[1].HasDefault || got.Rules[1].Default != nil ||
		got.Rules[1].Nullable == nil || !*got.Rules[1].Nullable ||
		!got.Rules[2].HasDefault || got.Rules[2].Default != "ready" {
		t.Fatalf("decoded defaults: absent=%+v explicit-null=%+v value=%+v", got.Rules[0], got.Rules[1], got.Rules[2])
	}

	rules := make([]ddl.FieldRule, len(got.Rules))
	for i, read := range got.Rules {
		rule := ddl.Rule(query.Path(read.Path...), ddl.FieldType(read.Type))
		if read.Nullable != nil && *read.Nullable {
			rule = rule.Nullable()
		}
		if read.HasDefault {
			rule = rule.Default(read.Default)
		}
		rules[i] = rule
	}
	body, err := query.ExecuteRequest("db", query.NewBatch().Add("rules", ddl.SetTableSchema("settings", rules...).ExpectedVersion(got.SchemaVersion))).Named()
	if err != nil {
		t.Fatal(err)
	}
	var request map[string]any
	if err := json.Unmarshal(body, &request); err != nil {
		t.Fatal(err)
	}
	batch, ok := request["batch"].(map[string]any)
	if !ok {
		t.Fatalf("request has no batch: %s", body)
	}
	queries, ok := batch["queries"].(map[string]any)
	if !ok {
		t.Fatalf("batch has no queries: %s", body)
	}
	setSchema, ok := queries["rules"].(map[string]any)
	if !ok {
		t.Fatalf("query has no schema set: %s", body)
	}
	records, ok := setSchema["schema"].([]any)
	if !ok || len(records) != 3 {
		t.Fatalf("schema rules are %#v", setSchema["schema"])
	}
	absent, ok := records[0].(map[string]any)
	if !ok {
		t.Fatalf("first rule is %#v", records[0])
	}
	explicitNull, ok := records[1].(map[string]any)
	if !ok {
		t.Fatalf("second rule is %#v", records[1])
	}
	if version, ok := setSchema["expected_version"].(float64); !ok || version != 4 {
		t.Errorf("schema version was not carried into the set: %#v", setSchema["expected_version"])
	}
	if _, found := absent["default"]; found {
		t.Errorf("absent default was written: %#v", absent)
	}
	if value, found := explicitNull["default"]; !found || value != nil {
		t.Errorf("explicit null default was not written: %#v", explicitNull)
	}
	if nullable, found := explicitNull["nullable"]; !found || nullable != true {
		t.Errorf("nullable was not written: %#v", explicitNull)
	}
	withValue, ok := records[2].(map[string]any)
	if !ok || withValue["default"] != "ready" {
		t.Errorf("explicit value default was not written: %#v", records[2])
	}
}

func TestDecodeWholeResults(t *testing.T) {
	two := rows(map[string]any{"name": "Ada"}, map[string]any{"name": "Bo"})
	people, err := shamir.Decode[[]person](two)
	if err != nil || len(people) != 2 || people[1].Name != "Bo" || people[1].ID != ada {
		t.Errorf("got %+v, %v", people, err)
	}
	pointers, err := shamir.Decode[[]*person](two)
	if err != nil || len(pointers) != 2 || pointers[0].Name != "Ada" {
		t.Errorf("got %+v, %v", pointers, err)
	}
	maps, err := shamir.Decode[[]map[string]any](two)
	if err != nil || !reflect.DeepEqual(maps, []map[string]any{{"name": "Ada"}, {"name": "Bo"}}) {
		t.Errorf("got %+v, %v", maps, err)
	}
	none, err := shamir.Decode[[]person](rows())
	if err != nil || none == nil || len(none) != 0 {
		t.Errorf("no records are %#v, %v", none, err)
	}
	one, err := shamir.Decode[*person](two.Rows[1])
	if err != nil || one.Name != "Bo" {
		t.Errorf("a row became %+v, %v", one, err)
	}
	// The record ID wins over a stored member with the same name, even when its type is wrong.
	own, err := shamir.Decode[struct {
		ID string `shamir:"_id"`
	}](shamir.Row{ID: ada, Fields: map[string]any{"_id": int64(7)}})
	if err != nil || own.ID != ada.String() {
		t.Errorf("got %+v, %v", own, err)
	}

	count, err := shamir.Decode[int64](&shamir.Result{Value: int64(3)})
	if err != nil || count != 3 {
		t.Errorf("the value of a function is %d, %v", count, err)
	}
	change, err := shamir.Decode[receipt.Change](&shamir.Result{Receipt: map[string]any{"dropped_table": "t", "existed": true}})
	if err != nil || change.Existed == nil || !*change.Existed || change.Created != nil || change.Rest["dropped_table"] != "t" {
		t.Errorf("the receipt is %+v, %v", change, err)
	}
	opened, err := shamir.Decode[receipt.SessionsEnded](&shamir.Reply{Kind: "sessions_ended", Members: map[string]any{"count": int64(2)}})
	if err != nil || opened.Count != 2 {
		t.Errorf("the reply is %+v, %v", opened, err)
	}
	page, err := shamir.Decode[[]person](&shamir.Reply{Kind: "cursor_page", Page: two})
	if err != nil || len(page) != 2 {
		t.Errorf("the page is %+v, %v", page, err)
	}
}

func TestDecodeSaysWhatDoesNotFit(t *testing.T) {
	field := func(name string, v any) *shamir.Result { return rows(map[string]any{name: v}) }
	decode := func(from shamir.Answer) error {
		_, err := shamir.Decode[person](from)
		return err
	}
	const secret = "secret"
	corrupt := field("name", "Ada")
	corrupt.Corrupt = []shamir.CorruptRecord{{Table: "users"}}
	for _, test := range []struct {
		name  string
		err   error
		code  shamir.Code
		place string
		says  string
	}{
		{"null", decode(field("name", nil)), shamir.ErrDecode, `field "name"`, "null does not fit a string"},
		{"a float", decode(field("age", 1.5)), shamir.ErrDecode, `field "age"`, "a float does not fit a int"},
		{"an integer that is too large", decode(field("version", int64(256))), shamir.ErrDecode, `field "version"`, "an integer does not fit a uint8"},
		{"a negative one", decode(field("version", int64(-1))), shamir.ErrDecode, `field "version"`, "an integer does not fit a uint8"},
		{"an inexact float", decode(field("score", int64(1<<53+1))), shamir.ErrDecode, `field "score"`, "an integer does not fit a float64"},
		{"the largest integer", decode(field("score", int64(math.MaxInt64))), shamir.ErrDecode, `field "score"`, "an integer does not fit"},
		{"a float32", decode(field("share", 1e300)), shamir.ErrDecode, `field "share"`, "a float does not fit a float32"},
		{"a text for a number", decode(field("age", secret)), shamir.ErrDecode, `field "age"`, "a text does not fit"},
		{"bytes for a text", decode(field("name", []byte(secret))), shamir.ErrDecode, `field "name"`, "bytes (6) does not fit"},
		{"a float for a decimal", decode(field("balance", 1.5)), shamir.ErrDecode, `field "balance"`, "a float is no exact decimal"},
		{"a text for a decimal", decode(field("balance", secret)), shamir.ErrDecode, `field "balance"`, "a text is no exact decimal"},
		{"a text for an integer", decode(field("huge", secret)), shamir.ErrDecode, `field "huge"`, "a text is no integer"},
		{"a text for a record id", decode(field("friend", secret)), shamir.ErrDecode, `field "friend"`, "a text is no record id"},
		{"a text for a time", decode(field("created_at", secret)), shamir.ErrDecode, `field "created_at"`, "the text is no time.Time"},
		{"an integer for a time", decode(field("created_at", int64(1))), shamir.ErrDecode, `field "created_at"`, "an integer does not fit a time.Time"},
		{"bytes of another length", decode(field("digest", []byte{1})), shamir.ErrDecode, `field "digest"`, "1 bytes do not fit"},
		{"a list for an object", decode(field("home", []any{})), shamir.ErrDecode, `field "home"`, "a list does not fit"},
		{"an object for a list", decode(field("others", map[string]any{})), shamir.ErrDecode, `field "others"`, "an object does not fit"},
		{"a place inside", decode(field("others", []any{map[string]any{}, map[string]any{"zip": secret}})), shamir.ErrDecode,
			`field "others", item 1, field "zip"`, "a text does not fit a int32"},
		{"a place in a map", decode(field("counts", map[string]any{"a": secret})), shamir.ErrDecode, `field "counts", field "a"`, "a text does not fit a int64"},
		{"no record", decode(rows()), shamir.ErrNotFound, "", "there is no record"},
		{"two records", decode(rows(nil, nil)), shamir.ErrDecode, "", "there are 2 records"},
		{"no result", decode((*shamir.Result)(nil)), shamir.ErrDecode, "", "there is no result"},
		{"absent alias", decode((&shamir.Results{}).Get("missing")), shamir.ErrDecode, "", "there is no result"},
		{"no reply", decode((*shamir.Reply)(nil)), shamir.ErrDecode, "", "there is no reply"},
		{"nothing", decode(nil), shamir.ErrDecode, "", "nothing to decode"},
		{"a batch", decode(&shamir.Reply{Kind: "batch", Results: &shamir.Results{}}), shamir.ErrDecode, "", "a batch has a result for each operation"},
		{"a skipped operation", decode(&shamir.Result{Skipped: true}), shamir.ErrDecode, "", "was skipped"},
		{"records that the server could not read", decode(corrupt), shamir.ErrDecode, "", "could not read 1 records"},
		{"a batch inside", decode(&shamir.Result{Results: &shamir.Results{}}), shamir.ErrDecode, "", "decode those of its Results"},
		{"a loop without a turn", decode(&shamir.Result{Turns: []*shamir.Results{}}), shamir.ErrDecode, "", "the results of its Turns"},
	} {
		t.Run(test.name, func(t *testing.T) {
			var failure *shamir.Error
			if !errors.As(test.err, &failure) || !errors.Is(test.err, test.code) {
				t.Fatalf("got %v, want %s", test.err, test.code)
			}
			if failure.Place != test.place || !strings.Contains(failure.Message, test.says) {
				t.Errorf("got %q at %q, want %q at %q", failure.Message, failure.Place, test.says, test.place)
			}
			wantOutcome := shamir.Applied
			if test.name == "no result" || test.name == "absent alias" || test.name == "no reply" || test.name == "nothing" {
				wantOutcome = shamir.OutcomeUnknown
			}
			if failure.Outcome != wantOutcome || failure.Retryable {
				t.Errorf("the request itself has run: %+v", failure)
			}
			if strings.Contains(test.err.Error(), secret) {
				t.Errorf("the error shows a value: %v", test.err)
			}
		})
	}
	_, err := shamir.Decode[[]person](rows(map[string]any{}, map[string]any{"name": int64(1)}))
	var failure *shamir.Error
	if !errors.As(err, &failure) || failure.Place != `row 1, field "name"` {
		t.Errorf("got %v", err)
	}
}

// texted is a struct for a record that is read from a text elsewhere.
type texted struct {
	Name string `shamir:"name"`
}

func (*texted) UnmarshalText([]byte) error { return errors.New("this is no text") }

// The tags decide how a record is read, also where the type can be read from a text.
func TestDecodeByTheTags(t *testing.T) {
	from := rows(map[string]any{"name": "Ada"})
	if own, err := shamir.Decode[[]texted](from); err != nil || own[0].Name != "Ada" {
		t.Errorf("got %+v, %v", own, err)
	}
	if promoted, err := shamir.Decode[struct {
		time.Time
		Name string `shamir:"name"`
	}](from); err != nil || promoted.Name != "Ada" {
		t.Errorf("got %+v, %v", promoted, err)
	}
}

// The option omitzero is for writing. It stands beside the other one in any order.
func TestDecodeWithTheOptionsOfWriting(t *testing.T) {
	type digit uint8
	type counted struct {
		Name   string   `shamir:"name,omitzero"`
		Nick   string   `shamir:"nick,omitzero,nullzero"`
		Mail   string   `shamir:"mail,nullzero,omitzero"`
		Digits [2]digit `shamir:"digits,omitzero"`
	}
	got, err := shamir.Decode[counted](rows(map[string]any{"name": "Ada", "nick": nil, "mail": nil, "digits": []byte{1, 2}}))
	if want := (counted{Name: "Ada", Digits: [2]digit{1, 2}}); err != nil || got != want {
		t.Errorf("got %+v, %v, want %+v", got, err, want)
	}
	if _, err := shamir.Decode[counted](rows(map[string]any{"name": nil})); !errors.Is(err, shamir.ErrDecode) {
		t.Errorf("null for a field without nullzero: %v", err)
	}
}

// A type that Decode cannot use is refused, whatever the record has.
func TestDecodeRefusesTypes(t *testing.T) {
	from := rows(map[string]any{"name": "Ada"})
	for name, test := range map[string]struct {
		decode func() error
		says   string
	}{
		"without a tag": {func() error { _, err := shamir.Decode[struct{ Name string }](from); return err }, "has no name"},
		"an unknown option": {func() error {
			_, err := shamir.Decode[struct {
				Name string `shamir:"name,nullzero,other"`
			}](from)
			return err
		}, `unknown option "other"`},
		"an option of package json": {func() error {
			_, err := shamir.Decode[struct {
				Name string `shamir:"name,omitempty"`
			}](from)
			return err
		}, `the option "omitempty": write omitzero`},
		"twice the same": {func() error {
			_, err := shamir.Decode[struct {
				A string `shamir:"name"`
				B string `shamir:"name"`
			}](from)
			return err
		}, `two fields`},
		"a rest that is no map": {func() error {
			_, err := shamir.Decode[struct {
				Rest map[string]string `shamir:",rest"`
			}](from)
			return err
		}, "for the rest"},
		"a pointer to a struct that is embedded": {func() error {
			_, err := shamir.Decode[struct {
				*stamps
				Name string `shamir:"name"`
			}](from)
			return err
		}, "embeds a pointer"},
		"nothing for a record": {func() error {
			_, err := shamir.Decode[struct{ hidden string }](from)
			return err
		}, "no field with a tag"},
		"a time":          {func() error { _, err := shamir.Decode[time.Time](from); return err }, "the struct time.Time has no field with a tag"},
		"a large integer": {func() error { _, err := shamir.Decode[*big.Int](from); return err }, "the struct big.Int has no field with a tag"},
		"a list of times": {func() error { _, err := shamir.Decode[[]time.Time](from); return err }, "the struct time.Time has no field with a tag"},
		"a record id":     {func() error { _, err := shamir.Decode[value.RecordID](from); return err }, "an object is no record id"},
		"a skipped call": {func() error {
			_, err := shamir.Decode[*int](&shamir.Result{Skipped: true})
			return err
		}, "was skipped"},
		"a function": {func() error {
			_, err := shamir.Decode[struct {
				Name func() `shamir:"name"`
			}](from)
			return err
		}, "does not fit a func()"},
	} {
		if err := test.decode(); !errors.Is(err, shamir.ErrDecode) || !strings.Contains(err.Error(), test.says) {
			t.Errorf("%s: got %v, want %q", name, err, test.says)
		}
	}
}
