package replies_test

import (
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	shamir "github.com/shamir-db/shamir-db-go"
	"github.com/shamir-db/shamir-db-go/internal/ids/naming"
	"github.com/shamir-db/shamir-db-go/internal/named"
	"github.com/shamir-db/shamir-db-go/receipt"
)

// receiver is the type of package receipt for an answer.
type receiver struct {
	typ    reflect.Type
	decode func(shamir.Answer) error
}

func into[T any]() receiver {
	return receiver{reflect.TypeFor[T](), func(from shamir.Answer) error {
		_, err := shamir.Decode[T](from)
		return err
	}}
}

// changes have an answer that only says whether something was there.
var changes = strings.Fields(`create_db drop_db rename_db create_repo drop_repo rename_repo create_table drop_table
	rename_table create_index drop_index rename_index create_user drop_user grant_role revoke_role drop_group
	rename_group add_group_member remove_group_member drop_validator rename_validator bind_validator
	unbind_validator create_function drop_function rename_function rename_function_folder alter_function
	create_replication_profile drop_replication_profile create_publication drop_publication create_subscription
	drop_subscription alter_subscription set_retention purge_history cancel_journal_hold`)

// Dictionary receipts are internal to naming and have no public receipt type.
type dictionaryTouchReceipt struct {
	Repo        string  `shamir:"interner_touch"`
	Incarnation []byte  `shamir:"incarnation"`
	Epoch       int64   `shamir:"epoch"`
	Mappings    [][]any `shamir:"mappings"`
}

type dictionaryDumpReceipt struct {
	Repo        string  `shamir:"interner_dump"`
	Incarnation []byte  `shamir:"incarnation"`
	Epoch       int64   `shamir:"epoch"`
	Entries     [][]any `shamir:"entries"`
}

// receivers are found by the name of the operation, and what it lists or asks.
var receivers = map[string]receiver{
	"create_group":           into[receipt.Group](),
	"create_validator":       into[receipt.Validator](),
	"create_function_folder": into[receipt.FunctionFolder](),
	"export_function":        into[receipt.FunctionCode](),
	"check_function":         into[receipt.FunctionCheck](),
	"describe_function":      into[receipt.Function](),
	"list_journal_holds":     into[receipt.JournalHolds](),
	"list databases":         into[receipt.Databases](),
	"list repos":             into[receipt.Repos](),
	"list tables":            into[receipt.Tables](),
	"list users":             into[receipt.Users](),
	"list functions":         into[receipt.Functions](),
	"list function_folders":  into[receipt.FunctionFolders](),
	"list indexes":           into[receipt.Indexes](),
	"list validators":        into[receipt.Validators](),
	"list_validators":        into[receipt.Bindings](),
	"describe_table":         into[receipt.Table](),
	"get_table_schema":       into[receipt.Schema](),
	"set_table_schema":       into[receipt.SchemaChange](),
	"add_schema_rule":        into[receipt.SchemaChange](),
	"remove_schema_rule":     into[receipt.SchemaChange](),
	"set_buffer_config":      into[receipt.Buffer](),
	"replication_status":     into[receipt.Replication](),
	"list_subscriptions":     into[receipt.Subscriptions](),
	"list_publications":      into[receipt.Publications](),
	"interner_touch":         into[dictionaryTouchReceipt](),
	"interner_dump":          into[dictionaryDumpReceipt](),
	"changes_since":          into[receipt.Changes](),
	"describe_repo":          into[receipt.Repo](),
	"alter_repo":             into[receipt.RepoChange](),
	"access_tree":            into[receipt.AccessTree](),
	"chmod":                  into[receipt.Rights](),
	"chown":                  into[receipt.Rights](),
	"chgrp":                  into[receipt.Rights](),
	"start_backup":           into[receipt.BackupStarted](),
	"backup_status":          into[receipt.BackupState](),
	"cancel_backup":          into[receipt.BackupCancelled](),
	"start_export":           into[receipt.ExportStarted](),
	"export_status":          into[receipt.Export](),
	"cancel_export":          into[receipt.ExportCancelled](),

	"application_schema application_schema_status":          into[receipt.MigrationStatus](),
	"application_schema application_schema_plan":            into[receipt.MigrationPlan](),
	"application_schema apply_application_schema_migration": into[receipt.MigrationResult](),
}

