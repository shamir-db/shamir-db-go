package live_test

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	shamir "github.com/shamir-db/shamir-db-go"
	"github.com/shamir-db/shamir-db-go/admin"
	"github.com/shamir-db/shamir-db-go/ddl"
	"github.com/shamir-db/shamir-db-go/internal/transport/livetest"
	"github.com/shamir-db/shamir-db-go/migrate"
	"github.com/shamir-db/shamir-db-go/migration"
	"github.com/shamir-db/shamir-db-go/query"
	"github.com/shamir-db/shamir-db-go/receipt"
	"github.com/shamir-db/shamir-db-go/value"
)

// often asks more often than a program would.
var often = shamir.WaitEvery(20 * time.Millisecond)

// Several copies of a program start at the same moment, on a database that has nothing yet.
func TestProgramsThatMigrateAtOnce(t *testing.T) {
	email := query.Field("email")
	users := migration.New("users", 1, "the accounts",
		ddl.CreateTable("users"), ddl.CreateIndex("users", "by_email", ddl.Unique(email)))
	orders := migration.New("orders", 2, "", ddl.CreateTable("orders"), ddl.CreateIndex("orders", "by_day", ddl.Sorted(query.Field("day"))))
	rules := migration.New("rules", 3, "", ddl.SetTableSchema("users", ddl.Rule(email, ddl.String).Required()))
	schema := migrate.NewSet(users, orders, rules)

	owner := openAdmin(t)
	db := newDatabase(t, owner)
	plan, err := schema.Plan(patient(t), owner, db)
	if err != nil || plan == nil || plan.Migration.ID != "users" || len(plan.Operations) != 2 {
		t.Fatalf("the plan is %+v, %v", plan, err)
	}
	const copies = 4
	ends := make(chan error, copies)
	for range copies {
		client := openAdmin(t)
		go func() {
			_, err := schema.Up(patient(t), client, db, often)
			ends <- err
		}()
	}
	for range copies {
		if err := <-ends; err != nil {
			t.Error(err)
		}
	}
	state, err := schema.Status(patient(t), owner, db)
	if err != nil || len(state.Applied) != 3 || len(state.Pending) != 0 || state.AtWork != nil || state.Running {
		t.Fatalf("the state is %+v, %v", state, err)
	}
	// What the migrations have made is at work.
	mustRun(t, owner, db, query.Insert("users", map[string]any{"email": "ada@example.com"}))
	_, err = owner.Run(patient(t), db, query.Insert("users", map[string]any{"email": "ada@example.com"}))
	wantRefusal(t, "the same address twice", err, shamir.ErrUniqueViolation, shamir.NotApplied)

	// The next start finds nothing to do.
	if applied, err := schema.Up(patient(t), owner, db, often); err != nil || len(applied) != 0 {
		t.Errorf("a second start applies %+v, %v", applied, err)
	}
	if plan, err := schema.Plan(patient(t), owner, db); err != nil || plan != nil {
		t.Errorf("a second plan is %+v, %v", plan, err)
	}
	edited := migration.New("orders", 2, "", ddl.CreateTable("orders"))
	_, err = migrate.NewSet(users, edited, rules).Up(patient(t), owner, db, often)
	wantRefusal(t, "an edited migration", err, migrate.ErrChanged, shamir.NotApplied)
	_, err = migrate.NewSet(users, orders).Up(patient(t), owner, db, often)
	wantRefusal(t, "an older program", err, migrate.ErrAhead, shamir.NotApplied)
	further := migration.New("further", 5, "", ddl.CreateTable("further"))
	_, err = migrate.NewSet(further).Up(patient(t), owner, db, often)
	wantRefusal(t, "a program without the number 4", err, migrate.ErrGap, shamir.NotApplied)
}

