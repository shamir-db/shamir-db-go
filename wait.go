package shamir

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/shamir-db/shamir-db-go/admin"
	"github.com/shamir-db/shamir-db-go/ddl"
	"github.com/shamir-db/shamir-db-go/internal/ids/naming"
	"github.com/shamir-db/shamir-db-go/internal/named/form"
	"github.com/shamir-db/shamir-db-go/internal/transport/link"
	"github.com/shamir-db/shamir-db-go/receipt"
	"github.com/shamir-db/shamir-db-go/value"
)

// WaitOption changes how something is waited for.
type WaitOption func(*waiting)

type waiting struct {
	every time.Duration
	err   error
}

// waitPause is the pause between two questions where nobody says another one.
const waitPause = time.Second

// WaitEvery is the pause between two questions to the server, a second by default.
func WaitEvery(pause time.Duration) WaitOption {
	return func(w *waiting) {
		if pause <= 0 {
			w.err = invalid("WaitEvery: the pause is not positive", nil)
		}
		w.every = pause
	}
}

// Wait asks for a state until nothing is left to wait for, and gives the last one. The server
// tells nobody when a long job of it has ended, so the client asks again and again; for the
// jobs that it knows there are WaitBackup, WaitExport, WaitIndex, WaitIndexChange, WaitReplica
// and WaitVisible.
//
// ask gives done with the last state, and an error beside it when that is a failure. An error
// without done says that nobody could be asked. After one that is Error.Retryable, such as a
// broken connection, or after a question without an answer in its time, which is
// Limits.Request, it is asked again, and a second one before the next state ends the waiting.
// A question whose time is over before there was a connection does not count. So a server may
// be away for about two minutes, which is how long the client tries to connect.
//
// A question that was cancelled while ctx lives, by a context of ask itself, ends the waiting.
//
// Only ctx bounds the time. When it ends, the error is ErrCanceled with OutcomeUnknown, and
// what was waited for is left alone. Two questions without an answer give ErrCanceled too, and
// ctx.Err tells which it was. The state is the last one that is known, with an error too.
func Wait[T any](ctx context.Context, ask func(ctx context.Context) (state T, done bool, err error), options ...WaitOption) (T, error) {
	w := waiting{every: waitPause}
	for _, option := range options {
		if option != nil {
			option(&w)
		}
	}
	var last T
	if w.err != nil {
		return last, w.err
	}
	// missed is why the last question has no answer, and failed that one has failed since the
	// last state.
	var missed error
	for failed := false; ; {
		state, done, err := ask(ctx)
		isLate := errors.Is(err, ErrCanceled) && !errors.Is(err, context.Canceled)
		switch {
		case done:
			return state, err
		case ctx.Err() != nil:
			return last, givenUp(ctx, missed)
		case err == nil:
			last, missed, failed = state, nil, false
		case isLate && !wasSent(err):
			missed = err
		case failed || !isLate && !isRetryable(err):
			return last, err
		default:
			missed, failed = err, true
		}
		timer := time.NewTimer(w.every)
		select {
		case <-timer.C:
		case <-ctx.Done():
			timer.Stop()
			return last, givenUp(ctx, missed)
		}
	}
}

func isRetryable(err error) bool {
	var failure *Error
	return errors.As(err, &failure) && failure.Retryable
}

// wasSent reports whether a request without an answer has gone to the server, where it keeps its
// place among those of the connection. The Outcome does not tell it for one that only reads.
func wasSent(err error) bool {
	var failure *Error
	var request *link.RequestError
	return errors.As(err, &failure) && failure.Outcome == OutcomeUnknown || errors.As(err, &request) && request.Outcome != link.NotApplied
}

func givenUp(ctx context.Context, missed error) error {
	failure := &Error{Code: ErrCanceled, Message: "the waiting was given up before its end was known", Outcome: OutcomeUnknown, Err: ctx.Err()}
	if missed != nil {
		failure.Message += "; the last question had no answer: " + missed.Error()
	}
	return failure
}

// steady tells what stays from what only passes: between two writes of the server there is a
// moment in which nothing seems to go on.
type steady struct {
	what  string
	since time.Time
}

// settling is how long something has to stay, whatever the pause between two questions is.
const settling = time.Second

// lasts reports whether every look has seen the same for that long, this one included.
func (s *steady) lasts(what string) bool {
	if s.since.IsZero() || s.what != what {
		*s = steady{what, time.Now()}
		return false
	}
	return time.Since(s.since) >= settling
}

// ended is the failure of a job. left is what it has left behind.
func ended(left Outcome, format string, args ...any) *Error {
	return &Error{Code: ErrJobFailed, Message: fmt.Sprintf(format, args...), Outcome: left}
}

