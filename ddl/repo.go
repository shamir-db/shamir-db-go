package ddl

import (
	"time"

	"github.com/shamir-db/shamir-db-go/internal/named/draft"
	"github.com/shamir-db/shamir-db-go/internal/named/form"
)

// Engine says where a repository keeps its data.
type Engine string

// The engines.
const (
	// Fjall keeps everything on the disk. It is what a repository has by itself.
	Fjall Engine = "fjall"
	// Hybrid keeps tables, indexes and rules on the disk, and the records in memory only.
	Hybrid Engine = "hybrid"
	// InMemory keeps nothing on the disk: after a restart the repository is empty.
	InMemory Engine = "in_memory"
)

// CreateRepoOp is the operation that CreateRepo makes.
type CreateRepoOp struct {
	operation
	durability durability
}

// CreateRepo makes a repository in the database of the request. It has a journal,
// transactions and names of fields of its own, so tables that change together belong into
// one.
func CreateRepo(name string) CreateRepoOp {
	made := draft.Operation("ddl.CreateRepoOp", "CreateRepo", "create_repo", "engine", "tables", "if_not_exists", "durability")
	return CreateRepoOp{operation: operation{made.Named("create_repo", name, "a repository")}, durability: newDurability()}
}

// Engine chooses where the data is kept.
func (op CreateRepoOp) Engine(engine Engine) CreateRepoOp {
	op.made = op.made.Put("engine", draft.OneOf(engine, Fjall, Hybrid, InMemory), "Engine")
	return op
}

// Tables makes tables with the repository, which have neither rules nor a history.
func (op CreateRepoOp) Tables(names ...string) CreateRepoOp {
	op.made = op.made.Append("tables", draft.Names(names, "a table"), "Tables")
	return op
}

// IfNotExists makes it no error that there is one already; the reply says which it was.
func (op CreateRepoOp) IfNotExists() CreateRepoOp {
	op.made = op.made.Set("if_not_exists", true)
	return op
}

// Durability sets what the repository does otherwise than the configuration of the server
// says.
func (op CreateRepoOp) Durability(options ...DurabilityOption) CreateRepoOp {
	form.Apply(&op.durability, options)
	op.made = op.made.Put("durability", op.durability.made.Part(), "Durability")
	return op
}

// AlterRepo changes settings of a repository, at least one. The others stay as they are.
func AlterRepo(name string, options ...DurabilityOption) Op {
	made := newOp("AlterRepo", "alter_repo", "durability").Named("alter_repo", name, "a repository")
	if len(options) == 0 {
		made = made.Note(form.Refuse("no setting is given, so nothing would change"))
	}
	changed := newDurability()
	form.Apply(&changed, options)
	return Op{operation{made.Put("durability", changed.made.Part())}}
}

// DurabilityOption is one setting of a repository, for CreateRepoOp.Durability and
// AlterRepo.
type DurabilityOption func(*durability)

type durability struct{ made draft.Object }

func newDurability() durability {
	return durability{draft.Part("ddl.DurabilityOption",
		"wal_commit", "wal_retention_max_bytes", "on_wal_retention_exceeded", "replication_serve",
		"changelog_retention_max_age_secs", "changelog_retention_max_bytes",
	)}
}

func setting(call, member string, part form.Part) DurabilityOption {
	return func(d *durability) { d.made = d.made.Put(member, part, call) }
}

// CommitTier says what a write outlives once it is acknowledged.
type CommitTier string

// The tiers of a commit.
const (
	// Buffered outlives the end of the process.
	Buffered CommitTier = "buffered"
	// Synced outlives the loss of power.
	Synced CommitTier = "synced"
)

// WALCommit is the least that every write of the repository outlives. A server that
// demands Synced takes nothing less.
func WALCommit(tier CommitTier) DurabilityOption {
	return setting("WALCommit", "wal_commit", draft.OneOf(tier, Buffered, Synced))
}

// WALMaxBytes is how much of the journal is kept at most.
func WALMaxBytes(bytes uint64) DurabilityOption {
	return setting("WALMaxBytes", "wal_retention_max_bytes", draft.Positive(bytes, "the size"))
}

// Overflow says what happens when the journal is larger than WALMaxBytes.
type Overflow string

// The ways out of an overflow.
const (
	// RefuseWrites refuses writes until the journal has shrunk.
	RefuseWrites Overflow = "refuse_writes"
	// DeclareGap removes the old part of the journal: a replica that still needs it has
	// to be seeded again.
	DeclareGap Overflow = "declare_gap"
)

// OnWALExceeded chooses what happens beyond WALMaxBytes.
func OnWALExceeded(action Overflow) DurabilityOption {
	return setting("OnWALExceeded", "on_wal_retention_exceeded", draft.OneOf(action, RefuseWrites, DeclareGap))
}

// Serve says what a replica may be given.
type Serve string

// The kinds of serving.
const (
	// ServeDurable gives only what the loss of power cannot take back.
	ServeDurable Serve = "durable"
	// ServeReseed gives every completed write. When this server loses some of them, the
	// replica has to be seeded again.
	ServeReseed Serve = "completed_reseed"
)

// ReplicationServe chooses what a replica may be given.
func ReplicationServe(serve Serve) DurabilityOption {
	return setting("ReplicationServe", "replication_serve", draft.OneOf(serve, ServeDurable, ServeReseed))
}

// ChangelogMaxAge is how long changes are kept for ChangesSince and for subscriptions, in
// whole seconds.
func ChangelogMaxAge(age time.Duration) DurabilityOption {
	return setting("ChangelogMaxAge", "changelog_retention_max_age_secs", draft.Seconds(age))
}

// ChangelogMaxBytes is how many bytes of changes are kept for the same.
func ChangelogMaxBytes(bytes uint64) DurabilityOption {
	return setting("ChangelogMaxBytes", "changelog_retention_max_bytes", draft.Positive(bytes, "the size"))
}

// DropRepoOp is the operation that DropRepo makes. It needs Confirm.
type DropRepoOp struct{ operation }

// DropRepo removes a repository. It needs Confirm, and Cascade when it still has tables.
func DropRepo(name string) DropRepoOp {
	made := draft.Operation("ddl.DropRepoOp", "DropRepo", "drop_repo", "hmac", "cascade", "if_exists")
	return DropRepoOp{operation{made.Named("drop_repo", name, "a repository")}}
}

// Cascade removes the tables of the repository too.
func (op DropRepoOp) Cascade() DropRepoOp {
	op.made = op.made.Set("cascade", true)
	return op
}

// IfExists makes it no error that there is none; the reply says which it was.
func (op DropRepoOp) IfExists() DropRepoOp {
	op.made = op.made.Set("if_exists", true)
	return op
}

// Confirm says that the operation is meant, see the package comment.
func (op DropRepoOp) Confirm() DropRepoOp {
	op.made = op.made.Set("hmac", draft.Confirmed)
	return op
}

// RenameRepo gives a repository another name.
func RenameRepo(from, to string) Op {
	return renamed("RenameRepo", "rename_repo", from, to, "a repository")
}

// DescribeRepo tells of a repository: its engine, its durability, and to which history its
// versions belong. It is for a superuser; without that a program knows a repository again by a
// record of its own in it, see Client.ChangesSince.
func DescribeRepo(name string) Op {
	return Op{operation{newOp("DescribeRepo", "describe_repo").Named("describe_repo", name, "a repository")}}
}
