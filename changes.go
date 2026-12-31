package shamir

import (
	"context"
	"errors"
	"fmt"
	"iter"
	"sync/atomic"
	"time"

	"github.com/shamir-db/shamir-db-go/ddl"
	"github.com/shamir-db/shamir-db-go/internal/ids/naming"
	"github.com/shamir-db/shamir-db-go/query"
	"github.com/shamir-db/shamir-db-go/value"
)

// ChangeKind says what was done to a record.
type ChangeKind uint8

const (
	// ChangePut: the record is new, or it was changed.
	ChangePut ChangeKind = iota
	// ChangeDelete: the record was removed.
	ChangeDelete
)

// String is "put" or "delete".
func (k ChangeKind) String() string {
	if k == ChangeDelete {
		return "delete"
	}
	return "put"
}

// Change is what a transaction did to one record. Decode makes a value of its record.
type Change struct {
	Kind  ChangeKind
	Table string
	ID    value.RecordID
	// Fields are those of the whole record after the change. They are nil after a
	// ChangeDelete, and where only the keys are delivered.
	Fields map[string]any
	// Key and Other are for what is no record with an id and fields: the key as it is, or the
	// value. They are nil otherwise.
	Key, Other any
	// SourceOrdinal identifies the zero-based source index in the subscription that emitted the event.
	SourceOrdinal uint64
	// Incarnation tells one table of a name from the next one of the same name. It is zero
	// where that was not asked for, or when the server does not know it any more.
	Incarnation [16]byte
}

func (c Change) content() (content, error) {
	switch {
	case c.Kind == ChangeDelete:
		return content{outcome: Applied}, errors.New("the record was removed: only its ID is left")
	case c.Fields == nil && c.Other != nil:
		return content{value: c.Other, outcome: Applied}, nil
	case c.Fields == nil:
		return content{outcome: Applied}, errors.New("the change has only the key of the record")
	}
	return Row{ID: c.ID, Fields: c.Fields}.content()
}

// put takes the key and the value of a record, as the server has told them.
func (c *Change) put(key, record any) {
	id, isID := key.([]byte)
	if text, isText := key.(string); isText {
		c.ID = recordID(text)
		isID = c.ID != (value.RecordID{})
	} else if isID = isID && len(id) == len(c.ID); isID {
		c.ID = value.RecordID(id)
	}
	if !isID {
		c.Key = key
	}
	if fields, isRecord := record.(map[string]any); isRecord {
		c.Fields = fields
	} else {
		c.Other = record
	}
}

// Commit is one transaction in the journal of a repository.
type Commit struct {
	Repo string
	// Version is that of the repository after it. Each is greater than the one before.
	Version uint64
	// Transaction is its number, see Tx.ID. It is 0 for a write that belongs to no
	// transaction.
	Transaction uint64
	// Actor has written it.
	Actor Actor
	// Time is by the clock of the server, only for people: Version gives the order.
	Time    time.Time
	Changes []Change
}

// Actor is who has written something. ID is the number of the user, and 0 for the server
// itself.
type Actor struct {
	// Role is "system", "admin" or "user".
	Role string
	ID   uint64
}

// Gap is where changes are missing in the journal: it was cut to its size or age, a part of
// it was lost, or this user may not see it.
type Gap struct {
	// At is a version in the gap, nil when the server does not name one. For a subscription
	// that has met purged history it is the last one that is missing.
	At *uint64
	// VisibleThrough is the version that new readers saw when the gap was met: a program that
	// reads its tables anew after that goes on from it. It may be nil: then ask
	// Client.ChangesSince once more, and before the tables are read, because what is written
	// between would be missing. For a subscription it is always nil: another one with Initial
	// brings the records and what follows them.
	VisibleThrough *uint64
}

// ChangesOption changes how a journal is read.
type ChangesOption func(*changesSettings)

type changesSettings struct {
	repo         string
	page         uint64
	incarnations bool
}

// ChangesRepo reads the journal of another repository than `main`.
func ChangesRepo(name string) ChangesOption { return func(s *changesSettings) { s.repo = name } }

// ChangesPage is how many commits the server sends at once at most, 1000 by default. Where the
// changes are large, a smaller page keeps the reply below the limit of the server.
func ChangesPage(commits uint64) ChangesOption {
	return func(s *changesSettings) { s.page = commits }
}