// lostTrack is the error of a job that the server does not know.
func lostTrack(format string, args ...any) *Error {
	return &Error{Code: ErrNotFound, Message: fmt.Sprintf(format, args...), Outcome: OutcomeUnknown}
}

// WaitBackup waits for the end of a backup. The id is that of receipt.BackupStarted, and db any
// database that is there, because the question has to stand in one:
//
//	started, err := shamir.Fetch[receipt.BackupStarted](ctx, client, "app", admin.StartBackup("/var/backups"))
//	...
//	backup, err := client.WaitBackup(ctx, "app", started.Payload.ID)
//
// One that has failed or was cancelled is ErrJobFailed, and Backup.LastError says why. The
// server remembers the last backup until it is started again or another one begins: after that
// the error is ErrNotFound.
//
// A program that gives up leaves the backup alone; admin.CancelBackup ends it.
func (c *Client) WaitBackup(ctx context.Context, db, id string, options ...WaitOption) (*receipt.Backup, error) {
	return Wait(ctx, func(ctx context.Context) (*receipt.Backup, bool, error) {
		state, err := Fetch[receipt.BackupState](ctx, c, db, admin.BackupStatus())
		if err != nil {
			return nil, false, err
		}
		backup := &state.Payload
		switch {
		case backup.ID != id:
			return backup, true, lostTrack("the server does not know the backup %q any more: it was started again, or another backup has begun", id)
		case backup.Running:
			return backup, false, nil
		case backup.Stage == "Done":
			return backup, true, nil
		case backup.CancelRequested:
			return backup, true, ended(NotApplied, "the backup was cancelled")
		}
		return backup, true, ended(NotApplied, "the backup has failed in the stage %q", cmp.Or(backup.Progress.FailedStage, backup.Stage))
	}, options...)
}

// WaitExport waits for the end of an export of this session. The id is that of
// receipt.ExportStarted, and db the database of the export. The Artifact of the result is the
// name of the file.
//
// One that has failed or was cancelled is ErrJobFailed, and Export.Failure says why:
// "unsupported_content" is something that the server can not export, see admin.StartExport. The
// server cancels an export whose connection breaks, and shows it to no other session: there the
// error is ErrNotFound.
func (c *Client) WaitExport(ctx context.Context, db, id string, options ...WaitOption) (*receipt.Export, error) {
	return Wait(ctx, func(ctx context.Context) (*receipt.Export, bool, error) {
		export, err := Fetch[receipt.Export](ctx, c, db, admin.ExportStatus())
		switch {
		case errors.Is(err, Code("online_export_not_found")):
			return nil, true, lostTrack("this session has no export of the database %q: %q belongs to another one, or the server was started again", db, id)
		case err != nil:
			return nil, false, err
		case export.ID != id:
			return &export, true, lostTrack("the server does not know the export %q any more: another one has begun in this session", id)
		case export.Phase == "done":
			return &export, true, nil
		case export.Phase == "cancelled":
			return &export, true, ended(NotApplied, "the export was cancelled")
		case export.Phase == "failed":
			return &export, true, ended(NotApplied, "the export has failed: %s", cmp.Or(export.Failure, "the server does not say why"))
		}
		return &export, false, nil
	}, options...)
}

// WaitIndex waits until an index is built whose answer was lost: ddl.CreateIndex answers when
// it is ready, but not over a connection that has broken meanwhile, and the server goes on
// building.
//
//	_, err := client.Run(ctx, "app", ddl.CreateIndex("orders", "by_date", ddl.Sorted(date)))
//	var failure *shamir.Error
//	if errors.As(err, &failure) && failure.Outcome == shamir.OutcomeUnknown {
//		err = client.WaitIndex(ctx, "app", "main", "orders", "by_date")
//	}
//
// The server has no question for this very index. So the client waits until no request of this
// user creates one in the database, and then looks whether the table has it: if not, the error
// is ErrNotFound. A batch with other operations beside ddl.CreateIndex does not say what it
// does, so each one that is at work when this call begins is waited for. An index that another
// user builds is in the table before it is ready, and that nobody can see.
func (c *Client) WaitIndex(ctx context.Context, db, repo, table, index string, options ...WaitOption) error {
	work := watch{client: c, db: db, operations: []string{"admin:create_index"}}
	_, err := Wait(ctx, func(ctx context.Context) (none struct{}, done bool, err error) {
		if isBusy, err := work.goesOn(ctx); err != nil || isBusy {
			return none, false, err
		}
		list, err := Fetch[receipt.Indexes](ctx, c, db, ddl.ListIndexes(table).Repo(repo))
		if err != nil {
			return none, false, err
		}
		if slices.ContainsFunc(list.Indexes, func(known receipt.Index) bool { return known.Name == index }) {
			return none, true, nil
		}
		return none, true, lostTrack("the table %q has no index %q, and no request of this user builds one", table, index)
	}, options...)
	return err
}

