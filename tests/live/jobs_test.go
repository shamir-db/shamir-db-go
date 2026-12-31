package live_test

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	shamir "github.com/shamir-db/shamir-db-go"
	"github.com/shamir-db/shamir-db-go/admin"
	"github.com/shamir-db/shamir-db-go/ddl"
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
	done, err := shamir.Transact(patient(t), client, db, func(ctx context.Context, tx *shamir.Tx) error {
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
	client := openAdmin(t)
	db := newDatabase(t, client)
	refuse := func() {
		t.Helper()
		_, err := client.Run(patient(t), db, query.From("nowhere"))
		wantRefusal(t, "a read of no table", err, shamir.ErrUnknownTable, shamir.NotApplied)
	}
	lines := admin.ReadLog().MinLevel(admin.LogWarn).Containing("request refused").Since(time.Now())
	refuse()
	refuse()
	newest := fetch[receipt.Log](t, client, db, lines.Limit(1))
	if len(newest.Lines) != 1 || !newest.Truncated || newest.RingID == nil || newest.Continuation == "" || newest.Restarted || newest.Lost != 0 {
		t.Fatalf("the newest line is %+v", newest)
	}
	last := newest.Lines[0]
	if last.Level != "warn" || last.Seq == nil || last.Time == nil || last.Offset != nil || last.Truncated ||
		!strings.HasPrefix(last.Target, "shamir_server") || !strings.Contains(last.Message, "unknown_table") {
		t.Fatalf("the newest line is %+v", last)
	}

	refuse()
	refuse()
	next := fetch[receipt.Log](t, client, db, lines.After(newest.Continuation))
	if len(next.Lines) != 2 || next.Truncated || *next.RingID != *newest.RingID ||
		*next.Lines[0].Seq <= *last.Seq || *next.Lines[1].Seq <= *next.Lines[0].Seq {
		t.Errorf("the lines after it are %+v", next)
	}
	var numbers []uint64
	for page, err := range client.FollowLog(db, lines, often).Pages(patient(t)) {
		if err != nil {
			t.Fatal(err)
		}
		for _, line := range page.Lines {
			numbers = append(numbers, *line.Seq)
		}
		if len(numbers) == 4 {
			refuse()
		}
		if len(numbers) > 4 {
			break
		}
	}
	if len(numbers) != 5 || !slices.IsSorted(numbers) || numbers[1] != *last.Seq {
		t.Errorf("the lines that were followed are %d, with %d among them", numbers, *last.Seq)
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
	if read.User != superuser || read.Event != "read_audit" || read.Result != "ok" || read.Transport == "" || read.Time == 0 || len(read.Session) != 8 ||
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