// ChangesIncarnations fills Change.Incarnation, so that a table that was dropped and created
// again shows.
func ChangesIncarnations() ChangesOption { return func(s *changesSettings) { s.incarnations = true } }

// Journal gives the commits of a repository after a version, as far as its journal goes back.
type Journal struct {
	client   *Client
	db       string
	settings changesSettings
	// reading: a loop is at work. The rest is for it.
	reading atomic.Bool
	// waiting are commits of the last page that no loop has got yet.
	waiting []Commit
	// asked is the version of the last commit that was read from the server. read says that
	// there was one.
	asked uint64
	read  bool

	// position is the version of the last commit that a loop has got.
	position atomic.Uint64
}

// ChangesSince reads the journal of a repository after a version: 0 is the beginning, and
// Journal.Position or Commit.Version what a program has remembered.
//
// It is for a superuser, whatever rights others have: for them the error is ErrPermissionDenied.
// They take Client.Subscribe with query.SubscribeOp.FromVersion, which reads the same journal
// under the rights of the tables.
//
// A version belongs to one history of the repository. When that is dropped and made again, its
// versions begin anew, and a former one leads to nothing, or into the middle of the new ones.
// The client can not see that in general. A Journal says ErrRepositoryReplaced when the versions
// have not come as far again as the last commit it has read. It does not judge a version that it
// was given: that may be one of a commit which new readers do not see yet. For a version that
// came from a journal, a lower receipt.Changes.VisibleThrough proves the same.
//
// A program that has to know it stores receipt.Repo.LineageID and HistoryEpoch of
// ddl.DescribeRepo beside the version, and compares them before it goes on, see the example. A
// restart of the server changes neither, unless the records are kept in memory only, or commits
// may be lost that a replica has got. That too is for a superuser. A subscription of an ordinary
// user has another sign: a record of his own in the repository, whose id he keeps beside the
// version. In another repository query.GetRecordRequest does not find it.
//
//	journal := client.ChangesSince("app", position)
//	for commit, err := range journal.Commits(ctx) {
//		if err != nil {
//			return err
//		}
//		...
//		position = commit.Version
//	}
func (c *Client) ChangesSince(db string, version uint64, options ...ChangesOption) *Journal {
	j := &Journal{client: c, db: db, asked: version, settings: changesSettings{repo: "main"}}
	for _, option := range options {
		if option != nil {
			option(&j.settings)
		}
	}
	j.position.Store(version)
	return j
}

// Position is the version to go on from: that of the last commit that a loop has got. A commit
// at which the loop was left counts as handled, like in Subscription.Events, and is not given
// again; a program that has failed with it goes on from its own memory of the one before.
func (j *Journal) Position() uint64 { return j.position.Load() }

// Commits gives the commits up to the present end of the journal, each of them whole and once.
// A later loop goes on after Position, also when this one was left; so a program that follows
// the journal asks again after a while, or uses Client.Subscribe with
// query.SubscribeOp.FromVersion(Position()+1).
//
// The end is where the journal has no more commit now. One that was just acknowledged may come
// a moment later.
//
// An error ends the loop:
//
//	ErrJournalGap          the journal does not have all changes after the position: read the
//	                       tables anew and go on from Error.Gap.VisibleThrough
//	ErrRepositoryReplaced  the versions of the repository end before the position, so it is
//	                       another one now: read the tables anew, and the journal from its
//	                       beginning. Not every other one shows, see Client.ChangesSince
//
// After another one, such as ErrConnection, a later loop goes on.
func (j *Journal) Commits(ctx context.Context) iter.Seq2[Commit, error] {
	return func(yield func(Commit, error) bool) {
		if !j.reading.CompareAndSwap(false, true) {
			yield(Commit{}, invalid("another loop reads this journal", nil))
			return
		}
		defer j.reading.Store(false)
		for {
			if len(j.waiting) == 0 {
				var err error
				if j.waiting, err = j.next(ctx); err != nil {
					yield(Commit{}, err)
					return
				}
				if len(j.waiting) == 0 {
					return
				}
				j.asked, j.read = j.waiting[len(j.waiting)-1].Version, true
			}
			commit := j.waiting[0]
			j.waiting[0] = Commit{}
			j.waiting = j.waiting[1:]
			j.position.Store(commit.Version)
			if !yield(commit, nil) {
				return
			}
		}
	}
}

