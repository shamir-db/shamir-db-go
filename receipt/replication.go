package receipt

// Publications is the answer of ListPublications.
type Publications struct {
	Publications []Publication `shamir:"publications"`
}

// Publication is a publication row returned by ListPublications.
type Publication struct {
	Name   string  `shamir:"name"`
	Scopes []Scope `shamir:"scopes"`
}

// ReplPublication is a publication advertised in a replication hello.
// Its wire name is create_publication, unlike the name in a catalogue receipt.
type ReplPublication struct {
	Name   string  `shamir:"create_publication"`
	Scopes []Scope `shamir:"scopes"`
}

// Scope is a database, a repository of it, or a table.
type Scope struct {
	Database string `shamir:"db"`
	Repo     string `shamir:"repo,nullzero"`
	Table    string `shamir:"table,nullzero"`
}

// Subscriptions is the answer of ListSubscriptions.
type Subscriptions struct {
	Subscriptions []Subscription `shamir:"subscriptions"`
}

// ReplRequest is a hello or pull request for the replication protocol.
type ReplRequest struct {
	Variant         string   `shamir:"variant"`
	ProtocolVersion *uint32  `shamir:"proto_ver"`
	NodeID          string   `shamir:"node_id"`
	Database        string   `shamir:"db"`
	Repo            string   `shamir:"repo"`
	FromVersion     *uint64  `shamir:"from_version"`
	Limit           *uint32  `shamir:"limit"`
	WaitMS          *uint32  `shamir:"wait_ms"`
	Capabilities    []string `shamir:"capabilities"`
}

// ReplResponse is the flat named envelope for the DbResponse::Repl newtype enum.
type ReplResponse struct {
	Variant        string         `shamir:"variant"`
	LeaderEpoch    uint64         `shamir:"leader_epoch"`
	Repos          []ReplRepoInfo `shamir:"repos"`
	Events         []byte         `shamir:"events"`
	GapAt          *uint64        `shamir:"gap_at"`
	CurrentVersion uint64         `shamir:"current_version"`
	RepoLineageID  []byte         `shamir:"repo_lineage_id"`
	HistoryEpoch   *uint64        `shamir:"history_epoch"`
	GapFirst       *uint64        `shamir:"gap_first"`
	GapThrough     *uint64        `shamir:"gap_through"`
	SchemaDigest   string         `shamir:"schema_digest,nullzero"`
	FaultCode      any            `shamir:"fault_code"`
}

// ReplHello is the leader response to ReplHelloRequest, and its typed member of ReplResponse.
type ReplHello struct {
	Variant     string         `shamir:"variant"`
	LeaderEpoch uint64         `shamir:"leader_epoch"`
	Repos       []ReplRepoInfo `shamir:"repos"`
}

// ReplPull is the leader response to ReplPullRequest. Events are packed journal bytes.
type ReplPull struct {
	Variant        string  `shamir:"variant"`
	LeaderEpoch    uint64  `shamir:"leader_epoch"`
	Events         []byte  `shamir:"events"`
	GapAt          *uint64 `shamir:"gap_at"`
	CurrentVersion uint64  `shamir:"current_version"`
	RepoLineageID  []byte  `shamir:"repo_lineage_id"`
	HistoryEpoch   *uint64 `shamir:"history_epoch"`
	GapFirst       *uint64 `shamir:"gap_first"`
	GapThrough     *uint64 `shamir:"gap_through"`
	SchemaDigest   string  `shamir:"schema_digest,nullzero"`
}

// ReplRepoInfo is a repository advertised by the leader.
type ReplRepoInfo struct {
	Database       string            `shamir:"db"`
	Repo           string            `shamir:"repo"`
	CurrentVersion uint64            `shamir:"current_version"`
	JournalFloor   uint64            `shamir:"journal_floor"`
	RepoLineageID  []byte            `shamir:"repo_lineage_id"`
	HistoryEpoch   *uint64           `shamir:"history_epoch"`
	GapFirst       *uint64           `shamir:"gap_first"`
	GapThrough     *uint64           `shamir:"gap_through"`
	SchemaDigest   string            `shamir:"schema_digest,nullzero"`
	SettledVersion *uint64           `shamir:"settled_version"`
	Publications   []ReplPublication `shamir:"publications"`
	Tables         []ReplTableInfo   `shamir:"tables"`
}

