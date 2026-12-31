package admin

import (
	"fmt"

	"github.com/shamir-db/shamir-db-go/internal/named/draft"
	"github.com/shamir-db/shamir-db-go/internal/named/form"
)

// Scope is a part of the data, for replication and for an export. It says how much it is:
// everything in a database, everything in a repository, or one table.
type Scope struct {
	call             string
	db, repo, table  string
	hasRepo, isTable bool
}

// WholeDatabase is a database with all of its repositories, those that come later too.
func WholeDatabase(name string) Scope { return Scope{call: "WholeDatabase", db: name} }

// WholeRepo is a repository with all of its tables, those that come later too.
func WholeRepo(db, name string) Scope {
	return Scope{call: "WholeRepo", db: db, repo: name, hasRepo: true}
}

// OneTable is one table of a repository.
func OneTable(db, repo, name string) Scope {
	return Scope{call: "OneTable", db: db, repo: repo, table: name, hasRepo: true, isTable: true}
}

// Format shows which kind of part it is.
func (s Scope) Format(state fmt.State, _ rune) { form.Show(state, "admin.Scope", s.call) }

// put adds the names of the part to an object; db is the member for the database.
func (s Scope) put(made draft.Object, db string) draft.Object {
	if s.call == "" {
		return made.Note(form.Refuse("it is empty: it is made by WholeDatabase, WholeRepo or OneTable"), "scope")
	}
	made = made.Put(db, draft.Name(s.db, "a database"), s.call)
	if s.hasRepo {
		made = made.Put("repo", draft.Name(s.repo, "a repository"), s.call)
	}
	if s.isTable {
		made = made.Put("table", draft.Name(s.table, "a table"), s.call)
	}
	return made
}

func (s Scope) part() form.Part {
	return s.put(draft.Part("admin.Scope", "db", "repo", "table"), "db").Part()
}

// StreamMode says who is meant to write the data of a stream. The server does not enforce
// it: this one takes writes to the data in both modes, so it is for the program to send none.
type StreamMode string

// The modes of a stream.
const (
	// ReadOnly means that only the other server writes. It is what a stream has by itself.
	ReadOnly StreamMode = "read_only"
	// ReadWrite means that this server writes too.
	ReadWrite StreamMode = "read_write"
)

// Stream is one rule of a replication profile.
type Stream struct{ made draft.Object }

// StreamOf gets the changes of a part of the data from the other server. Nothing keeps that
// data from being written here too, see StreamMode.
func StreamOf(scope Scope) Stream {
	made := draft.Part("admin.Stream", "scope", "direction", "mode").Put("scope", scope.part())
	return Stream{made.Set("direction", "pull").Set("mode", string(ReadOnly))}
}

// Mode says who is meant to write the data.
func (s Stream) Mode(mode StreamMode) Stream {
	s.made = s.made.Put("mode", draft.OneOf(mode, ReadOnly, ReadWrite), "Mode")
	return s
}

// Format shows the type only.
func (s Stream) Format(state fmt.State, _ rune) { s.made.Show(state) }

// CreateReplicationProfile makes a set of rules for CreateSubscription. Each of its streams
// is a WholeRepo. A profile that has the name already is overwritten, without an error and
// without a confirmation, unless a subscription would then go to other repositories.
func CreateReplicationProfile(name string, streams ...Stream) Op {
	made := newOp("CreateReplicationProfile", "create_replication_profile", "streams")
	made = made.Named("create_replication_profile", name, "a profile")
	parts := func(i int) form.Part { return streams[i].made.Part() }
	return Op{operation{made.Put("streams", list(len(streams), "stream", parts))}}
}

// list gathers the parts of a list that is not empty; what names one of them.
func list(count int, what string, part func(int) form.Part) form.Part {
	if count == 0 {
		return form.Part{Err: form.Refuse("no %s is given", what)}
	}
	items := make([]any, count)
	for i := range items {
		item := part(i)
		if item.Err != nil {
			return form.Part{Err: form.In(item.Err, form.Item(what, i))}
		}
		items[i] = item.Tree
	}
	return form.Part{Tree: items}
}

// DropReplicationProfile removes a profile. It needs Confirm. Subscriptions that have it go
// on with its rules.
func DropReplicationProfile(name string) GatedOp {
	made := newGated("DropReplicationProfile", "drop_replication_profile")
	return GatedOp{operation{made.Named("drop_replication_profile", name, "a profile")}}
}

// CreatePublication lets other servers subscribe to these parts of the data. A publication
// that has the name already is overwritten, without an error and without a confirmation:
// then its subscribers may read these parts instead of those before. Users and rights are
// data of the database `system`, and are published only when it is named.
func CreatePublication(name string, scopes ...Scope) Op {
	made := newOp("CreatePublication", "create_publication", "scopes").Named("create_publication", name, "a publication")
	parts := func(i int) form.Part { return scopes[i].part() }
	return Op{operation{made.Put("scopes", list(len(scopes), "scope", parts))}}
}

