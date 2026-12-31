package shamir

import (
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"slices"
	"testing"

	"github.com/shamir-db/shamir-db-go/internal/named/tree"
	"github.com/shamir-db/shamir-db-go/internal/session/crypto"
	"github.com/shamir-db/shamir-db-go/value"
)

func operationOf(t *testing.T, text string) value.Object {
	t.Helper()
	root, err := tree.Parse([]byte(text))
	if err != nil {
		t.Fatalf("%v\n%s", err, text)
	}
	operation, ok := root.(value.Object)
	if !ok {
		t.Fatalf("%s is no object", text)
	}
	return operation
}

// tagVector is a row of admin_hmac_v2.json: what a tag covers, and the tag.
type tagVector struct {
	Op        string
	Canonical string `json:"canonical_hex"`
	Tag       string `json:"tag_hex"`
}

// Each row of the server is met by an operation as a request has it: the file gives the members
// of the canonical bytes, which have other names and no defaults. A form without a row and a row
// without an operation are both told.
func TestTagsOfTheSharedVectors(t *testing.T) {
	content, err := os.ReadFile("testdata/contract/crates/query/shamir-query-types/test-vectors/admin_hmac_v2.json")
	if err != nil {
		t.Fatal(err)
	}
	var file struct {
		Session   string      `json:"session_id_hex"`
		Vectors   []tagVector `json:"vectors"`
		Resources []tagVector `json:"resource_vectors"`
		Retired   []tagVector `json:"retired_vectors"`
	}
	if err := json.Unmarshal(content, &file); err != nil {
		t.Fatal(err)
	}
	identity, err := hex.DecodeString(file.Session)
	if err != nil || len(identity) != 32 {
		t.Fatalf("%q is no identity of a session: %v", file.Session, err)
	}
	rows := slices.Concat(file.Vectors, file.Resources)
	met := make([]bool, len(rows))
	for _, row := range []struct{ db, operation string }{
		{"", `{"drop_db": "café-db", "cascade": true}`},
		{"café-db", `{"drop_repo": "repo", "if_exists": true}`},
		{"db", `{"drop_table": "items", "repo": "repo", "cascade": true, "if_exists": true}`},
		{"db", `{"drop_index": "idx_name", "table": "items", "repo": "repo", "if_exists": true}`},
		{"", `{"drop_user": "alice", "if_exists": false}`},
		{"", `{"grant_role": "admin", "user": "alice"}`},
		{"", `{"revoke_role": "reader", "user": "bob"}`},
		{"", `{"chmod": {"database": "café-db"}, "mode": 493}`},
		{"", `{"chmod": {"compiler": true}, "mode": 493}`},
		{"", `{"chown": {"table": ["db", "repo", "items"]}, "owner": {"$u64": "9007199254740993"}}`},
		{"", `{"chgrp": {"function_namespace": true}, "group": null}`},
		{"", `{"create_user": "zoë", "roles": ["reader", "writer"]}`},
		{"db", `{"set_retention": "events", "repo": "repo", "retention": {"max_age_secs": 604800, "min_count": 0}}`},
		{"db", `{"purge_history": "events", "repo": "repo", "scope": {"older_than": {"timestamp": {"$u64": "9007199254740995"}}}}`},
		{"", `{"create_group": ""}`},
		{"", `{"drop_group": {"name": "operators"}, "if_exists": true}`},
		{"", `{"rename_group": {"id": {"$u64": "9007199254740997"}}, "to": "operators-renamed"}`},
		{"", `{"add_group_member": {"name": "operators"}, "user": {"$u64": "9007199254740993"}}`},
		{"", `{"remove_group_member": {"id": {"$u64": "9007199254740999"}}, "user": 42}`},
		{"", `{"create_function": "greet", "net_grants": ["api.example"], "source": "return 'héllo';"}`},
		{"", `{"op": "set_superuser", "user": "alice", "on": true}`},
		{"", `{"op": "set_replicator", "user": "replicator", "on": false}`},
		{"", `{"op": "create_scram_user", "name": "scram-user", "roles": []}`},
		{"", `{"drop_function": "math.add", "if_exists": true}`},
		{"", `{"drop_validator": "valid_email"}`},
		{"", `{"create_validator": "valid_email", "replace": true, "source": "return true;"}`},
		{"", `{"drop_replication_profile": "profile-a"}`},
		{"", `{"drop_publication": "publication-a"}`},
		{"", `{"drop_subscription": "subscription-a"}`},
		{"", `{"op": "kick_sessions", "user": "alice", "session": {"$u64": "9007199254740993"}}`},
	} {
		operation := operationOf(t, row.operation)
		bytes, err := canonicalOperation(row.db, operation)
		if err != nil {
			t.Errorf("%s: %v", row.operation, err)
			continue
		}
		want := tagVector{(&canonical{operation: operation}).name(), hex.EncodeToString(bytes), tagOf(identity, bytes)}
		if at := slices.Index(rows, want); at >= 0 {
			met[at] = true
		} else {
			t.Errorf("%s: there is no row %+v", row.operation, want)
		}
	}
	for at, row := range rows {
		if !met[at] {
			t.Errorf("no operation gives the row %+v", row)
		}
	}
	for name := range canonicalForms {
		if !slices.ContainsFunc(rows, func(row tagVector) bool { return row.Op == name }) {
			t.Errorf("no row has %s", name)
		}
	}
	for _, retired := range file.Retired {
		if _, known := canonicalForms[retired.Op]; known {
			t.Errorf("%s is retired, and has a form", retired.Op)
		}
	}
}

