package live_test

import (
	"context"
	"errors"
	"path/filepath"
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