// ReplTableInfo describes a table's source incarnation.
type ReplTableInfo struct {
	Table       string `shamir:"table"`
	Incarnation []byte `shamir:"incarnation"`
}

// ReplError is the error payload of a replication response.
type ReplError struct {
	LeaderEpoch uint64 `shamir:"leader_epoch"`
	FaultCode   any    `shamir:"fault_code"`
}

// Subscription is what a replica takes from another server.
type Subscription struct {
	Name                string       `shamir:"name"`
	Upstream            string       `shamir:"upstream"`
	Publication         string       `shamir:"publication"`
	Profile             string       `shamir:"profile"`
	BindingVersion      uint64       `shamir:"binding_version"`
	BindingGeneration   uint64       `shamir:"binding_generation"`
	BindingDestinations []Scope      `shamir:"binding_destinations"`
	State               string       `shamir:"state"`
	SeedReceipt         *SeedReceipt `shamir:"seed_receipt"`
	ResyncFromReceipt   *SeedReceipt `shamir:"resync_from_receipt"`
	Quarantined         bool         `shamir:"quarantined,nullzero"`
	LastTerminalReason  string       `shamir:"last_terminal_reason,nullzero"`
	StatusMessage       string       `shamir:"status_message,nullzero"`
	SeedResumeValidated *bool        `shamir:"seed_resume_validated"`
}

// SeedReceipt says from what the first copy of a replica was made.
type SeedReceipt struct {
	ArtifactDigest string   `shamir:"artifact_digest"`
	SourceDatabase string   `shamir:"source_db"`
	SourceRepo     string   `shamir:"source_repo"`
	SourceIdentity *Lineage `shamir:"source_identity"`
	SchemaDigest   string   `shamir:"schema_digest"`
	SourceVersion  uint64   `shamir:"source_version"`
	LocalBaseline  uint64   `shamir:"local_baseline"`
}

// Lineage names the history of a repository. The id is []byte, or the text or the list that
// a row of the catalogue has.
type Lineage struct {
	ID           any    `shamir:"lineage_id"`
	HistoryEpoch uint64 `shamir:"history_epoch"`
}

// Replication is the answer of ReplicationStatus.
type Replication struct {
	Subscriptions []ReplicaState `shamir:"subscriptions"`
}

// ReplicaState is the state of one subscription. RowKind is "repository" for one that has a
// repository here, whose members are the typed ones, and "catalogue" for one that has none
// yet; the other members of that are in Rest.
type ReplicaState struct {
	RowKind              string         `shamir:"rowKind"`
	Name                 string         `shamir:"name,nullzero"`
	State                string         `shamir:"state,nullzero"`
	StatusMessage        string         `shamir:"status_message,nullzero"`
	LastTerminalReason   string         `shamir:"last_terminal_reason,nullzero"`
	Database             string         `shamir:"db"`
	Repo                 string         `shamir:"repo"`
	SubscriptionState    string         `shamir:"subscription_state"`
	Recorded             *Lineage       `shamir:"recorded_identity"`
	Observed             *Lineage       `shamir:"observed_identity"`
	UpstreamBookmark     *uint64        `shamir:"upstream_bookmark"`
	NextPullVersion      *uint64        `shamir:"next_pull_version"`
	LocalConsistent      *uint64        `shamir:"local_consistent_version"`
	CertifiedGapFirst    *uint64        `shamir:"certified_gap_first"`
	CertifiedGapThrough  *uint64        `shamir:"certified_gap_through"`
	ArtifactDigest       string         `shamir:"artifact_digest,nullzero"`
	SourceDatabase       string         `shamir:"source_db,nullzero"`
	SourceRepo           string         `shamir:"source_repo,nullzero"`
	SourceLineageID      []byte         `shamir:"source_lineage_id"`
	SourceHistoryEpoch   *uint64        `shamir:"source_history_epoch"`
	SeedSourceVersion    *uint64        `shamir:"seed_source_version"`
	LocalBaselineVersion *uint64        `shamir:"local_baseline_version"`
	SchemaDigest         string         `shamir:"schema_digest,nullzero"`
	InstallationState    string         `shamir:"installation_state"`
	Rest                 map[string]any `shamir:",rest"`
}

