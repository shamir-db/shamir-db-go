package replies_test

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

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
	"interner_touch":         into[receipt.Names](),
	"interner_dump":          into[receipt.Names](),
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