// rootReceivers are found by the kind of the reply.
var rootReceivers = map[string]receiver{
	"activity_page":                 into[receipt.Activities](),
	"shape_stats_page":              into[receipt.Shapes](),
	"cancel_outcome":                into[receipt.Cancelled](),
	"status":                        into[receipt.Status](),
	"ddl_op_status":                 into[receipt.IndexWork](),
	"user_created":                  into[receipt.UserCreated](),
	"superuser_set":                 into[receipt.Privilege](),
	"replicator_set":                into[receipt.Privilege](),
	"sessions_ended":                into[receipt.SessionsEnded](),
	"auth_keys_listed":              into[receipt.AuthKeys](),
	"auth_key_added":                into[receipt.AuthKeyAdded](),
	"auth_key_enrollment_challenge": into[receipt.AuthKeyEnrollmentChallenge](),
	"auth_key_revoked":              into[receipt.AuthKeyRevoked](),
	"repl":                          into[receipt.ReplResponse](),
	"read_log":                      into[receipt.Log](),
	"read_audit":                    into[receipt.Audit](),
	"server_metrics":                into[receipt.Metrics](),
}

// data are operations whose records are rows.
var data = strings.Fields("from insert_into update set delete_from call batch for_each")

func receiverOf(op named.Operation) (receiver, bool) {
	name := op.Name
	if name == "list" || name == "application_schema" {
		name += " " + op.Detail
	}
	if slices.Contains(changes, name) {
		return into[receipt.Change](), true
	}
	found, known := receivers[name]
	return found, known
}

// Replication replies use a tagged nested wire enum. The shared named corpus currently has
// only ReplResponse::Error, so these encoded fixtures exercise the real Hello and Pull layouts.
func TestReplicationReceiptsDecodeWireFixtures(t *testing.T) {
	vectors := readCorpus(t)
	requestPlan := func(name string) *naming.Plan {
		t.Helper()
		at := slices.IndexFunc(vectors.Vectors, func(r row) bool { return r.Kind == "request" && r.Name == name })
		if at < 0 {
			t.Fatalf("no %q request fixture", name)
		}
		return plan(t, string(vectors.Vectors[at].Named))
	}
	decodeReply := func(p *naming.Plan, wire any) *shamir.Reply {
		t.Helper()
		opened, err := p.Open(encode(t, wire))
		if err != nil {
			t.Fatal(err)
		}
		decoded, err := opened.Named(known, naming.Values, true)
		if err != nil {
			t.Fatal(err)
		}
		return &shamir.Reply{Kind: decoded.Kind, Members: decoded.Members}
	}

	lineage := []byte{0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15}
	tableIncarnation := []byte{15, 14, 13, 12, 11, 10, 9, 8, 7, 6, 5, 4, 3, 2, 1, 0}
	lineageWire := list(0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15)
	tableIncarnationWire := list(15, 14, 13, 12, 11, 10, 9, 8, 7, 6, 5, 4, 3, 2, 1, 0)
	publication := m(0, "news", 1, list(m(0, "app", 1, "main", 2, "users")))
	helloWire := m(19, m(0, m(0, 11, 1, list(m(
		0, "app", 1, "main", 2, 42, 3, 3, 4, lineageWire, 5, 7,
		8, "schema-main", 9, 10, 10, list(publication), 11, list(m(0, "users", 1, tableIncarnationWire)),
	)))))
	hello, err := shamir.Decode[receipt.ReplHello](decodeReply(requestPlan("repl hello"), helloWire))
	if err != nil {
		t.Fatal(err)
	}
	if hello.Variant != "hello" || hello.LeaderEpoch != 11 || len(hello.Repos) != 1 {
		t.Fatalf("hello envelope: %#v", hello)
	}
	repo := hello.Repos[0]
	if repo.Database != "app" || repo.Repo != "main" || repo.CurrentVersion != 42 || repo.JournalFloor != 3 ||
		!slices.Equal(repo.RepoLineageID, lineage) || repo.HistoryEpoch == nil || *repo.HistoryEpoch != 7 ||
		repo.SchemaDigest != "schema-main" || repo.SettledVersion == nil || *repo.SettledVersion != 10 ||
		len(repo.Publications) != 1 || repo.Publications[0].Name != "news" || len(repo.Publications[0].Scopes) != 1 ||
		repo.Publications[0].Scopes[0] != (receipt.Scope{Database: "app", Repo: "main", Table: "users"}) ||
		len(repo.Tables) != 1 || repo.Tables[0].Table != "users" ||
		!slices.Equal(repo.Tables[0].Incarnation, tableIncarnation) {
		t.Fatalf("hello repository: %#v", repo)
	}

	events := []byte{0x91, 0x01, 0xc4, 0x02}
	pullWire := m(19, m(1, m(
		0, 13, 1, events, 2, 20, 3, 27, 4, lineageWire, 5, 4, 6, 21, 7, 24, 8, "schema-main",
	)))
	pull, err := shamir.Decode[receipt.ReplPull](decodeReply(requestPlan("repl pull"), pullWire))
	if err != nil {
		t.Fatal(err)
	}
	if pull.Variant != "pull" || pull.LeaderEpoch != 13 || !slices.Equal(pull.Events, events) ||
		pull.GapAt == nil || *pull.GapAt != 20 || pull.CurrentVersion != 27 ||
		!slices.Equal(pull.RepoLineageID, lineage) || pull.HistoryEpoch == nil || *pull.HistoryEpoch != 4 ||
		pull.GapFirst == nil || *pull.GapFirst != 21 || pull.GapThrough == nil || *pull.GapThrough != 24 ||
		pull.SchemaDigest != "schema-main" {
		t.Fatalf("pull: %#v", pull)
	}
}