// MigrationStatus is the answer of migration.Status.
type MigrationStatus struct {
	ProtocolVersion uint16 `shamir:"protocol_version"`
	Target          struct {
		// Database is the identity of the database, which stays when it is renamed.
		Database string `shamir:"database_identity"`
	} `shamir:"target"`
	LastAppliedID       string             `shamir:"last_applied_id,nullzero"`
	LastAppliedOrdinal  uint64             `shamir:"last_applied_ordinal"`
	LastAppliedChecksum []byte             `shamir:"last_applied_checksum"`
	ChecksumValidation  string             `shamir:"checksum_validation"`
	InFlight            *MigrationAtWork   `shamir:"in_flight"`
	Error               string             `shamir:"error,nullzero"`
	FenceGeneration     uint64             `shamir:"fence_generation"`
	Applied             []AppliedMigration `shamir:"applied"`
}

// MigrationAtWork is a migration that has begun and not ended.
type MigrationAtWork struct {
	ID              string  `shamir:"migration_id"`
	Ordinal         uint64  `shamir:"ordinal"`
	OperationIndex  *uint32 `shamir:"operation_index"`
	FenceGeneration uint64  `shamir:"fence_generation"`
	Status          string  `shamir:"status"`
	// InDoubtReason is the fault that has left it in doubt.
	InDoubtReason map[string]any `shamir:"in_doubt_reason"`
}

// AppliedMigration is a migration that the database has.
type AppliedMigration struct {
	ID       string `shamir:"id"`
	Ordinal  uint64 `shamir:"ordinal"`
	Checksum []byte `shamir:"checksum"`
}

// MigrationPlan is the answer of migration.Plan, and of migrate.Set.Plan: what the next migration
// would do.
type MigrationPlan struct {
	ProtocolVersion uint16 `shamir:"protocol_version"`
	Migration       struct {
		ID               string `shamir:"id"`
		Ordinal          uint64 `shamir:"ordinal"`
		DisplayName      string `shamir:"display_name"`
		CanonicalVersion uint16 `shamir:"canonical_version"`
	} `shamir:"migration"`
	Checksum    []byte `shamir:"checksum"`
	Predecessor struct {
		ID       string `shamir:"migration_id,nullzero"`
		Ordinal  uint64 `shamir:"ordinal"`
		Checksum []byte `shamir:"checksum"`
	} `shamir:"predecessor"`
	Operations              []PlannedOperation `shamir:"operations"`
	TotalWorkBound          *uint64            `shamir:"total_work_bound"`
	Warnings                []string           `shamir:"warnings"`
	RecoverySummary         []string           `shamir:"recovery_summary"`
	RequiresServerWideFence *bool              `shamir:"requires_server_wide_fence"`
}

// PlannedOperation is one step of a plan.
type PlannedOperation struct {
	Index                         uint32   `shamir:"operation_index"`
	Kind                          string   `shamir:"operation_kind"`
	Target                        string   `shamir:"target"`
	WorkBound                     *uint64  `shamir:"work_bound"`
	DependentFunctions            []string `shamir:"dependent_functions"`
	AffectedDatabaseRegistrations []string `shamir:"affected_database_registrations"`
}

// MigrationResult is the answer of migration.Apply: what became of the migration.
type MigrationResult struct {
	ProtocolVersion uint16 `shamir:"protocol_version"`
	ID              string `shamir:"migration_id"`
	Ordinal         uint64 `shamir:"ordinal"`
	Checksum        []byte `shamir:"checksum"`
	Status          string `shamir:"status"`
	// AppliedAt is in microseconds since 1970.
	AppliedAt       *uint64 `shamir:"applied_at_unix_micros"`
	FenceGeneration *uint64 `shamir:"fence_generation"`
	Error           string  `shamir:"error,nullzero"`
}
