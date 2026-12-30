// Package migrate brings a database to the state that a program needs: it applies the
// migrations of package migration that the database does not have.
//
//	var schema = migrate.NewSet(
//		migration.New("users", 1, "the accounts", ddl.CreateTable("users")),
//		migration.New("orders", 2, "", ddl.CreateTable("orders")),
//	)
//
//	_, err := schema.Up(ctx, client, "shop")
//
// Up belongs into the start of a program, in every copy of it. It waits for other programs that
// do the same, takes up what was interrupted, and finds out what has become of a migration
// whose answer was lost. Status and Plan tell what it would do.
package migrate

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"

	shamir "github.com/shamir-db/shamir-db-go"
	"github.com/shamir-db/shamir-db-go/internal/named/form"
	"github.com/shamir-db/shamir-db-go/migration"
	"github.com/shamir-db/shamir-db-go/query"
	"github.com/shamir-db/shamir-db-go/receipt"
	"github.com/shamir-db/shamir-db-go/value"
)

// What stands between a Set and a database, for errors.Is. All errors of a Set are a
// *shamir.Error.
const (
	// ErrChanged: the database has another migration of this number, or has applied this one
	// with another content. A migration that was applied stays as it was: put it back, and
	// write the correction as a further one.
	ErrChanged shamir.Code = "schema_migration_checksum_mismatch"
	// ErrGap: numbers are missing between the last migration of the database and the first
	// one of the Set.
	ErrGap shamir.Code = "schema_migration_gap"
	// ErrAhead: the database has more migrations than the Set, so this program is older than
	// the last one that was started. Whether it can work all the same only its author knows.
	ErrAhead shamir.Code = "schema_migration_ahead"
	// ErrReadReplica: the server is a read replica, which gets the tables of its leader with
	// everything else and has no journal of migrations to show. No method works there: a
	// program that may be connected to one lets the leader do this, and goes on with this error.
	ErrReadReplica shamir.Code = "schema_migration_follower_read_only"
	// ErrInProgress: another program applies a migration now. Set.Up waits for it.
	ErrInProgress shamir.Code = "schema_migration_in_progress"
	// ErrInDoubt: a migration has stopped half way, and the database takes no writes. Set.Up
	// takes it up again; when this is its error, it could not, and somebody has to look.
	ErrInDoubt shamir.Code = "schema_migration_in_doubt"
)

// Set are all migrations of a program in their order. It does not change, so it may be a
// variable of the program, and several goroutines may use it. NewSet makes one: the zero value
// is a mistake, so that a Set nobody has filled does not pass for a database that is up to date.
type Set struct {
	held form.Hidden[[]migration.Migration]
	sums []migration.Checksum
	err  error
}

// NewSet takes the migrations of a program, whose numbers have no gaps. The first is number 1.
// Only when every database of the program has the older ones may they be left out: then it is
// the first that is still there.
//
// NewSet() without any is a Set on purpose, for a program that has none yet.
//
// A migration that another client of ShamirDB has applied has another checksum here when that
// client has left out the tokenizer of a full-text index, the metric of a vector index or the
// language of a source, which this module always writes. Such a database is ErrChanged for ever:
// leave this migration and those before it out of the Set.
//
// A mistake comes back from every method; Check finds it in a test of the program.
func NewSet(migrations ...migration.Migration) Set {
	s := Set{held: form.Hide(slices.Clone(migrations)), sums: make([]migration.Checksum, len(migrations))}
	ids := map[string]bool{}
	for i, m := range migrations {
		sum, err := m.Checksum()
		id, ordinal := m.ID(), m.Ordinal()
		reason := ""
		var mistake *query.Error
		switch {
		case errors.As(err, &mistake):
			if place := form.Item("migration", i); mistake.Place != "" {
				s.err = &query.Error{Place: place + ": " + mistake.Place, Reason: mistake.Reason}
			} else {
				s.err = &query.Error{Place: place, Reason: mistake.Reason}
			}
			return s
		case i > 0 && ordinal != migrations[i-1].Ordinal()+1:
			reason = fmt.Sprintf("it is number %d and stands behind number %d: the numbers have no gaps", ordinal, migrations[i-1].Ordinal())
		case ids[id]:
			reason = "another one has the same id"
		}
		if reason != "" {
			s.err = &query.Error{Place: form.Item("migration", i), Reason: reason}
			return s
		}
		ids[id], s.sums[i] = true, sum
	}
	return s
}

// Check gives the first mistake in the migrations, a *query.Error, without a server. What only
// a database can tell, for example whether a table is there, is for Plan.
func (s Set) Check() error {
	if s.held.IsEmpty() {
		return &query.Error{Reason: "nobody has made this Set: NewSet does, also one without migrations"}
	}
	return s.err
}