// WaitIndexChange waits for the end of a ddl.DropIndex or a ddl.RenameIndex of this user whose
// answer was lost. The id is the one that was given to its step RequestID.
//
// One that has failed is ErrJobFailed with OutcomeUnknown, because both names of an index may
// be left; the code of Error.Fault says why. Without a Fault the server does not know the end:
// it has begun the change, and no request of this user is at work on it any more. Then the
// change was refused, for example because there is no such index, or it has stopped half way
// and is ended by the next start of the server; ddl.ListIndexes shows what the table has. A
// batch with other operations beside the change is waited for when it is at work as this call
// begins.
//
// ErrNotFound says that the server knows no change with this id: it has never begun, or it was
// long ago.
func (c *Client) WaitIndexChange(ctx context.Context, db, repo, table string, id value.RecordID, options ...WaitOption) error {
	work := watch{client: c, db: db, operations: []string{"admin:drop_index", "admin:rename_index"}}
	// idle has the state in which nobody is at work on the change.
	var idle steady
	_, err := Wait(ctx, func(ctx context.Context) (none struct{}, done bool, err error) {
		reply, err := c.Do(ctx, admin.DDLOpStatusRequest(db, repo, table, id))
		if err != nil {
			return none, false, err
		}
		known, err := Decode[receipt.IndexWork](reply)
		if err != nil {
			return none, false, err
		}
		state, fault := "", map[string]any(nil)
		if known.Status != nil {
			state, fault, _, _ = indexState(known.Status.State)
		}
		switch state {
		case "succeeded", "succeeded_via_crash_recovery":
			return none, true, nil
		case "failed":
			code := Code(text(fault["code"]))
			failure := ended(OutcomeUnknown, "the change of the index has failed (%s)", string(code))
			failure.Fault = &Fault{Code: code}
			return none, true, failure
		}
		// It may wait for its turn and not be known yet. And it may end between these two
		// answers: then the state is another one at the next question.
		isBusy, err := work.goesOn(ctx)
		switch {
		case err != nil:
			return none, false, err
		case isBusy:
			idle = steady{}
			return none, false, nil
		case !idle.lasts(state):
			return none, false, nil
		case state == "":
			return none, true, lostTrack("the server knows no change of an index of the table %q with the id %s", table, id)
		}
		return none, true, ended(OutcomeUnknown, "the change of the index has begun, the server knows no end of it, and no request of this user is at work on it any more: "+
			"it was refused, or it has stopped half way, which the next start of the server ends")
	}, options...)
	return err
}

// watch looks for the requests of this user that may be at work on an index of a database.
type watch struct {
	client *Client
	db     string
	// operations are the names that such a request has in the list of activities when it does
	// nothing else.
	operations []string
	// mixed are the requests of several operations that the first look has found and that are
	// still at work, by their numbers; nil before that look. Later ones do not count, or a
	// program with much to write would wait for ever.
	mixed map[uint64]bool
}

// ofSeveral is the name of a batch with different operations in the list of activities
// (shamir-server, repo_admin/execute.rs).
const ofSeveral = "write"

// goesOn reports whether one of them is at work.
func (w *watch) goesOn(ctx context.Context) (bool, error) {
	isBusy, mixed := false, map[uint64]bool{}
	for list := admin.ListActivity(admin.Own, admin.Requests); ; {
		activities, err := Fetch[receipt.Activities](ctx, w.client, w.db, list)
		if err != nil {
			return false, err
		}
		for _, row := range activities.Page.Rows {
			switch {
			case row.Database != w.db:
			case slices.Contains(w.operations, row.Operation):
				isBusy = true
			case row.Operation == ofSeveral && (w.mixed == nil || w.mixed[row.Request]):
				isBusy, mixed[row.Request] = true, true
			}
		}
		if activities.Page.Continuation == "" {
			w.mixed = mixed
			return isBusy, nil
		}
		list = admin.ListActivity(admin.Own, admin.Requests).After(activities.Page.Continuation)
	}
}

