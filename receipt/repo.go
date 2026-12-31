package receipt

import "time"

// Repo is the answer of DescribeRepo.
type Repo struct {
	Name       string     `shamir:"describe_repo"`
	Database   string     `shamir:"repo"`
	Engine     string     `shamir:"engine"`
	Path       string     `shamir:"path,nullzero"`
	Durability Durability `shamir:"durability"`
	// Override is what was set for this repository only, nil for nothing.
	Override *Durability `shamir:"durability_override"`
	// LineageID and HistoryEpoch name the history that a replica continues, and to which the
	// versions of commits belong. A repository that was dropped and made again has another
	// LineageID; HistoryEpoch grows when commits may be lost that others have seen. Both are left
	// out while the repository is not open.
	LineageID    string  `shamir:"lineage_id,nullzero"`
	HistoryEpoch *uint64 `shamir:"history_epoch"`
}

// Durability is what a repository promises for its writes, and how long it keeps its journals.
// ChangelogRetentionMaxAge is a time.Duration decoded from seconds, saturating at
// time.Duration's maximum if it is too large.
type Durability struct {
	WALCommit                  string         `shamir:"wal_commit,nullzero"`
	WALRetentionMaxBytes       *uint64        `shamir:"wal_retention_max_bytes"`
	OnWALRetentionExceeded     string         `shamir:"on_wal_retention_exceeded,nullzero"`
	ReplicationServe           string         `shamir:"replication_serve,nullzero"`
	ChangelogRetentionMaxAge   *time.Duration `shamir:"changelog_retention_max_age_secs"`
	ChangelogRetentionMaxBytes *uint64        `shamir:"changelog_retention_max_bytes"`
}

// RepoChange is the answer of AlterRepo.
type RepoChange struct {
	Repo       string     `shamir:"altered_repo"`
	Altered    bool       `shamir:"altered"`
	Durability Durability `shamir:"durability"`
}

// JournalHolds is the answer of ListJournalHolds.
type JournalHolds struct {
	Repo  string        `shamir:"repo"`
	Holds []JournalHold `shamir:"journal_holds"`
}

// JournalHold keeps the journal of a repository for a replica that loads its first copy. ExpiresIn
// is a time.Duration decoded from seconds.
type JournalHold struct {
	ID         string `shamir:"id"`
	Account    string `shamir:"account,nullzero"`
	FollowerID string `shamir:"follower_id,nullzero"`
	NodeID     string `shamir:"node_id,nullzero"`
	Floor      uint64 `shamir:"floor"`
	// ExpiresIn is the duration for which this hold retains the journal.
	ExpiresIn time.Duration `shamir:"expires_in_secs"`
}

// Changes is the answer of ChangesSince.
type Changes struct {
	Since  uint64        `shamir:"changes_since"`
	Events []ChangeEvent `shamir:"events"`
	// GapAt is where changes are missing, because the journal goes back only so far.
	GapAt *uint64 `shamir:"gap_at"`
	// VisibleThrough is the version that new readers saw before the journal was read. It
	// does not say that all changes up to it are here.
	VisibleThrough *uint64 `shamir:"visible_through"`
}

// ChangeEvent is one transaction of the journal. Timestamp is a UTC time.Time decoded from Unix
// nanoseconds.
type ChangeEvent struct {
	Repo          string `shamir:"repo"`
	CommitVersion uint64 `shamir:"commit_version"`
	TxID          uint64 `shamir:"tx_id"`
	// Actor is "System", or an object that names an administrator or a user by a number.
	Actor     any            `shamir:"actor"`
	Timestamp time.Time      `shamir:"timestamp_ns"`
	Changes   []RecordChange `shamir:"changes"`
}

// RecordChange is what a transaction did to one record.
type RecordChange struct {
	Table string `shamir:"table"`
	// Key is the text of the record id.
	Key any `shamir:"key"`
	// Op is "Put" or "Delete".
	Op string `shamir:"op"`
	// Value is the record with its field names, nil after a Delete. What is no record is
	// []byte, and so is such a Key.
	Value any `shamir:"value"`
	// Incarnation tells one table of a name from the next one, where that was asked for.
	Incarnation []byte `shamir:"incarnation"`
}