// Format shows how many migrations there are, and none of their values.
func (s Set) Format(state fmt.State, _ rune) {
	form.Show(state, "migrate.Set", fmt.Sprintf("%d migrations", len(s.migrations())))
}

func (s Set) migrations() []migration.Migration { return s.held.Get() }

// after are the migrations behind this number, in their order.
func (s Set) after(ordinal uint64) []migration.Migration {
	all := s.migrations()
	for i, m := range all {
		if m.Ordinal() > ordinal {
			return all[i:]
		}
	}
	return nil
}

// number gives the migration of this number, if the Set has it.
func (s Set) number(ordinal uint64) (migration.Migration, bool) {
	for _, m := range s.migrations() {
		if m.Ordinal() == ordinal {
			return m, true
		}
	}
	return migration.Migration{}, false
}

// State is what a database has of a Set.
type State struct {
	// Database is the identity of the database, which stays when it is renamed.
	Database value.RecordID
	// Applied are the migrations that the database has, in their order.
	Applied []receipt.AppliedMigration
	// Pending are those of the Set that it does not have.
	Pending []migration.Migration
	// AtWork is a migration that has begun and not ended, nil for none.
	AtWork *receipt.MigrationAtWork
	// Running: a program applies a migration now. When something is AtWork and nothing is
	// running, a server was stopped in the middle, or a step has failed in a way that leaves
	// open what it has done: then the database takes no writes until Set.Up has ended it.
	Running bool
}

// Status compares a database with the Set and changes nothing. When they do not fit together,
// the error is ErrChanged, ErrGap or ErrAhead, and State is there all the same. The user needs
// the right to read the database.
func (s Set) Status(ctx context.Context, client *shamir.Client, db string) (*State, error) {
	if err := s.Check(); err != nil {
		return nil, invalid(err)
	}
	j, err := readJournal(ctx, client, db)
	if err != nil {
		return nil, err
	}
	return j.state(s), s.fits(j)
}

// Plan tells what the next migration of the Set would do, and does none of it. It is nil when
// the database has all of them. The server refuses here what it would refuse in Up too, as far
// as it can tell that before the steps run. The user needs the right to manage the database.
//
// One thing stays: the names of the fields in the steps are registered in their repositories,
// as with every request that writes to a field. That changes no record and no table.
func (s Set) Plan(ctx context.Context, client *shamir.Client, db string) (*receipt.MigrationPlan, error) {
	if err := s.Check(); err != nil {
		return nil, invalid(err)
	}
	j, err := readJournal(ctx, client, db)
	if err != nil {
		return nil, err
	}
	if err := s.fits(j); err != nil {
		return nil, err
	}
	if j.Error != "" {
		return nil, &shamir.Error{Code: shamir.Code(j.Error), Message: "a migration of the database has not ended, so nothing can be planned: Set.Up waits for it, " +
			"or ends it when its server was stopped", Outcome: shamir.NotApplied}
	}
	pending := s.after(j.LastAppliedOrdinal)
	if len(pending) == 0 {
		return nil, nil
	}
	plan, err := shamir.Fetch[receipt.MigrationPlan](ctx, client, db, migration.Plan(j.database, j.head(j.LastAppliedOrdinal), pending...))
	if err != nil {
		return nil, placed(pending[0], err)
	}
	return &plan, nil
}

// journal is what the server says about the migrations of a database.
type journal struct {
	receipt.MigrationStatus
	database value.RecordID
}

// readJournal asks a database that is only known by its name.
func readJournal(ctx context.Context, client *shamir.Client, db string) (*journal, error) {
	// With the identity of another database the server tells the right one, and nothing else.
	first, err := askJournal(ctx, client, db, value.RecordID{})
	if err != nil || first.Error != identityMismatch {
		return first, err
	}
	return askJournal(ctx, client, db, first.database)
}

// protocolVersion is that of the requests of package migration.
const protocolVersion = 1

const (
	identityMismatch    = "schema_migration_identity_mismatch"
	predecessorMismatch = "schema_migration_predecessor_mismatch"
	postconditionFailed = "schema_migration_postcondition_failed"

	checksumValid = "valid"
	statusApplied = "applied"
)

func askJournal(ctx context.Context, client *shamir.Client, db string, database value.RecordID) (*journal, error) {
	status, err := shamir.Fetch[receipt.MigrationStatus](ctx, client, db, migration.Status(database))
	if err != nil {
		return nil, err
	}
	id, err := value.ParseRecordID(status.Target.Database)
	if err != nil || status.ProtocolVersion != protocolVersion {
		return nil, contradiction("the server speaks another version of the requests about migrations")
	}
	return &journal{MigrationStatus: status, database: id}, nil
}

