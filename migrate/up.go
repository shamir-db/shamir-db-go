package migrate

import (
	"bytes"
	"context"
	"errors"

	shamir "github.com/shamir-db/shamir-db-go"
	"github.com/shamir-db/shamir-db-go/migration"
	"github.com/shamir-db/shamir-db-go/receipt"
	"github.com/shamir-db/shamir-db-go/value"
)

// Up applies every migration of the Set that the database does not have, one after another. It
// is made for the start of a program, every time and in every copy of it:
//
//	var schema = migrate.NewSet(users, orders, invoices)
//
//	applied, err := schema.Up(ctx, client, "shop")
//
// A database that has all of them is left alone. When several programs start at once, one of
// them applies a migration and the others wait for it. A migration that was interrupted,
// because its server was stopped, is taken up again and does only what is left. When an answer
// is lost, Up asks the database what has become of the migration and goes on from there. A
// backup that is running has to end first. Only ctx bounds how long all of this takes.
//
// applied are the migrations that the database did not have when the call began, by whomever
// they were applied since; with an error too. An error names its migration in Error.Place.
//
// The database and its repositories are there already. When it does not fit the Set, the error
// is ErrChanged, ErrGap or ErrAhead, and nothing more is applied: also when it has become so
// meanwhile, because a newer version of the program was faster. When a step is refused, because a
// unique index finds two equal values for example, the error has the code of the refusal, and
// the steps before it stay in effect: correct the migration and leave these steps as they are,
// for the server does not run them again. ErrInDoubt is an error only when the database could
// not be brought out of this state. An interrupted migration that has another content here is
// ErrChanged with OutcomeUnknown: only a program with the original content can end it.
//
// On a read replica the error is ErrReadReplica at every start.
//
// An option changes how often the client asks while it waits. The user needs the rights to
// manage the database and to do each of the steps.
func (s Set) Up(ctx context.Context, client *shamir.Client, db string, options ...shamir.WaitOption) (applied []receipt.AppliedMigration, err error) {
	if err := s.Check(); err != nil {
		return nil, invalid(err)
	}
	r := &run{set: s, client: client, db: db, options: options}
	err = r.up(ctx)
	if r.last == nil {
		return nil, err
	}
	return r.last.Applied[min(r.began, len(r.last.Applied)):], err
}

// run is one call of Up.
type run struct {
	set     Set
	client  *shamir.Client
	db      string
	options []shamir.WaitOption
	// database is the identity that the first answer has named.
	database value.RecordID
	// last is the last answer about the journal, and began is how many migrations the first
	// one had.
	last  *journal
	began int
}

// maxTries is how often a migration is sent whose run ends without an answer or half way.
const maxTries = 3

// attempt is a migration as it is applied next.
type attempt struct {
	migration migration.Migration
	head      migration.Head
	fence     uint64
}

func (r *run) up(ctx context.Context) error {
	misfit, err := r.look(ctx, false)
	if err == nil {
		err = misfit
	}
	if err != nil {
		return err
	}
	for tries := 0; ; {
		before := r.last
		next, err := r.next()
		if err != nil || next == nil {
			return err
		}
		failure := r.apply(ctx, next)
		if failure != nil && (ctx.Err() != nil || isOwnMistake(failure)) {
			return placed(next.migration, failure)
		}
		misfit, err := r.look(ctx, failure != nil)
		if misfit == nil && err == nil && failure == nil && !r.hasMoved(before) {
			// The server may need a moment to let the database go.
			misfit, err = r.look(ctx, true)
		}
		switch {
		case misfit != nil:
			// What the database has by now counts more than what was wrong before.
			return misfit
		case err != nil && failure != nil && ctx.Err() == nil:
			// Nobody could be asked, so the failure is all that is known.
			return placed(next.migration, failure)
		case err != nil:
			return placed(next.migration, err)
		case r.hasMoved(before):
			tries = 0
			continue
		case failure == nil:
			failure = &shamir.Error{Code: ErrInDoubt}
		}
		again, counts := r.another(failure, before)
		if counts {
			tries++
		}
		if !again || tries == maxTries {
			return placed(next.migration, r.judged(failure, before))
		}
	}
}

// look asks for the journal and waits while another program is at work. later leaves the pause
// between two questions before the first one too. misfit says that the database does not fit the
// Set, err that nobody could be asked or that ctx has ended.
func (r *run) look(ctx context.Context, later bool) (misfit, err error) {
	j, err := shamir.Wait(ctx, func(ctx context.Context) (*journal, bool, error) {
		if later {
			later = false
			return r.last, false, nil
		}
		var j *journal
		var err error
		if r.last == nil {
			j, err = readJournal(ctx, r.client, r.db)
		} else {
			j, err = askJournal(ctx, r.client, r.db, r.database)
		}
		if err != nil {
			return nil, false, err
		}
		if r.last == nil {
			r.database, r.began = j.database, len(j.Applied)
		}
		r.last = j
		return j, j.Error != string(ErrInProgress), nil
	}, r.options...)
	if err != nil {
		return nil, err
	}
	return r.set.fits(j), nil
}