// indexState reads the state of a change of an index: a word, or an object of one word with
// what belongs to it.
func indexState(v any) (state string, fault map[string]any, completedAt, completedAtRestart *uint64) {
	switch v := v.(type) {
	case receipt.DdlOperationState:
		return v.State, v.Fault, v.CompletedAt, v.CompletedAtRestart
	case *receipt.DdlOperationState:
		if v != nil {
			return v.State, v.Fault, v.CompletedAt, v.CompletedAtRestart
		}
	case string:
		state = v
	case map[string]any:
		for name, inner := range v {
			state = name
			about, _ := inner.(map[string]any)
			fault, _ = about["fault"].(map[string]any)
			completedAt = optional(about["completed_at"])
			completedAtRestart = optional(about["completed_at_restart"])
		}
	}
	return state, fault, completedAt, completedAtRestart
}

// WaitReplica waits until this server, a replica, has a version of a repository of its leader,
// which Transaction.CommitVersion of a write there has: from then on it can be read here. It is
// also the way to wait until a replica has caught up after ResumeSubscription, or after its
// first copy was loaded, with the version of the leader at that moment.
//
// It is for a superuser. A subscription that is not at work is ErrJobFailed, because nothing
// moves it before somebody has looked: one that is paused, and one that the server has stopped,
// for example because the leader has another table of the same name. ErrResyncRequired says that
// the replica cannot go on and needs a new first copy, which the administrators of the two
// hosts make. ReplicaState has the SubscriptionState, and StatusMessage says more;
// LastTerminalReason may be of a stop long ago.
func (c *Client) WaitReplica(ctx context.Context, db, repo string, version uint64, options ...WaitOption) (*receipt.ReplicaState, error) {
	// The server follows a leader only for what is active. A subscription that is being made is
	// pending for the time of one write, and stays so when that was interrupted.
	const active, pending = "active", "pending_durable"
	var made steady
	return Wait(ctx, func(ctx context.Context) (*receipt.ReplicaState, bool, error) {
		status, err := Fetch[receipt.Replication](ctx, c, db, admin.ReplicationStatus())
		if err != nil {
			return nil, false, err
		}
		var state *receipt.ReplicaState
		var has uint64
		for i := range status.Subscriptions {
			row := &status.Subscriptions[i]
			if row.RowKind != "repository" || row.Database != db || row.Repo != repo {
				continue
			}
			// The version is that of the repository, so it is the same in all of them.
			has = max(has, unsignedOf(row.UpstreamBookmark))
			if state == nil || state.SubscriptionState != active && row.SubscriptionState == active {
				state = row
			}
		}
		switch {
		case state == nil:
			return nil, true, lostTrack("no subscription of this server fills the repository %q of the database %q", repo, db)
		case has >= version:
			return state, true, nil
		case state.SubscriptionState == active:
			made = steady{}
			return state, false, nil
		case state.SubscriptionState == pending && !made.lasts(pending):
			return state, false, nil
		}
		stopped := ended(NotApplied, "the subscription %q is %s, so the replica stays at the version %d of its leader", state.Name, state.SubscriptionState, has)
		if state.SubscriptionState == string(ErrResyncRequired) {
			stopped.Code = ErrResyncRequired
			stopped.Message += " until it gets a new first copy"
		}
		if state.StatusMessage != "" {
			stopped.Message += ": " + state.StatusMessage
		}
		return state, true, stopped
	}, options...)
}

func unsignedOf(number *uint64) uint64 {
	if number == nil {
		return 0
	}
	return *number
}

// WaitVisible waits until every new reader sees a version of a repository: that of a
// transaction that was committed with Transaction.Pending. When the repository has to be opened
// again first, the error is ErrJobFailed with Applied: the transaction is in effect, and seen
// after the next start of the server.
func (c *Client) WaitVisible(ctx context.Context, db, repo string, version uint64, options ...WaitOption) error {
	// The server waits itself, so most answers need no second question.
	const serverWait = 1000
	lowered, err := built("wait_for_visibility", func(o *form.Object) {
		o.Version()
		o.Database(db)
		o.Put("repo", form.Part{Tree: repo, Err: form.Name(repo, "a repository")}, "repo")
		o.Set("version", version)
		o.Set("visibility_wait", value.Object{{Name: "mode", Value: "bounded"}, {Name: "timeout_ms", Value: uint64(serverWait)}})
	})
	if err != nil {
		return err
	}
	_, err = Wait(ctx, func(ctx context.Context) (none struct{}, done bool, err error) {
		got, err := c.run(ctx, lowered, naming.Values)
		if err != nil {
			return none, false, err
		}
		visibility, _ := got.reply.Get("visibility").(map[string]any)
		if visibility["reason"] == "reopen_required" {
			return none, true, ended(Applied, "the version %d is in effect, but readers see it only after the repository was opened again", version)
		}
		return none, visibility["state"] == "visible", nil
	}, options...)
	return err
}