// The status root matches the Rust fixture in states.rs, including its NonZeroText durability
// values, and decodes the same from named JSON and the corresponding MessagePack response.
func TestNamedStatusDurabilityMatchesRustWireFixture(t *testing.T) {
	const requestText = `{"op":"status"}`
	const statusText = `{
		"kind": "status",
		"status": {
			"server_version": "1",
			"format_epoch": 2,
			"stamp_outcome": "created",
			"uptime_ms": 3,
			"role": "unknown",
			"node_id": null,
			"replication": [
				{"db":"app","repo":"main","gap_versions_merged":1,"age":null,"receipt_age_ns":null}
			],
			"repositories": [{
				"db":"app",
				"repo":"main",
				"effective": {
					"wal_commit":"synced",
					"wal_retention_max_bytes":4096,
					"on_wal_retention_exceeded":"declare_gap",
					"replication_serve":"durable",
					"changelog_retention_max_age_secs":60,
					"changelog_retention_max_bytes":{"$u64":"18446744073709551615"}
				},
				"stored":{"wal_commit":"synced"},
				"wal": {
					"backend_mem":true,"watermark_w":1,"recoverable_through":1,"pending_versions":0,
					"first_pending_version":null,"first_pending_age_ns":null,"sync_now_calls":0,
					"sync_rounds":0,"sync_coalesced":0,"sync_errors":0,"sync_duration_ns":0
				}
			}]
		}
	}`

	parsed, err := shamir.ParseNamedReply([]byte(statusText), shamir.NamedJSON(requestText))
	if err != nil {
		t.Fatalf("ParseNamedReply status fixture: %v", err)
	}
	got, err := shamir.Decode[receipt.Status](parsed)
	if err != nil {
		t.Fatalf("Decode parsed status: %v", err)
	}

	wireStatus := m(26, m(0, m(
		0, "1", 1, 2, 2, 0, 3, 3, 4, 1, 5, nil,
		6, list(m(0, "app", 1, "main", 2, 1, 3, nil, 4, nil)),
		7, list(m(
			0, "app", 1, "main",
			2, m(0, 1, 1, "4096", 2, 1, 3, 0, 4, "60", 5, "18446744073709551615"),
			3, m(0, 1),
			4, m(0, true, 1, 1, 2, 1, 3, 0, 4, nil, 5, nil, 6, 0, 7, 0, 8, 0, 9, 0, 10, 0),
		)),
	)))
	opened, err := plan(t, requestText).Open(encode(t, wireStatus))
	if err != nil {
		t.Fatalf("open encoded status: %v", err)
	}
	decoded, err := opened.Named(known, naming.Values, true)
	if err != nil {
		t.Fatalf("decode encoded status values: %v", err)
	}
	fromWire, err := shamir.Decode[receipt.Status](&shamir.Reply{Kind: decoded.Kind, Members: decoded.Members})
	if err != nil {
		t.Fatalf("Decode wire status: %v", err)
	}
	if !reflect.DeepEqual(got, fromWire) {
		t.Fatalf("status from named JSON differs from encoded wire: parsed=%+v wire=%+v", got, fromWire)
	}
	if len(got.Status.Repositories) != 1 {
		t.Fatalf("status repositories = %+v, want one repository", got.Status.Repositories)
	}
	effective := got.Status.Repositories[0].Effective
	if effective.ChangelogRetentionMaxAge == nil || *effective.ChangelogRetentionMaxAge != 60*time.Second ||
		effective.WALRetentionMaxBytes == nil || *effective.WALRetentionMaxBytes != 4096 ||
		effective.ChangelogRetentionMaxBytes == nil || *effective.ChangelogRetentionMaxBytes != ^uint64(0) {
		t.Errorf("effective durability = %+v; want 60s changelog age, 4096 WAL bytes, and max uint64 changelog bytes", effective)
	}

	controlText := strings.Replace(statusText,
		`"changelog_retention_max_age_secs":60`, `"changelog_retention_max_age_secs":{"$i64":"60"}`, 1)
	control, err := shamir.ParseNamedReply([]byte(controlText), shamir.NamedJSON(requestText))
	if err != nil {
		t.Fatalf("ParseNamedReply valid $i64 control: %v", err)
	}
	controlStatus, err := shamir.Decode[receipt.Status](control)
	if err != nil || len(controlStatus.Status.Repositories) != 1 ||
		controlStatus.Status.Repositories[0].Effective.ChangelogRetentionMaxAge == nil ||
		*controlStatus.Status.Repositories[0].Effective.ChangelogRetentionMaxAge != 60*time.Second {
		t.Fatalf("Decode valid $i64 retention control = %+v, %v; want 60s", controlStatus, err)
	}

	const agePlace = "$.status.repositories[0].effective.changelog_retention_max_age_secs"
	for _, test := range []struct {
		name  string
		value string
	}{
		{"zero", `0`},
		{"tagged zero", `{"$u64":"0"}`},
		{"negative", `{"$i64":"-1"}`},
		{"overflow", `18446744073709551616`},
		{"tagged overflow", `{"$u64":"18446744073709551616"}`},
		{"decimal string", `"60"`},
	} {
		t.Run(test.name, func(t *testing.T) {
			badText := strings.Replace(statusText,
				`"changelog_retention_max_age_secs":60`, `"changelog_retention_max_age_secs":`+test.value, 1)
			badReply, err := shamir.ParseNamedReply([]byte(badText), shamir.NamedJSON(requestText))
			var failure *shamir.Error
			if badReply != nil || !errors.As(err, &failure) || !errors.Is(err, shamir.ErrProtocol) {
				t.Fatalf("ParseNamedReply = %+v, %v; want ErrProtocol", badReply, err)
			}
			if failure.Place != agePlace {
				t.Errorf("protocol place = %q, want %q", failure.Place, agePlace)
			}
		})
	}
}