func (j *journal) state(s Set) *State {
	return &State{
		Database: j.database, Applied: j.Applied, Pending: s.after(j.LastAppliedOrdinal),
		AtWork: j.InFlight, Running: j.Error == string(ErrInProgress),
	}
}

// head is the head of the database when it had only this many migrations.
func (j *journal) head(ordinal uint64) migration.Head {
	if ordinal == 0 {
		return migration.NoneApplied()
	}
	last := j.Applied[ordinal-1]
	return migration.LastApplied(last.ID, last.Ordinal, migration.Checksum(last.Checksum))
}

// fits compares the migrations of a database with those of the Set. First the answer itself has
// to be whole, because everything else is counted by it.
func (s Set) fits(j *journal) error {
	if j.Error == identityMismatch {
		return &shamir.Error{Code: identityMismatch, Message: "the database was replaced by another one of the same name", Outcome: shamir.NotApplied}
	}
	for i, applied := range j.Applied {
		if applied.Ordinal != uint64(i)+1 || len(applied.Checksum) != len(migration.Checksum{}) {
			return contradiction("the journal of the database lacks the migration number %d", i+1)
		}
	}
	if j.LastAppliedOrdinal != uint64(len(j.Applied)) {
		return contradiction("the journal of the database has %d migrations, and its last one is number %d", len(j.Applied), j.LastAppliedOrdinal)
	}
	if len(j.Applied) > 0 {
		last := j.Applied[len(j.Applied)-1]
		if last.ID != j.LastAppliedID || !bytes.Equal(last.Checksum, j.LastAppliedChecksum) || j.FenceGeneration == 0 {
			return contradiction("the journal of the database contradicts itself about its last migration")
		}
		if j.ChecksumValidation != checksumValid {
			return &shamir.Error{Code: ErrChanged, Outcome: shamir.NotApplied, Message: fmt.Sprintf("the server cannot verify what it has kept of its last migration %q (%s): "+
				"its log has the reason", last.ID, j.ChecksumValidation)}
		}
	}
	all := s.migrations()
	for i, m := range all {
		if m.Ordinal() > j.LastAppliedOrdinal {
			break
		}
		switch applied := j.Applied[m.Ordinal()-1]; {
		case applied.ID != m.ID():
			return placed(m, &shamir.Error{Code: ErrChanged, Outcome: shamir.NotApplied,
				Message: fmt.Sprintf("the database has another migration number %d: %q", m.Ordinal(), applied.ID)})
		case !bytes.Equal(applied.Checksum, s.sums[i][:]):
			return placed(m, &shamir.Error{Code: ErrChanged, Outcome: shamir.NotApplied,
				Message: "the database has applied this migration with another content: put it back as it was, and write a further one"})
		}
	}
	has := j.LastAppliedOrdinal
	switch {
	case len(all) == 0 && has > 0, len(all) > 0 && all[len(all)-1].Ordinal() < has:
		return &shamir.Error{Code: ErrAhead, Outcome: shamir.NotApplied, Message: fmt.Sprintf("the database has %d migrations, more than this program knows: "+
			"a newer version of it was started before", has)}
	case len(all) > 0 && all[0].Ordinal() > has+1:
		return &shamir.Error{Code: ErrGap, Outcome: shamir.NotApplied, Message: fmt.Sprintf("the database has the migrations up to number %d, and the first one here is number %d: "+
			"those between are missing", has, all[0].Ordinal())}
	}
	return nil
}

// contradiction is an answer of the server that cannot be.
func contradiction(format string, args ...any) error {
	return &shamir.Error{Code: shamir.ErrProtocol, Message: fmt.Sprintf(format, args...), Outcome: shamir.NotApplied}
}

// invalid is the error of a Set that nobody can use.
func invalid(err error) error {
	failure := &shamir.Error{Code: shamir.ErrInvalid, Message: err.Error(), Outcome: shamir.NotApplied, Err: err}
	var mistake *query.Error
	if errors.As(err, &mistake) {
		failure.Place, failure.Message = mistake.Place, mistake.Reason
	}
	return failure
}

// placed says of which migration an error is.
func placed(m migration.Migration, err error) error {
	var failure *shamir.Error
	if errors.As(err, &failure) {
		place := form.Quote("migration", m.ID())
		if failure.Code == shamir.ErrInvalid && failure.Place != "" {
			// It leads to the step.
			place += ": " + failure.Place
		}
		failure.Place = place
	}
	return err
}