// next gets the page after the last one. A page that is not full may still have others behind
// it; only an empty one is the end.
func (j *Journal) next(ctx context.Context) ([]Commit, error) {
	page, err := j.page(ctx)
	if err != nil {
		return nil, err
	}
	at, through := page["gap_at"], page["visible_through"]
	if at != nil && through == nil {
		// The server has only just begun to work with the repository, and knows it now.
		if page, err = j.page(ctx); err != nil {
			return nil, err
		}
		at, through = page["gap_at"], page["visible_through"]
	}
	if j.read && through != nil && unsigned(through) < j.asked {
		// It never goes back in the same repository, and a restart of the server keeps it.
		return nil, &Error{Code: ErrRepositoryReplaced, Outcome: NotApplied, Message: fmt.Sprintf("this journal has come to the version %d, and the repository ends at %d: "+
			"it was dropped and made again, or its server has lost the last commits", j.asked, unsigned(through))}
	}
	if at != nil {
		// Commits may stand beside it, from before and behind the gap. They would hide it.
		gap := &Gap{At: optional(at), VisibleThrough: optional(through)}
		return nil, &Error{Code: ErrJournalGap, Outcome: NotApplied, Gap: gap, Message: fmt.Sprintf("the journal does not have all changes after the version %d, "+
			"changes at %d are missing: read the tables anew", j.asked, *gap.At)}
	}
	events, _ := page["events"].([]any)
	commits := make([]Commit, len(events))
	last := j.asked
	for i, event := range events {
		members, _ := event.(map[string]any)
		commits[i] = commitOf(members)
		if commits[i].Version <= last {
			return nil, &Error{Code: ErrProtocol, Message: fmt.Sprintf("the journal is out of order: the version %d stands behind %d", commits[i].Version, last), Outcome: NotApplied}
		}
		last = commits[i].Version
	}
	return commits, nil
}

// page asks for the commits after the last one.
func (j *Journal) page(ctx context.Context) (map[string]any, error) {
	op := ddl.ChangesSince(j.asked).Repo(j.settings.repo)
	if j.settings.page != 0 {
		op = op.Limit(j.settings.page)
	}
	if j.settings.incarnations {
		op = op.Incarnations()
	}
	lowered, err := lower(query.ExecuteRequest(j.db, query.NewBatch().Add(alone, op)))
	if err != nil {
		return nil, err
	}
	got, err := j.client.run(ctx, lowered, naming.Values)
	if err != nil {
		return nil, err
	}
	result := replyOf(got.reply, lowered, got.scope).Results.Get(alone)
	if result == nil || result.Receipt == nil {
		return nil, &Error{Code: ErrProtocol, Message: "the server has answered without a page of the journal", Outcome: NotApplied}
	}
	return result.Receipt, nil
}
func commitOf(members map[string]any) Commit {
	c := Commit{
		Repo: text(members["repo"]), Version: unsigned(members["commit_version"]), Transaction: unsigned(members["tx_id"]),
		Actor: actorOf(members["actor"]), Time: timeOf(unsigned(members["timestamp_ns"])),
	}
	changes, _ := members["changes"].([]any)
	c.Changes = make([]Change, len(changes))
	for i, item := range changes {
		members, _ := item.(map[string]any)
		change := &c.Changes[i]
		change.Table = text(members["table"])
		if members["op"] == "Delete" {
			change.Kind = ChangeDelete
		}
		change.put(members["key"], members["value"])
		incarnation, _ := members["incarnation"].([]byte)
		copy(change.Incarnation[:], incarnation)
	}
	return c
}

// actorOf reads "System", or an object with the number of an administrator or a user.
func actorOf(v any) Actor {
	members, _ := v.(map[string]any)
	if id, isAdmin := members["Admin"]; isAdmin {
		return Actor{Role: "admin", ID: unsigned(id)}
	}
	if id, isUser := members["User"]; isUser {
		return Actor{Role: "user", ID: unsigned(id)}
	}
	return Actor{Role: "system"}
}
