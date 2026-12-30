package shamir

import (
	"encoding/binary"
	"encoding/hex"
	"errors"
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

// The rows are those of test-vectors/admin_hmac_v2.json of the crate shamir-query-types: the
// members of an operation, here as a request has them, and the tag in the session whose
// identity is 00 01 02 to 1f.
func TestTagsOfTheSharedVectors(t *testing.T) {
	identity := make([]byte, 32)
	for i := range identity {
		identity[i] = byte(i)
	}
	tried := map[string]struct{}{}
	for _, row := range []struct{ db, operation, tag string }{
		{"", `{"drop_db": "café-db", "cascade": true}`, "ca2e0d52c21889c8604d0a0aa36d2be33a05598577133fee763bf238aed4476b"},
		{"café-db", `{"drop_repo": "repo", "if_exists": true}`, "5bf85d55f78aa5dec0907f636b9c97021b68fba57c67bb25de69350112cb930d"},
		{"db", `{"drop_table": "items", "repo": "repo", "cascade": true, "if_exists": true}`, "ca9456085c8e7c44c6deaa433d5aa9988cb6ceeb5ddf83c59420c413ff9fea4f"},
		{"db", `{"drop_index": "idx_name", "table": "items", "repo": "repo", "if_exists": true}`, "841d0d6b42852f3e5c7feb5db8df989d3e4da1698ea90af3e438a2bd91b2a063"},
		{"", `{"drop_user": "alice", "if_exists": false}`, "a569a6d75fd375e6b69f825c8266031c155332f8ffd387d323cca8787e3a5590"},
		{"", `{"grant_role": "admin", "user": "alice"}`, "07e31dba03550e4f3219692762648331e15f905cab7897ab8c425ac976f275d0"},
		{"", `{"revoke_role": "reader", "user": "bob"}`, "05bcf70ea538154c2d7b5a711c0f05b0afa44b8298059fff78038b24cdad09b0"},
		{"", `{"chmod": {"database": "café-db"}, "mode": 493}`, "e8c56e37c5c458ac193c0be5609724ef1c0ad5caa5f8160b8ebc56e5765f27dd"},
		{"", `{"chmod": {"compiler": true}, "mode": 493}`, "007874e3277301e3025336dd91b2ff32819b2c95096d1e5814d745023dff4fc2"},
		{"", `{"chown": {"table": ["db", "repo", "items"]}, "owner": {"$u64": "9007199254740993"}}`, "6edafb52da766035eb5c0a27b78770180bb5dfe3ba966667813652f7047f7fbe"},
		{"", `{"chgrp": {"function_namespace": true}, "group": null}`, "26a7a15ea1d79d7b083c920f5c698ff5ea639e2dfb9bbf70852b1370e0f6c31b"},
		{"", `{"create_user": "zoë", "roles": ["reader", "writer"]}`, "74c45d9b112e40a11d1b185f9671f9db30b9c467861399976bc5c46ef35c0a50"},
		{"db", `{"set_retention": "events", "repo": "repo", "retention": {"max_age_secs": 604800, "min_count": 0}}`, "2bf92afbf9abb04d251c2a0814b7f6c577c14470367c9ad57fc65ac451e0aa69"},
		{"db", `{"purge_history": "events", "repo": "repo", "scope": {"older_than": {"timestamp": {"$u64": "9007199254740995"}}}}`, "78d357c9227b85875dcf606371484fa0cff4d832017fa48a2299f9873e12b0a1"},
		{"", `{"create_group": ""}`, "96d37b17176df672b90a458cbbf57f8a58ea7fb17b069866ed10ef86c379348e"},
		{"", `{"drop_group": {"name": "operators"}, "if_exists": true}`, "620ac76ed6c99007903d3c46b24a8500e1a859ec83b4ac8043e48b3029baf7fa"},
		{"", `{"rename_group": {"id": {"$u64": "9007199254740997"}}, "to": "operators-renamed"}`, "68a64af01af97bb5a8836a072b8a0006591072cb7ac6c628fa9e13c890dd78b3"},
		{"", `{"add_group_member": {"name": "operators"}, "user": {"$u64": "9007199254740993"}}`, "698990d2fa25e77a0a1242a73c9472dd825516120108a91aa6ef42364451b01e"},
		{"", `{"remove_group_member": {"id": {"$u64": "9007199254740999"}}, "user": 42}`, "fd55955d090ee56f397c86ed8bfec02c79679bc8d9a4de14c76c2140b85ca9b3"},
		{"", `{"create_function": "greet", "net_grants": ["api.example"], "source": "return 'héllo';"}`, "15786af74f6cb70397ee0d4084decbd2d236567845220927a8251ca102d2c049"},
		{"", `{"op": "set_superuser", "user": "alice", "on": true}`, "e7fbdd81aa282b08922aced7086da2aaf61b8ae729ceca6f541d9843a7f55d2e"},
		{"", `{"op": "set_replicator", "user": "replicator", "on": false}`, "374bdfac7230b157b2ef13b92cb2cc0368c7aae7637d14b324763abbfc8f3922"},
		{"", `{"op": "create_scram_user", "name": "scram-user", "roles": []}`, "da751610533bae5c8aa87e91822e150cfe871ddd6cb4c367e3ab6dc5996f65f9"},
		{"", `{"drop_function": "math.add", "if_exists": true}`, "d303ea2fdd0a8ea359c6fb3cefa8b78dad97d6a570358cf431d290b7f7bbc894"},
		{"", `{"drop_validator": "valid_email"}`, "b94da779a5ced944ad364186716f85546a556454d4a2b175b6518406f68b67b5"},
		{"", `{"create_validator": "valid_email", "replace": true, "source": "return true;"}`, "5eacb95d07693117f92aea4d59dc685bd6c44d9221fd852a24d2569547a5729f"},
		{"", `{"drop_replication_profile": "profile-a"}`, "f8e06c651ac9d7addf5ddc0eaaa0214eda36b01115fcd9cab8233128558f9596"},
		{"", `{"drop_publication": "publication-a"}`, "2cb4f383fdaf038c5d27ab3a993c5c0329e68fabbcc7b0770ddae44e157c0b2b"},
		{"", `{"drop_subscription": "subscription-a"}`, "4bf3a50a084cb7e8efaf8d35bf5fda1f5c91ce10e1d7d55ce826829bdabf6ada"},
		{"", `{"op": "kick_sessions", "user": "alice", "session": {"$u64": "9007199254740993"}}`, "207426d0d98f250d34cbaac09e10d3a669b13d714d08b8519a77dc88b195dbe8"},
	} {
		operation := operationOf(t, row.operation)
		tried[(&canonical{operation: operation}).name()] = struct{}{}
		bytes, err := canonicalOperation(row.db, operation)
		if err != nil {
			t.Errorf("%s: %v", row.operation, err)
			continue
		}
		if got := tagOf(identity, bytes); got != row.tag {
			t.Errorf("%s: the tag is %s of %x", row.operation, got, bytes)
		}
	}
	for name := range canonicalForms {
		if _, ok := tried[name]; !ok {
			t.Errorf("no row has %s", name)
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