// A step that the data refuses ends the migration. The database goes on, and the corrected
// migration does the rest.
func TestMigrationThatIsCorrected(t *testing.T) {
	client := openAdmin(t)
	db := newDatabase(t, client)
	name := query.Field("name")
	people := migration.New("people", 1, "", ddl.CreateTable("people"))
	if applied, err := migrate.NewSet(people).Up(patient(t), client, db, often); err != nil || len(applied) != 1 {
		t.Fatalf("applied are %+v, %v", applied, err)
	}
	mustRun(t, client, db, query.Insert("people", map[string]any{"name": "Ada"}, map[string]any{"name": "Ada"}))

	wrong := migration.New("names", 2, "", ddl.CreateTable("pets"), ddl.CreateIndex("people", "by_name", ddl.Unique(name)))
	applied, err := migrate.NewSet(people, wrong).Up(patient(t), client, db, often)
	wantRefusal(t, "a unique index over the same name twice", err, shamir.ErrValidation, shamir.OutcomeUnknown)
	var failure *shamir.Error
	if len(applied) != 0 || !errors.As(err, &failure) || failure.Place != `migration "names"` {
		t.Errorf("applied are %+v, and the error is %+v", applied, failure)
	}
	mustRun(t, client, db, query.Insert("pets", map[string]any{"name": "Rex"}))

	right := migration.New("names", 2, "", ddl.CreateTable("pets"), ddl.CreateIndex("people", "by_name", ddl.Hash(name)))
	if applied, err = migrate.NewSet(people, right).Up(patient(t), client, db, often); err != nil || len(applied) != 1 || applied[0].ID != "names" {
		t.Errorf("applied are %+v, %v", applied, err)
	}
	if pets := count(t, client, db, "pets"); pets != 1 {
		t.Errorf("there are %d pets", pets)
	}
}

// A program that no longer waits leaves the backup at work, and may wait for it again.
// A backup copies every repository and refuses changes of indexes meanwhile, so it has a server
// without the databases of the other tests.
func TestBackupThatIsWaitedFor(t *testing.T) {
	own := startOwn(t)
	client := openClientOf(t, own, new(pinMemory), "tls", superuser, adminPassword)
	begin := func(directory string) string {
		started := fetch[receipt.BackupStarted](t, client, "default", admin.StartBackup(filepath.Join(own.Dir, directory)))
		return started.Payload.ID
	}
	wait := func(id string) {
		t.Helper()
		if backup, err := client.WaitBackup(patient(t), "default", id, often); err != nil || backup.ID != id || backup.Stage != "Done" || backup.Directory == "" {
			t.Errorf("the backup is %+v, %v", backup, err)
		}
	}
	first := begin("first-backup")
	wait(first)

	second := begin("second-backup")
	over, cancel := context.WithCancel(patient(t))
	cancel()
	_, err := client.WaitBackup(over, "default", second, often)
	wantRefusal(t, "a wait that is given up", err, shamir.ErrCanceled, shamir.OutcomeUnknown)
	wait(second)
	_, err = client.WaitBackup(patient(t), "default", first, often)
	wantRefusal(t, "a backup before the last one", err, shamir.ErrNotFound, shamir.OutcomeUnknown)
}

func fillCancelJobWorkload(t *testing.T, client *shamir.Client, db string) {
	t.Helper()
	const batches, rows, bodySize = 16, 256, 8192
	body := strings.Repeat("x", bodySize)
	for batch := range batches {
		records := make([]map[string]any, rows)
		for i := range records {
			number := batch*rows + i
			records[i] = map[string]any{"name": fmt.Sprintf("user-%05d", number), "body": body}
		}
		mustRun(t, client, db, query.Insert("users", records...))
	}
}

func TestCancelBackup(t *testing.T) {
	own := startOwn(t)
	client := openOwn(t, own, "tls")
	db := newDatabase(t, client, "users")
	fillCancelJobWorkload(t, client, db)

	const attempts = 3
	for attempt := range attempts {
		destination := filepath.Join(own.Dir, fmt.Sprintf("cancelled-backup-%d", attempt))
		started := fetch[receipt.BackupStarted](t, client, db, admin.StartBackup(destination))
		cancelled := fetch[receipt.BackupCancelled](t, client, db, admin.CancelBackup())
		backup, err := client.WaitBackup(patient(t), db, started.Payload.ID, often)
		if backup == nil || backup.ID != started.Payload.ID || backup.Running {
			t.Fatalf("attempt %d: waited backup is %+v, %v", attempt+1, backup, err)
		}
		// A cancellation that came after the copy was done stops nothing: try again.
		if cancelled.Payload.Cancelled && err != nil {
			var failure *shamir.Error
			if !backup.CancelRequested || !errors.As(err, &failure) || failure.Code != shamir.ErrJobFailed || failure.Message != "the backup was cancelled" {
				t.Fatalf("attempt %d: cancellation receipt did not produce terminal cancellation: backup %+v, error %v", attempt+1, backup, err)
			}
			return
		}
		if err != nil || backup.Stage != "Done" || backup.Directory == "" {
			t.Fatalf("attempt %d: the backup was neither cancelled nor finished: %+v, %v", attempt+1, backup, err)
		}
	}
	t.Fatalf("no backup was cancelled in %d attempts", attempts)
}