// ParseNamedReply preserves the nanosecond wire times shared by activity and login-key replies,
// and decodes the enrollment challenge expiry through the same timestamp path.
func TestNamedReplyActivityLoginKeyAndChallengeTimes(t *testing.T) {
	vectors := readCorpus(t)
	requestFor := func(name string) shamir.Request {
		t.Helper()
		at := slices.IndexFunc(vectors.Vectors, func(r row) bool { return r.Kind == "request" && r.Name == name })
		if at < 0 {
			t.Fatalf("no %q request fixture", name)
		}
		return shamir.NamedJSON(string(vectors.Vectors[at].Named))
	}
	replyFor := func(name string) row {
		t.Helper()
		at := slices.IndexFunc(vectors.Vectors, func(r row) bool { return r.Kind == "reply" && r.Name == name })
		if at < 0 {
			t.Fatalf("no %q reply fixture", name)
		}
		return vectors.Vectors[at]
	}
	bothReplies := func(fixture row) (*shamir.Reply, *shamir.Reply) {
		t.Helper()
		parsed, err := shamir.ParseNamedReply(fixture.Named, requestFor(fixture.Request))
		if err != nil {
			t.Fatalf("ParseNamedReply %s: %v", fixture.Name, err)
		}
		p, names, body, err := vectors.plan(fixture)
		if err != nil {
			t.Fatal(err)
		}
		opened, err := p.Open(body)
		if err != nil {
			t.Fatal(err)
		}
		decoded, err := opened.Named(names, naming.Values, true)
		if err != nil {
			t.Fatal(err)
		}
		return parsed, &shamir.Reply{Kind: decoded.Kind, Members: decoded.Members}
	}

	activityParsed, activityWire := bothReplies(replyFor("dbresponse-activity-page-session-row"))
	activity, err := shamir.Decode[receipt.Activities](activityParsed)
	if err != nil || len(activity.Page.Rows) != 1 {
		t.Fatalf("parsed activity page = %+v, %v", activity, err)
	}
	activityFromWire, err := shamir.Decode[receipt.Activities](activityWire)
	if err != nil || len(activityFromWire.Page.Rows) != 1 {
		t.Fatalf("wire activity page = %+v, %v", activityFromWire, err)
	}
	activityTime := activity.Page.Rows[0].CreatedAt
	wireActivityTime := activityFromWire.Page.Rows[0].CreatedAt
	if activityTime.IsZero() || wireActivityTime.IsZero() || activityTime.Location() != time.UTC || wireActivityTime.Location() != time.UTC ||
		!activityTime.Equal(wireActivityTime) || activity.Page.Rows[0].Idle != 3*time.Nanosecond || activity.Page.Rows[0].Idle != activityFromWire.Page.Rows[0].Idle {
		t.Errorf("activity parsed=%+v wire=%+v; want matching nonzero UTC time and idle duration", activity.Page.Rows[0], activityFromWire.Page.Rows[0])
	}

	keysParsed, keysWire := bothReplies(replyFor("dbresponse-auth-keys-listed"))
	keys, err := shamir.Decode[receipt.AuthKeys](keysParsed)
	if err != nil || len(keys.Keys) != 2 {
		t.Fatalf("parsed login keys = %+v, %v", keys, err)
	}
	keysFromWire, err := shamir.Decode[receipt.AuthKeys](keysWire)
	if err != nil || len(keysFromWire.Keys) != 2 {
		t.Fatalf("wire login keys = %+v, %v", keysFromWire, err)
	}
	for i := range keys.Keys {
		parsedKey, wireKey := keys.Keys[i], keysFromWire.Keys[i]
		if parsedKey.CreatedAt.IsZero() || wireKey.CreatedAt.IsZero() || parsedKey.CreatedAt.Location() != time.UTC ||
			!parsedKey.CreatedAt.Equal(wireKey.CreatedAt) || (parsedKey.RevokedAt == nil) != (wireKey.RevokedAt == nil) {
			t.Errorf("login key %d parsed=%+v wire=%+v; want matching nonzero UTC creation times and matching revocation presence", i, parsedKey, wireKey)
			continue
		}
		if parsedKey.RevokedAt != nil && (!parsedKey.RevokedAt.Equal(*wireKey.RevokedAt) || wireKey.RevokedAt.Location() != time.UTC) {
			t.Errorf("login key %d revocation time parsed=%v wire=%v; want matching UTC wire times", i, parsedKey.RevokedAt, wireKey.RevokedAt)
		}
	}

	challengeType := reflect.TypeFor[receipt.AuthKeyEnrollmentChallenge]()
	expiresAt, found := challengeType.FieldByName("ExpiresAt")
	if !found || expiresAt.Type != reflect.TypeFor[time.Time]() || expiresAt.Tag.Get("shamir") != "expires_at_ns" {
		t.Fatalf("challenge expiry field = %#v, found %t; want time.Time tagged expires_at_ns", expiresAt, found)
	}
	challengeReply, _ := bothReplies(replyFor("dbresponse-auth-key-enrollment-challenge"))
	challenge, err := shamir.Decode[receipt.AuthKeyEnrollmentChallenge](challengeReply)
	wantExpiry := time.Unix(0, 5000).UTC()
	if err != nil || !challenge.ExpiresAt.Equal(wantExpiry) || challenge.ExpiresAt.Location() != time.UTC {
		t.Errorf("enrollment challenge expiry = %v, %v; want UTC %v", challenge.ExpiresAt, err, wantExpiry)
	}
}