// next is what has to be applied now, or nil when the database has everything.
func (r *run) next() (*attempt, error) {
	j := r.last
	work, has := j.InFlight, j.LastAppliedOrdinal
	pending := r.set.after(has)
	switch {
	case j.isHeld():
		// It is in effect, and only its end is missing: the same migration once more gives
		// that, before any other one.
		m, known := r.set.number(work.Ordinal)
		if !known || work.Ordinal != has {
			return nil, r.inDoubt(work)
		}
		return &attempt{migration: m, head: j.head(has - 1), fence: work.FenceGeneration}, nil
	case work != nil:
		if len(pending) == 0 || work.Ordinal != has+1 || pending[0].ID() != work.ID {
			return nil, r.inDoubt(work)
		}
		return &attempt{migration: pending[0], head: j.head(has), fence: work.FenceGeneration}, nil
	case j.Error != "":
		return nil, &shamir.Error{Code: shamir.Code(j.Error), Outcome: shamir.OutcomeUnknown, Message: "the server does not know how the last run of a migration has ended: " +
			"it has to be started again, which tells it"}
	case len(pending) == 0:
		return nil, nil
	}
	return &attempt{migration: pending[0], head: j.head(has), fence: j.FenceGeneration}, nil
}

// inDoubt is the error of an interrupted migration that this program cannot take up.
func (r *run) inDoubt(work *receipt.MigrationAtWork) error {
	return &shamir.Error{Code: ErrInDoubt, Outcome: shamir.OutcomeUnknown, Message: "the migration \"" + work.ID + "\" of the database was interrupted, and only a program " +
		"that has it can end it: start that version first"}
}

// apply sends one migration once.
func (r *run) apply(ctx context.Context, a *attempt) *shamir.Error {
	result, err := shamir.Fetch[receipt.MigrationResult](ctx, r.client, r.db, migration.Apply(r.database, a.head, a.fence, a.migration))
	var failure *shamir.Error
	switch {
	case errors.As(err, &failure):
		return failure
	case err != nil:
		return &shamir.Error{Code: shamir.ErrProtocol, Message: err.Error(), Outcome: shamir.OutcomeUnknown, Err: err}
	}
	sum, _ := a.migration.Checksum()
	if result.ID != a.migration.ID() || result.Ordinal != a.migration.Ordinal() || !bytes.Equal(result.Checksum, sum[:]) || result.Status != statusApplied || result.Error != "" {
		return &shamir.Error{Code: shamir.ErrProtocol, Message: "the server has answered with another migration than the one that was sent", Outcome: shamir.OutcomeUnknown}
	}
	return nil
}

// isOwnMistake reports an error that is not of the server and that another try does not heal.
// ErrCanceled is none while the context of Up lives: the client has waited for a connection for
// as long as one request may take.
func isOwnMistake(failure *shamir.Error) bool {
	return failure.Fault == nil && failure.Outcome == shamir.NotApplied && !failure.Retryable && failure.Code != shamir.ErrCanceled
}

// hasMoved reports whether the database is further than before.
func (r *run) hasMoved(before *journal) bool {
	return r.last.LastAppliedOrdinal > before.LastAppliedOrdinal || before.isHeld() && !r.last.isHeld()
}

// hasRun reports whether a run of any program has begun since: each has a number of its own.
func (r *run) hasRun(before *journal) bool { return r.last.FenceGeneration != before.FenceGeneration }

// isHeld reports that the last migration is in effect, and that its run has not let go of the
// database.
func (j *journal) isHeld() bool { return j.InFlight != nil && j.InFlight.Status == statusApplied }

// another says whether the migration is sent once more after a failure, and whether that
// counts: where others are at work only ctx ends the tries. look has left a pause between.
func (r *run) another(failure *shamir.Error, before *journal) (again, counts bool) {
	switch failure.Code {
	case ErrInProgress:
		return true, false
	case shamir.ErrTransactionConflict, shamir.ErrServerBusy:
		// A backup is running, or too many requests. After a run it is the answer of a step.
		return true, r.hasRun(before)
	case predecessorMismatch, ErrGap:
		// Another program was faster.
		return true, !r.hasRun(before)
	case postconditionFailed, ErrChanged:
		// The same migration gets the same answer.
		return false, false
	}
	// The answer is lost, or the run has stopped half way: the same once more goes on with it.
	return failure.Fault == nil || r.last.InFlight != nil, true
}

// judged says of a migration that was not applied what the journal tells about it.
func (r *run) judged(failure *shamir.Error, before *journal) *shamir.Error {
	switch {
	case r.last.isHeld():
		failure.Outcome = shamir.Applied
		failure.Message = "the migration is in effect, but the server does not let go of the database, which takes no writes: it has to be started again"
	case r.last.InFlight != nil && failure.Code == ErrChanged:
		failure.Outcome = shamir.OutcomeUnknown
		failure.Message = "the migration was interrupted, and what has begun has another content than this one: only a program with the original content can end it, " +
			"so start that version first; the database takes no writes until then"
	case r.last.InFlight != nil, r.last.Error != "":
		failure.Outcome = shamir.OutcomeUnknown
		failure.Message += "; the migration has stopped half way, and the database takes no writes until it is ended: the log of the server says why it cannot go on"
	case failure.Fault == nil:
		failure.Outcome = shamir.OutcomeUnknown
		failure.Message += "; the database does not have the migration"
	case !r.hasRun(before):
		// A run writes to the journal before its first step.
		failure.Outcome = shamir.NotApplied
	default:
		failure.Outcome = shamir.OutcomeUnknown
		failure.Message += "; the steps before the refused one are in effect: correct the migration and leave these steps as they are"
	}
	return failure
}