func TestCancelExport(t *testing.T) {
	own := livetest.Own(t, livetest.Exporting)
	client := openOwn(t, own, "tls")
	db := newDatabase(t, client, "users")
	fillCancelJobWorkload(t, client, db)

	const attempts = 3
	for attempt := range attempts {
		started := fetch[receipt.ExportStarted](t, client, db,
			admin.StartExport(admin.OneTable(db, "main", "users")))
		cancelled := fetch[receipt.ExportCancelled](t, client, db, admin.CancelExport())
		export, err := client.WaitExport(patient(t), db, started.ID, often)
		if export == nil || export.ID != started.ID {
			t.Fatalf("attempt %d: waited export is %+v, %v", attempt+1, export, err)
		}
		if cancelled.Cancelled && err != nil {
			if !errors.Is(err, shamir.ErrJobFailed) || export.Phase != "cancelled" {
				t.Fatalf("attempt %d: cancel receipt did not produce terminal cancellation: %+v, %v", attempt+1, export, err)
			}
			return
		}
		if err != nil || export.Phase != "done" || export.Artifact == "" {
			t.Fatalf("attempt %d: the export was neither cancelled nor finished: %+v, %v", attempt+1, export, err)
		}
	}
	t.Fatalf("no export was cancelled in %d attempts", attempts)
}

func TestWaitForAnIndex(t *testing.T) {
	client := openAdmin(t)
	db := newDatabase(t, client, "users")
	mustRun(t, client, db, ddl.CreateIndex("users", "by_age", ddl.Sorted(query.Field("age"))))
	if err := client.WaitIndex(patient(t), db, "main", "users", "by_age", often); err != nil {
		t.Error(err)
	}
	err := client.WaitIndex(patient(t), db, "main", "users", "by_name", often)
	wantRefusal(t, "an index that nobody builds", err, shamir.ErrNotFound, shamir.OutcomeUnknown)

	renamed, dropped := value.NewRecordID(), value.NewRecordID()
	mustRun(t, client, db, ddl.RenameIndex("users", "by_age", "age").RequestID(renamed))
	if err := client.WaitIndexChange(patient(t), db, "main", "users", renamed, often); err != nil {
		t.Error(err)
	}
	mustRun(t, client, db, ddl.DropIndex("users", "age").RequestID(dropped).Confirm())
	if err := client.WaitIndexChange(patient(t), db, "main", "users", dropped, often); err != nil {
		t.Error(err)
	}
	refused := value.NewRecordID()
	_, err = client.Run(patient(t), db, ddl.RenameIndex("users", "typo", "name").RequestID(refused))
	if err == nil {
		t.Error("an index that is not there was renamed")
	}
	err = client.WaitIndexChange(patient(t), db, "main", "users", refused, often)
	wantRefusal(t, "a change that was refused", err, shamir.ErrJobFailed, shamir.OutcomeUnknown)
	err = client.WaitIndexChange(patient(t), db, "main", "users", value.NewRecordID(), often)
	wantRefusal(t, "a change that nobody has sent", err, shamir.ErrNotFound, shamir.OutcomeUnknown)
}

