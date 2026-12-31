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

// authKeyAdded is the internal shape of the enrollment reply.
type authKeyAdded struct {
	Key receipt.AuthKey `shamir:"key"`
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
	"activity_page":    into[receipt.Activities](),
	"shape_stats_page": into[receipt.Shapes](),
	"cancel_outcome":   into[receipt.Cancelled](),
	"status":           into[receipt.Status](),
	"ddl_op_status":    into[receipt.IndexWork](),
	"user_created":     into[receipt.UserCreated](),
	"superuser_set":    into[receipt.Privilege](),
	"replicator_set":   into[receipt.Privilege](),
	"sessions_ended":   into[receipt.SessionsEnded](),
	"auth_keys_listed": into[receipt.AuthKeys](),
	"auth_key_added":   into[authKeyAdded](),
	"read_log":         into[receipt.Log](),
	"read_audit":       into[receipt.Audit](),
	"server_metrics":   into[receipt.Metrics](),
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

// Internal dictionary answers are decoded in the naming layer, not as public receipts.
// Every other administrative answer has a receipt type, which the vectors try by name.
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