// Every administrative answer of the shared vectors has a type that takes it, and a type
// without a Rest has a field for each member.
func TestReceiptsTakeEveryAnswer(t *testing.T) {
	vectors := readCorpus(t)
	used := map[string]struct{}{}
	take := func(name string, into receiver, from shamir.Answer, members map[string]any) {
		used[into.typ.Name()] = struct{}{}
		if err := into.decode(from); err != nil {
			t.Errorf("%s: %v", name, err)
		}
		if lost := lost(into.typ, members, ""); len(lost) > 0 {
			t.Errorf("%s: %s has no field for %q", name, into.typ, lost)
		}
	}
	for _, r := range vectors.replies() {
		plan, names, body, err := vectors.plan(r)
		if err != nil {
			t.Fatalf("%s: %v", r.Name, err)
		}
		opened, err := plan.Open(body)
		if err != nil {
			t.Fatalf("%s: %v", r.Name, err)
		}
		reply, err := opened.Named(names, naming.Values, true)
		if err != nil {
			t.Fatalf("%s: %v", r.Name, err)
		}
		if into, known := rootReceivers[reply.Kind]; known {
			take(r.Name, into, &shamir.Reply{Kind: reply.Kind, Members: reply.Members}, reply.Members)
		}
		response, _ := reply.Members["response"].(map[string]any)
		results, _ := response["results"].(map[string]any)
		for _, op := range vectors.operations(t, r) {
			result, _ := results[op.Alias].(map[string]any)
			records, _ := result["records"].([]naming.Record)
			if len(records) == 0 || slices.Contains(data, op.Name) {
				continue
			}
			into, known := receiverOf(op)
			if !known {
				t.Errorf("%s: %s %s has no receipt", r.Name, op.Name, op.Detail)
				continue
			}
			members := records[0].Fields
			if op.Name == "create_function_folder" {
				// The rows have a made-up text for each member; the server gives two lists.
				members = map[string]any{"created_function_folder": []any{"a", "b"}, "created": []any{"b"}}
			}
			take(r.Name, into, &shamir.Result{Receipt: members}, members)
			switch op.Name {
			case "interner_touch":
				got, err := shamir.Decode[dictionaryTouchReceipt](&shamir.Result{Receipt: members})
				want := dictionaryTouchReceipt{
					Repo: "main", Incarnation: []byte{0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15},
					Epoch: 3, Mappings: [][]any{{"age", int64(5)}},
				}
				if err != nil || !reflect.DeepEqual(got, want) {
					t.Errorf("%s: dictionary touch receipt is %+v, %v; want %+v", r.Name, got, err, want)
				}
			case "interner_dump":
				got, err := shamir.Decode[dictionaryDumpReceipt](&shamir.Result{Receipt: members})
				want := dictionaryDumpReceipt{
					Repo: "main", Incarnation: []byte{0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15},
					Epoch: 2, Entries: [][]any{{int64(1), "id"}, {int64(2), "name"}},
				}
				if err != nil || !reflect.DeepEqual(got, want) {
					t.Errorf("%s: dictionary dump receipt is %+v, %v; want %+v", r.Name, got, err, want)
				}
			}
		}
	}
	for _, receivers := range []map[string]receiver{receivers, rootReceivers} {
		for name, into := range receivers {
			if _, tried := used[into.typ.Name()]; !tried {
				t.Errorf("%s: no row has an answer for %s", name, into.typ)
			}
		}
	}
}

