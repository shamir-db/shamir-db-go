package receipt

import "time"

// Table is the answer of DescribeTable.
type Table struct {
	Name          string      `shamir:"describe_table"`
	Repo          string      `shamir:"repo"`
	Schema        []Rule      `shamir:"schema"`
	SchemaVersion uint64      `shamir:"schema_version"`
	Indexes       []Index     `shamir:"indexes"`
	Validators    []Binding   `shamir:"validators"`
	Retention     *Retention  `shamir:"retention"`
	Buffer        *BufferSize `shamir:"buffer"`
	Owner         string      `shamir:"owner,nullzero"`
	Group         string      `shamir:"group,nullzero"`
	Mode          *uint32     `shamir:"mode"`
}

// Schema is the answer of GetTableSchema.
type Schema struct {
	Table         string `shamir:"get_table_schema"`
	Repo          string `shamir:"repo"`
	Rules         []Rule `shamir:"schema"`
	SchemaVersion uint64 `shamir:"schema_version"`
}

// SchemaChange is the answer of an operation that changes the schema of a table. The version
// is what the next change expects.
type SchemaChange struct {
	SchemaVersion uint64 `shamir:"schema_version"`
	OK            *bool  `shamir:"ok"`
	// Removed is false when there was no such rule.
	Removed *bool          `shamir:"removed"`
	Repo    string         `shamir:"repo,nullzero"`
	Rest    map[string]any `shamir:",rest"`
}

// Rule is what the schema of a table says about one field.
type Rule struct {
	Path       []string `shamir:"path"`
	Type       string   `shamir:"type"`
	KeysetSafe bool     `shamir:"keyset_safe"`
	Required   *bool    `shamir:"required"`
	Nullable   *bool    `shamir:"nullable"`
	Unsigned   *bool    `shamir:"unsigned"`
	// Min and Max are an int64 or a float64.
	Min       any     `shamir:"min"`
	Max       any     `shamir:"max"`
	Length    *uint64 `shamir:"len"`
	MaxLength *uint64 `shamir:"max_len"`
	MinLength *uint64 `shamir:"min_len"`
	OneOf     []any   `shamir:"one_of"`
	// Default is a value, or an expression as NAMED_FORM.md writes it. HasDefault distinguishes
	// an absent default from an explicit null default.
	Default    any         `shamir:"default"`
	HasDefault bool        `shamir:"-"`
	ArrayOf    string      `shamir:"array_of"`
	Scalar     string      `shamir:"scalar"`
	Format     string      `shamir:"format"`
	Compare    *Comparison `shamir:"compare"`
	ForeignKey *ForeignKey `shamir:"foreign_key"`
	Unique     *bool       `shamir:"unique"`
	AutoNow    bool        `shamir:"auto_now"`
	AutoNowAdd bool        `shamir:"auto_now_add"`
}

// Comparison compares a field with another one of the same record.
type Comparison struct {
	Other []string `shamir:"other"`
	Op    string   `shamir:"op"`
}

// ForeignKey is the record of another table that a field names.
type ForeignKey struct {
	Table    string `shamir:"ref_table"`
	Field    string `shamir:"ref_field"`
	OnDelete string `shamir:"on_delete"`
	OnUpdate string `shamir:"on_update"`
}

// Index is one index of a table.
type Index struct {
	Name   string `shamir:"name"`
	Unique bool   `shamir:"unique"`
	Kind   string `shamir:"kind,nullzero"`
}

// Indexes is the answer of ListIndexes.
type Indexes struct {
	Table   string  `shamir:"table"`
	Repo    string  `shamir:"repo"`
	Indexes []Index `shamir:"indexes"`
}

// Binding is a validator of a table.
type Binding struct {
	ValidatorID string `shamir:"validator_id"`
	Priority    uint16 `shamir:"priority"`
}

// Bindings is the answer of ListValidatorsOf.
type Bindings struct {
	Table      string    `shamir:"table"`
	Validators []Binding `shamir:"validators"`
}

// Retention is how many old versions a table keeps; nil is no limit. MaxAge is a time.Duration
// decoded from seconds, saturating at time.Duration's maximum if it is too large.
type Retention struct {
	MaxAge   *time.Duration `shamir:"max_age_secs"`
	MaxCount *uint64        `shamir:"max_count"`
	MinCount *uint64        `shamir:"min_count"`
}

// BufferSize is the size of the buffer of a table. TTL is a time.Duration decoded from
// milliseconds, saturating at time.Duration's maximum if it is too large.
type BufferSize struct {
	MaxBytes   uint64         `shamir:"max_bytes"`
	MaxEntries uint64         `shamir:"max_entries"`
	TTL        *time.Duration `shamir:"ttl_ms"`
}

// Buffer is the answer of an operation on the buffer of a table. Config is nil when the
// table has none of its own.
type Buffer struct {
	Repo   string         `shamir:"repo"`
	Config *BufferSize    `shamir:"config"`
	Rest   map[string]any `shamir:",rest"`
}