// DropPublication removes a publication. It needs Confirm. Subscriptions that have it
// already go on: DropSubscription on the other server ends them.
func DropPublication(name string) GatedOp {
	return GatedOp{operation{newGated("DropPublication", "drop_publication").Named("drop_publication", name, "a publication")}}
}

// ListPublications lists the publications of this server.
func ListPublications() Op { return flagged("ListPublications", "list_publications") }

// Subscription says what CreateSubscription subscribes to. All of it is needed.
type Subscription struct {
	// Upstream is the address of the other server, `leader.example.com:8443`.
	Upstream string
	// Publication is the name of a publication there.
	Publication string
	// Profile is the name of a replication profile here.
	Profile string
}

// Format shows the names, and not the address.
func (s Subscription) Format(state fmt.State, _ rune) {
	about := form.Quote("publication", s.Publication) + ", " + form.Quote("profile", s.Profile)
	form.Show(state, "admin.Subscription", about)
}

// CreateSubscriptionOp subscribes this server to a publication.
type CreateSubscriptionOp struct{ operation }

// CreateSubscription makes this server a replica of a publication. It begins at once.
func CreateSubscription(name string, to Subscription) CreateSubscriptionOp {
	made := draft.Operation("admin.CreateSubscriptionOp", "CreateSubscription",
		"create_subscription", "upstream", "publication", "profile", "paused",
	)
	upstream := form.Part{Tree: to.Upstream, Err: form.Text(to.Upstream)}
	if to.Upstream == "" {
		upstream.Err = form.Refuse("the address of the other server is missing")
	}
	made = made.Named("create_subscription", name, "a subscription").Put("upstream", upstream, "Upstream").
		Put("publication", draft.Name(to.Publication, "a publication"), "Publication").
		Put("profile", draft.Name(to.Profile, "a profile"), "Profile")
	return CreateSubscriptionOp{operation{made}}
}

// Paused makes the subscription without beginning it, see ResumeSubscription.
func (op CreateSubscriptionOp) Paused() CreateSubscriptionOp {
	op.made = op.made.Set("paused", true)
	return op
}

// PauseSubscription stops a subscription until ResumeSubscription.
func PauseSubscription(name string) Op {
	return alterSubscription("PauseSubscription", name, form.Part{Tree: "pause"})
}

// ResumeSubscription goes on where the subscription has stopped. Client.WaitReplica waits until
// the replica has caught up.
func ResumeSubscription(name string) Op {
	return alterSubscription("ResumeSubscription", name, form.Part{Tree: "resume"})
}

// SetSubscriptionProfile gives a subscription another replication profile.
func SetSubscriptionProfile(name, profile string) Op {
	action := draft.Part("admin.Op", "set_profile").Put("set_profile", draft.Name(profile, "a profile"), "profile")
	return alterSubscription("SetSubscriptionProfile", name, action.Part())
}

func alterSubscription(call, name string, action form.Part) Op {
	made := newOp(call, "alter_subscription", "action").Named("alter_subscription", name, "a subscription")
	return Op{operation{made.Put("action", action)}}
}

// DropSubscriptionOp is the operation that DropSubscription makes. It needs Confirm.
type DropSubscriptionOp struct{ operation }

// DropSubscription ends a subscription. It needs Confirm. The data stays here, and becomes
// data that this server may write.
func DropSubscription(name string) DropSubscriptionOp {
	made := draft.Operation("admin.DropSubscriptionOp", "DropSubscription", "drop_subscription", "hmac", "confirm_quarantine")
	return DropSubscriptionOp{operation{made.Named("drop_subscription", name, "a subscription")}}
}

// ConfirmQuarantine also drops a subscription whose data is under quarantine, because it
// may be old or incomplete. From then on nothing says so any more.
func (op DropSubscriptionOp) ConfirmQuarantine() DropSubscriptionOp {
	op.made = op.made.Set("confirm_quarantine", true)
	return op
}

// Confirm says that the operation is meant, see the package comment.
func (op DropSubscriptionOp) Confirm() DropSubscriptionOp {
	op.made = confirmed(op.made)
	return op
}

// ListSubscriptions lists the subscriptions of this server.
func ListSubscriptions() Op { return flagged("ListSubscriptions", "list_subscriptions") }

// ReplicationStatus tells how far each subscription is, and what has stopped it.
func ReplicationStatus() Op { return flagged("ReplicationStatus", "replication_status") }

// ListJournalHolds lists what keeps the journal of a repository of the database from
// being shortened: replicas that are being seeded, and exports.
func ListJournalHolds(repo string) Op {
	return Op{operation{newOp("ListJournalHolds", "list_journal_holds").Named("list_journal_holds", repo, "a repository")}}
}

// CancelJournalHold gives one of them up, by its id. The replica that needed it has to be
// seeded again.
func CancelJournalHold(repo, id string) Op {
	made := newOp("CancelJournalHold", "cancel_journal_hold", "repo").Named("cancel_journal_hold", id, "a hold")
	return Op{operation{made.Put("repo", draft.Name(repo, "a repository"), "repo")}}
}