// Forms without a shared vector, by the layout of src/security/hmac.rs.
func TestCanonicalBytes(t *testing.T) {
	const word = "00000001"
	for operation, want := range map[string]string{
		`{"chmod": {"store": ["d", "r"]}, "mode": 1}`:                           "000b" + "01" + word + "64" + word + "72" + "0001",
		`{"chmod": {"function": "f"}, "mode": 65535}`:                           "000b" + "03" + word + "66" + "ffff",
		`{"chmod": {"function_folder": ["a", "b"]}, "mode": 0}`:                 "000b" + "04" + "00000002" + word + "61" + word + "62" + "0000",
		`{"chgrp": {"database": "d"}, "group": 7}`:                              "000d" + "00" + word + "64" + "01" + "0000000000000007",
		`{"purge_history": "t", "scope": {"older_than_age": {"age_secs": 60}}}`: "0010" + word + "44" + "00000004" + "6d61696e" + word + "74" + "01" + "000000000000003c",
		`{"drop_subscription": "s", "confirm_quarantine": true}`:                "001f" + word + "73" + "01",
		`{"drop_subscription": "s", "confirm_quarantine": false}`:               "001f" + word + "73",
		`{"create_user": "u", "roles": [], "database": "d"}`:                    "000e" + word + "75" + "00000000" + "01" + word + "64",
		`{"op": "kick_sessions", "user": "u"}`:                                  "0024" + word + "75" + "00",
		`{"drop_table": "t", "hmac": "confirm"}`:                                "0003" + word + "44" + "00000004" + "6d61696e" + word + "74" + "00" + "00",
	} {
		got, err := canonicalOperation("D", operationOf(t, operation))
		if err != nil || hex.EncodeToString(got) != hex.EncodeToString([]byte(tagDomain))+want {
			t.Errorf("%s: got %x, %v", operation, got, err)
		}
	}
	// A function with its code: what is large stands there as a hash.
	source, code := crypto.SHA256([]byte("s")), crypto.SHA256([]byte("w"))
	want := append([]byte(tagDomain), 0, 0x16)
	text := func(text string) { want = append(binary.BigEndian.AppendUint32(want, uint32(len(text))), text...) }
	text("f")
	want = append(want, 1)
	text("definer")
	want = append(want, 1)
	text("public")
	want = append(want, 0, 0, 0, 1)
	text("KEY")
	want = append(want, 0, 0, 0, 0, 1)
	want = append(append(want, source[:]...), 1)
	want = append(want, code[:]...)
	text("wasm")
	text("speed")
	got, err := canonicalOperation("D", operationOf(t, `{
		"create_function": "f", "replace": true, "security": "definer", "visibility": "public", "secret_grants": ["KEY"],
		"source": "s", "wasm": "w", "optimize": "speed"
	}`))
	if err != nil || string(got) != string(want) {
		t.Errorf("got  %x, %v\nwant %x", got, err, want)
	}
}

// What has no canonical form is not sent with a tag that covers something else.
func TestOperationsWithoutACanonicalForm(t *testing.T) {
	for _, operation := range []string{
		`{"from": "t"}`, `{}`, `{"op": "ping"}`,
		`{"drop_db": 5}`,
		`{"chmod": {"database": "d"}, "mode": 65536}`,
		`{"chmod": {"database": "d"}}`,
		`{"chmod": {"view": "d"}, "mode": 1}`,
		`{"chmod": "d", "mode": 1}`,
		`{"chown": {"database": "d"}, "owner": -1}`,
		`{"create_user": "u", "roles": "admin"}`,
		`{"create_user": "u", "roles": [1]}`,
		`{"purge_history": "t", "scope": {"all": true}}`,
		`{"purge_history": "t", "scope": {"older_than": {}}}`,
		`{"create_function": "f", "source": 5}`,
	} {
		if got, err := canonicalOperation("d", operationOf(t, operation)); !errors.Is(err, errUnconfirmable) {
			t.Errorf("%s: got %x, %v", operation, got, err)
		}
	}
}