func TestWaitForAVersion(t *testing.T) {
	client := openAdmin(t)
	db := newDatabase(t, client, "users")
	done, err := client.Transact(patient(t), db, func(ctx context.Context, tx *shamir.Tx) error {
		_, err := tx.Run(ctx, query.Insert("users", map[string]any{"name": "Ada"}))
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := client.WaitVisible(patient(t), db, "main", done.CommitVersion, often); err != nil {
		t.Error(err)
	}
	// This server is no replica.
	_, err = client.WaitReplica(patient(t), db, "main", done.CommitVersion, often)
	wantRefusal(t, "a replica that is none", err, shamir.ErrNotFound, shamir.OutcomeUnknown)
}

// The server writes a line for each request that it refuses. A continuation leads to those that
// were written since, and a loop follows them.
func TestLogOfTheServer(t *testing.T) {
	own := startOwn(t)
	client := openOwn(t, own, "tls")
	db := newDatabase(t, client)
	refuse := func() {
		t.Helper()
		_, err := client.Run(patient(t), db, query.From("nowhere"))
		wantRefusal(t, "a read of no table", err, shamir.ErrUnknownTable, shamir.NotApplied)
	}
	lines := admin.ReadLog().MinLevel(admin.LogWarn).Containing("unknown_table")
	refuse()
	refuse()
	first := fetch[receipt.Log](t, client, db, lines.Limit(1))
	if len(first.Lines) != 1 || !first.Truncated || first.RingID == nil || first.Continuation == "" || first.Restarted || first.Lost != 0 {
		t.Fatalf("the initial refusal line page is %+v", first)
	}
	last := first.Lines[0]
	if last.Level != "warn" || last.Seq == nil || last.Time == nil || last.Offset != nil || last.Truncated ||
		!strings.HasPrefix(last.Target, "shamir_server") || !strings.Contains(last.Message, "unknown_table") {
		t.Fatalf("the first refusal line is %+v", last)
	}
	refuse()
	refuse()
	next := fetch[receipt.Log](t, client, db, lines.After(first.Continuation))
	if len(next.Lines) != 2 || next.Truncated || next.RingID == nil || *next.RingID != *first.RingID ||
		next.Continuation == "" || next.Restarted || next.Lost != 0 ||
		next.Lines[0].Seq == nil || next.Lines[1].Seq == nil ||
		*next.Lines[0].Seq <= *last.Seq || *next.Lines[1].Seq <= *next.Lines[0].Seq {
		t.Errorf("the lines after it are %+v", next)
	}
	var numbers []uint64
	for page, err := range client.FollowLog(db, lines.After(first.Continuation), often).Pages(patient(t)) {
		if err != nil {
			t.Fatal(err)
		}
		for _, line := range page.Lines {
			if line.Seq == nil {
				t.Fatalf("a ring line has no sequence: %+v", line)
			}
			numbers = append(numbers, *line.Seq)
		}
		if len(numbers) == 2 {
			refuse()
			refuse()
		}
		if len(numbers) >= 4 {
			break
		}
	}
	if len(numbers) != 4 || !slices.IsSorted(numbers) || numbers[0] != *next.Lines[0].Seq ||
		numbers[1] != *next.Lines[1].Seq || numbers[2] <= numbers[1] || numbers[0] <= *last.Seq {
		t.Errorf("the lines that were followed are %v, after %d and page %+v", numbers, *last.Seq, next)
	}

	_, err := client.Run(patient(t), db, lines.After("page-2"))
	wantRefusal(t, "a continuation that nobody has given", err, shamir.ErrInvalidRequest, shamir.NotApplied)
	_, err = client.Run(patient(t), db, lines.Source(admin.LogFile))
	wantRefusal(t, "the file of a server without one", err, shamir.ErrNotFound, shamir.NotApplied)
}

// Who reads the audit log leaves a record with what he was looking for.
func TestAuditLogOfTheServer(t *testing.T) {
	client := openAdmin(t)
	db := newDatabase(t, client)
	if none := fetch[receipt.Audit](t, client, db, admin.ReadAudit().User("nobody of "+db).Event("restore")); len(none.Records) != 0 {
		t.Errorf("there are records of nobody: %+v", none)
	}
	reads := admin.ReadAudit().User(superuser).Event("read_audit").Result("ok")
	page := fetch[receipt.Audit](t, client, db, reads.Limit(1))
	if len(page.Records) != 1 || page.Damaged != 0 || page.TooLong != 0 || len(page.DamagedFiles) != 0 || len(page.UnreadableFiles) != 0 || page.BytesRead == 0 {
		t.Fatalf("the newest record is %+v", page)
	}
	read := page.Records[0]
	details, _ := read.Details.(map[string]any)
	if read.User != superuser || read.Event != "read_audit" || read.Result != "ok" || read.Transport == "" || read.Time.IsZero() || len(read.Session) != 8 ||
		details["user"] != "nobody of "+db || details["event"] != "restore" || details["continued"] != false || details["records"] != int64(0) {
		t.Errorf("the record is %+v", read)
	}

	// Page by page to the beginning. The reads themselves do not get in between.
	number := read.Seq
	records, found := admin.ReadAudit().Limit(2), 0
	for pages := 0; ; pages++ {
		page := fetch[receipt.Audit](t, client, db, records)
		for _, record := range page.Records {
			if found++; found > 1 && record.Seq != number-1 {
				t.Fatalf("the record %d stands behind %d", record.Seq, number)
			}
			number = record.Seq
		}
		if page.Continuation == "" {
			if pages == 0 {
				t.Error("everything stands on one page")
			}
			break
		}
		records = records.After(page.Continuation)
	}
	if number != 1 {
		t.Errorf("the first record is number %d", number)
	}
	_, err := client.Run(patient(t), db, admin.ReadLog().After(page.Continuation))
	wantRefusal(t, "a continuation of the audit log for the log", err, shamir.ErrInvalidRequest, shamir.NotApplied)
}

func TestMetricsOfTheServer(t *testing.T) {
	client := openAdmin(t)
	active := admin.ServerMetrics().NamePrefix("shamir_active_")
	all := fetch[receipt.Metrics](t, client, "default", active)
	values := map[string]float64{}
	var names []string
	for _, metric := range all.Samples {
		names = append(names, metric.Name)
		if metric.Kind != "gauge" || metric.Value == nil || metric.Value.Gauge == nil || metric.Value.Counter != nil || metric.Sum != nil {
			t.Errorf("%s is no gauge: %+v", metric.Name, metric)
			continue
		}
		values[metric.Name] = *metric.Value.Gauge
	}
	if all.Total != uint64(len(all.Samples)) || all.Truncated || !slices.IsSorted(names) || values["shamir_active_requests"] < 1 || values["shamir_active_sessions"] < 1 {
		t.Errorf("the metrics are %v of %d, truncated %v", values, all.Total, all.Truncated)
	}
	if one := fetch[receipt.Metrics](t, client, "default", active.Limit(1)); len(one.Samples) != 1 || !one.Truncated || one.Total != all.Total {
		t.Errorf("one of them is %+v", one)
	}
	if none := fetch[receipt.Metrics](t, client, "default", admin.ServerMetrics().NamePrefix("nothing_")); len(none.Samples) != 0 || none.Total != 0 || none.Truncated {
		t.Errorf("a name that nobody has gives %+v", none)
	}
}

type historyFixture struct {
	client *shamir.Client
	db     string
	first  uint64
	second uint64
}

func newHistoryFixture(t *testing.T) historyFixture {
	t.Helper()
	client := openAdmin(t)
	db := newDatabase(t, client, "users")
	mustRun(t, client, db, ddl.SetRetention("users", ddl.KeepAll()).Confirm())
	first := mustRun(t, client, db, query.Insert("users", map[string]any{"name": "Ada", "age": 31}))
	if first.Transaction == nil || first.Transaction.CommitVersion == 0 || len(first.Rows) != 1 {
		t.Fatalf("the insert is %+v", first)
	}
	second := mustRun(t, client, db, query.Update("users", map[string]any{"age": 32}, query.Field("name").Eq("Ada")))
	if second.Transaction == nil || second.Transaction.CommitVersion <= first.Transaction.CommitVersion {
		t.Fatalf("the update is %+v", second)
	}
	return historyFixture{client: client, db: db,
		first: first.Transaction.CommitVersion, second: second.Transaction.CommitVersion}
}

func TestHistoryAsOfVersion(t *testing.T) {
	fixture := newHistoryFixture(t)
	rows := mustRun(t, fixture.client, fixture.db, query.From("users").AsOf(query.AtVersion(fixture.first))).Rows
	if len(rows) != 1 || rows[0].Fields["name"] != "Ada" || rows[0].Fields["age"] != int64(31) {
		t.Fatalf("the first-version read is %+v", rows)
	}
}

func TestHistoryAsOfTime(t *testing.T) {
	fixture := newHistoryFixture(t)
	history := mustRun(t, fixture.client, fixture.db, query.From("users").History())
	if len(history.Rows) != 2 {
		t.Fatalf("the history is %+v", history.Rows)
	}
	first, firstOK := history.Rows[0].Fields["_ts"].(int64)
	second, secondOK := history.Rows[1].Fields["_ts"].(int64)
	if !firstOK || !secondOK || first <= 0 || second < first {
		t.Fatalf("history timestamps are %v, %v", history.Rows[0].Fields["_ts"], history.Rows[1].Fields["_ts"])
	}
	wantFirstAge := int64(31)
	if second == first {
		wantFirstAge = 32
	}
	atFirst := mustRun(t, fixture.client, fixture.db,
		query.From("users").AsOf(query.AtTime(time.UnixMilli(first)))).Rows
	if len(atFirst) != 1 || atFirst[0].Fields["name"] != "Ada" || atFirst[0].Fields["age"] != wantFirstAge {
		t.Errorf("as-of first history timestamp returns %+v, want age %d", atFirst, wantFirstAge)
	}
	atSecond := mustRun(t, fixture.client, fixture.db,
		query.From("users").AsOf(query.AtTime(time.UnixMilli(second)))).Rows
	if len(atSecond) != 1 || atSecond[0].Fields["name"] != "Ada" || atSecond[0].Fields["age"] != int64(32) {
		t.Errorf("as-of second history timestamp returns %+v", atSecond)
	}
}

func TestHistoryRowVersions(t *testing.T) {
	fixture := newHistoryFixture(t)
	current := mustRun(t, fixture.client, fixture.db, query.From("users").WithVersion())
	if len(current.Rows) != 1 || current.Rows[0].Fields["name"] != "Ada" || current.Rows[0].Fields["age"] != int64(32) ||
		len(current.Versions) != 1 || current.Versions[0] != fixture.second {
		t.Fatalf("the current row version is %+v", current)
	}
	history := mustRun(t, fixture.client, fixture.db, query.From("users").History())
	if len(history.Rows) != 2 {
		t.Fatalf("the history is %+v", history.Rows)
	}
	for i, want := range []struct {
		version uint64
		age     int64
	}{{fixture.first, 31}, {fixture.second, 32}} {
		row := history.Rows[i]
		if row.Fields["name"] != "Ada" || row.Fields["_version"] != int64(want.version) || row.Fields["age"] != want.age || row.Fields["_ts"] == nil {
			t.Errorf("history row %d is %+v; want version %d and age %d", i, row, want.version, want.age)
		}
	}
}

func TestRetentionSetAndRead(t *testing.T) {
	client := openAdmin(t)
	db := newDatabase(t, client, "users")
	mustRun(t, client, db, ddl.SetRetention("users", ddl.Keep(ddl.MaxVersions(5), ddl.MinVersions(1))).Confirm())
	got := fetch[receipt.Table](t, client, db, ddl.DescribeTable("users"))
	if got.Retention == nil || got.Retention.MaxCount == nil || *got.Retention.MaxCount != 5 || got.Retention.MinCount == nil || *got.Retention.MinCount != 1 {
		t.Fatalf("retention is %+v", got.Retention)
	}
}

func TestConfirmedHistoryPurge(t *testing.T) {
	client := openAdmin(t)
	db := newDatabase(t, client, "users")
	mustRun(t, client, db, ddl.SetRetention("users", ddl.KeepAll()).Confirm())
	name := query.Field("name")
	mustRun(t, client, db, query.Insert("users", map[string]any{"name": "Ada", "age": 1}))
	mustRun(t, client, db, query.Update("users", map[string]any{"age": 2}, name.Eq("Ada")))
	mustRun(t, client, db, query.Update("users", map[string]any{"age": 3}, name.Eq("Ada")))
	if history := mustRun(t, client, db, query.From("users").History()); len(history.Rows) != 3 {
		t.Fatalf("before purge history has %d rows", len(history.Rows))
	}
	// The server purges what is older than now, to the millisecond: a purge in
	// the millisecond of the last write finds nothing yet.
	purged, err := shamir.Wait(patient(t), func(context.Context) (receipt.Change, bool, error) {
		change := fetch[receipt.Change](t, client, db, ddl.PurgeAllHistory("users").Confirm())
		return change, change.Purged != nil && *change.Purged > 0, nil
	}, often)
	if err != nil {
		t.Fatalf("purge receipt is %+v, %v", purged, err)
	}
	if history := mustRun(t, client, db, query.From("users").History()); len(history.Rows) == 0 || len(history.Rows) >= 3 {
		t.Errorf("after purge history is %+v", history.Rows)
	}
	if live := mustRun(t, client, db, query.From("users")); len(live.Rows) != 1 || live.Rows[0].Fields["age"] != int64(3) {
		t.Errorf("the current row after purge is %+v", live.Rows)
	}
}

func TestTableBuffersRoundTrip(t *testing.T) {
	client := openAdmin(t)
	db := newDatabase(t, client, "users")
	mustRun(t, client, db, ddl.SetBufferConfig("users", ddl.MaxBytes(8192), ddl.MaxEntries(23), ddl.TTL(3*time.Second)))
	buffer := fetch[receipt.Buffer](t, client, db, ddl.GetBufferConfig("users"))
	if buffer.Repo != "main" || buffer.Config == nil || buffer.Config.MaxBytes != 8192 || buffer.Config.MaxEntries != 23 || buffer.Config.TTL == nil || *buffer.Config.TTL != 3*time.Second {
		t.Fatalf("buffer is %+v", buffer)
	}
}

func TestStatusRequest(t *testing.T) {
	client := openAdmin(t)
	db := newDatabase(t, client, "users")
	statusReply, err := client.Do(patient(t), admin.StatusRequest())
	if err != nil {
		t.Fatal(err)
	}
	status, err := shamir.Decode[receipt.Status](statusReply)
	if err != nil {
		t.Fatal(err)
	}
	if status.Status.ServerVersion == "" || status.Status.StampOutcome == "" {
		t.Fatalf("status is %+v", status.Status)
	}
	found := false
	for _, repo := range status.Status.Repositories {
		if repo.Database == db && repo.Repo == "main" {
			found = true
			break
		}
	}
	if !found {
		t.Errorf("status does not list %s/main: %+v", db, status.Status.Repositories)
	}
}

func TestShapeStats(t *testing.T) {
	client := openAdmin(t)
	db := newDatabase(t, client, "users")
	field := query.Field("name")
	mustRun(t, client, db, query.Insert("users", map[string]any{"name": "Ada"}))
	mustRun(t, client, db, query.From("users").Where(field.Eq("Ada")))
	shapes := fetch[receipt.Shapes](t, client, db, admin.ListShapeStats("main"))
	if len(shapes.Page.Rows) == 0 {
		t.Fatalf("shape stats are %+v", shapes.Page)
	}
	var executions uint64
	for _, shape := range shapes.Page.Rows {
		executions += shape.Executions
		if len(shape.Shape) != 32 {
			t.Errorf("shape key has %d hex characters", len(shape.Shape))
		}
	}
	if shapes.Page.Tracked == 0 || executions < 1 {
		t.Fatalf("shape stats do not contain the table read: %+v", shapes.Page)
	}
	mustRun(t, client, db, admin.ResetShapeStats("main"))
	cleared := fetch[receipt.Shapes](t, client, db, admin.ListShapeStats("main"))
	if len(cleared.Page.Rows) != 0 || cleared.Page.Tracked != 0 || cleared.Page.Truncated ||
		cleared.Page.Other.Executions != 0 || cleared.Page.Other.Errors != 0 || cleared.Page.Other.Total != 0 {
		t.Errorf("shape stats after reset are %+v", cleared.Page)
	}
}

// Log file reads use a separate server whose configured file stays under its private temp root.
func TestLogFromFile(t *testing.T) {
	config := livetest.Standard
	base := config.Text
	logFile := func(dir string) string {
		return filepath.ToSlash(filepath.Join(filepath.FromSlash(dir), "server.log"))
	}
	config.LogFile = logFile
	config.Text = func(dir, local string) string {
		return strings.Replace(base(dir, local), "    level: info", "    level: info\n    file: "+logFile(dir), 1)
	}
	own := livetest.Own(t, config)
	client := openOwn(t, own, "tls")
	db := newDatabase(t, client, "users")
	_, err := client.Run(patient(t), db, query.From("missing_log_table"))
	wantRefusal(t, "a read that writes the file log", err, shamir.ErrUnknownTable, shamir.NotApplied)
	if err := client.Close(patient(t)); err != nil {
		t.Fatal(err)
	}
	if err := own.Interrupt(); err != nil {
		t.Fatal(err)
	}
	if err := own.WaitExit(); err != nil {
		t.Fatal(err)
	}
	if err := own.Run(); err != nil {
		t.Fatal(err)
	}
	reader := openOwn(t, own, "tls")
	page := fetch[receipt.Log](t, reader, db,
		admin.ReadLog().Source(admin.LogFile).MinLevel(admin.LogWarn).Containing("unknown_table"))
	if len(page.Lines) == 0 || page.RingID != nil || page.FileChange != "" || page.Lines[0].Offset == nil || !strings.Contains(page.Lines[0].Message, "unknown_table") {
		t.Fatalf("the file log is %+v", page)
	}
}