func (c *corpus) operations(t *testing.T, r row) []named.Operation {
	t.Helper()
	at := slices.IndexFunc(c.Vectors, func(other row) bool { return other.Kind == "request" && other.Name == r.Request })
	request, err := named.Parse(c.Vectors[at].Named)
	if err != nil {
		t.Fatalf("%s: %v", r.Request, err)
	}
	return request.Operations()
}

// lost are the members that a type passes over without a word.
func lost(typ reflect.Type, v any, at string) (names []string) {
	for typ.Kind() == reflect.Pointer {
		typ = typ.Elem()
	}
	switch v := v.(type) {
	case []any:
		if typ.Kind() != reflect.Slice {
			return nil
		}
		for i, item := range v {
			names = append(names, lost(typ.Elem(), item, fmt.Sprintf("%s[%d]", at, i))...)
		}
	case map[string]any:
		if typ.Kind() != reflect.Struct {
			return nil
		}
		fields := map[string]reflect.Type{}
		rest := collect(typ, fields)
		for name, inner := range v {
			if name == "age" && inner == nil && typ == reflect.TypeFor[receipt.ReplicationStatus]() {
				continue
			}
			if field, known := fields[name]; known {
				names = append(names, lost(field, inner, at+"."+name)...)
			} else if !rest {
				names = append(names, at+"."+name)
			}
		}
	}
	return names
}

// collect gives the types of the members of a struct, and whether it keeps the rest.
func collect(typ reflect.Type, fields map[string]reflect.Type) (rest bool) {
	for i := range typ.NumField() {
		field := typ.Field(i)
		name, option, _ := strings.Cut(field.Tag.Get("shamir"), ",")
		switch {
		case field.Anonymous && name == "":
			rest = collect(field.Type, fields) || rest
		case option == "rest":
			rest = true
		default:
			fields[name] = field.Type
		}
	}
	return rest
}
