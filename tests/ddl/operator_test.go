package ddl_test

import (
	"bytes"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/shamir-db/shamir-db-go/admin"
)

// chmod is a case of Chmod with 0o755; want is the resource.
func chmod(kind string, resource admin.Resource, want string) testCase {
	return operation("chmod of a "+kind, admin.Chmod(resource, 0o755).Confirm(), `{"chmod": `+want+`, "mode": 493, "hmac": "confirm"}`)
}

func accessCases() []testCase {
	return []testCase{
		operation("create_user", admin.CreateUser("alice", "not-a-secret").Roles("reader").Database("app").Confirm(),
			`{"create_user": "alice", "password": "not-a-secret", "roles": ["reader"], "database": "app", "hmac": "confirm"}`),
		operation("create_user without roles", admin.CreateUser("bob", "not-a-secret").Confirm(),
			`{"create_user": "bob", "password": "not-a-secret", "roles": [], "hmac": "confirm"}`),
		operation("drop_user", admin.DropUser("alice").IfExists().Confirm(), `{"drop_user": "alice", "hmac": "confirm", "if_exists": true}`),
		operation("list_users", admin.ListUsers(), `{"list": "users"}`),
		operation("grant_role", admin.GrantRole("writer", "alice").Confirm(), `{"grant_role": "writer", "user": "alice", "hmac": "confirm"}`),
		operation("go: grant_role without a confirmation", admin.GrantRole("writer", "alice"), `{"grant_role": "writer", "user": "alice"}`),
		operation("revoke_role", admin.RevokeRole("writer", "alice").Confirm(), `{"revoke_role": "writer", "user": "alice", "hmac": "confirm"}`),
		operation("go: revoke_role of a label that is no right", admin.RevokeRole("replicator", "alice").Confirm(),
			`{"revoke_role": "replicator", "user": "alice", "hmac": "confirm"}`),
		operation("chmod", admin.Chmod(admin.Table("app", "main", "users"), 0o640).Confirm(),
			`{"chmod": {"table": ["app", "main", "users"]}, "mode": 416, "hmac": "confirm"}`),
		chmod("Database", admin.Database("app"), `{"database": "app"}`),
		chmod("Store", admin.Repo("app", "main"), `{"store": ["app", "main"]}`),
		chmod("Function", admin.Function("text/slug"), `{"function": "text/slug"}`),
		chmod("FunctionFolder", admin.FunctionFolder("reports/daily"), `{"function_folder": ["reports", "daily"]}`),
		chmod("FunctionNamespace", admin.FunctionNamespace(), `{"function_namespace": true}`),
		chmod("Compiler", admin.Compiler(), `{"compiler": true}`),
		operation("chown", admin.Chown(admin.Database("app"), math.MaxUint64).Confirm(),
			`{"chown": {"database": "app"}, "owner": {"$u64": "18446744073709551615"}, "hmac": "confirm"}`),
		operation("go: chown to the system", admin.ChownSystem(admin.Function("f")).Confirm(), `{"chown": {"function": "f"}, "owner": 0, "hmac": "confirm"}`),
		operation("go: chmod with the rights of the owner", admin.Chmod(admin.Function("f"), 0o4777), `{"chmod": {"function": "f"}, "mode": 2559}`),
		operation("chgrp", admin.Chgrp(admin.Repo("app", "main"), 4).Confirm(), `{"chgrp": {"store": ["app", "main"]}, "group": 4, "hmac": "confirm"}`),
		operation("chgrp to no group", admin.ChgrpNone(admin.Repo("app", "main")).Confirm(),
			`{"chgrp": {"store": ["app", "main"]}, "group": null, "hmac": "confirm"}`),
		operation("create_group", admin.CreateGroup("operators").Confirm(), `{"create_group": "operators", "hmac": "confirm"}`),
		operation("drop_group", admin.DropGroup(admin.GroupNamed("operators")).IfExists().Confirm(),
			`{"drop_group": {"name": "operators"}, "if_exists": true, "hmac": "confirm"}`),
		operation("rename_group", admin.RenameGroup(admin.GroupWithID(4), "operators").Confirm(),
			`{"rename_group": {"id": 4}, "to": "operators", "hmac": "confirm"}`),
		operation("add_group_member", admin.AddGroupMember(admin.GroupNamed("operators"), 17).Confirm(),
			`{"add_group_member": {"name": "operators"}, "user": 17, "hmac": "confirm"}`),
		operation("remove_group_member", admin.RemoveGroupMember(admin.GroupWithID(4), 1<<53+1).Confirm(),
			`{"remove_group_member": {"id": 4}, "user": {"$i64": "9007199254740993"}, "hmac": "confirm"}`),
		operation("access_tree", admin.AccessTree().Depth(2).Database("app"), `{"access_tree": true, "depth": 2, "db": "app"}`),
		operation("access_tree of the server", admin.AccessTree(), `{"access_tree": true}`),
	}
}

func replicationCases() []testCase {
	return []testCase{
		operation("go: create_replication_profile", admin.CreateReplicationProfile("edge",
			admin.StreamOf(admin.WholeRepo("app", "main")),
			admin.StreamOf(admin.WholeRepo("logs", "main")).Mode(admin.ReadWrite),
		), `{
			"create_replication_profile": "edge",
			"streams": [
				{"scope": {"db": "app", "repo": "main"}, "direction": "pull", "mode": "read_only"},
				{"scope": {"db": "logs", "repo": "main"}, "direction": "pull", "mode": "read_write"}
			]
		}`),
		operation("drop_replication_profile", admin.DropReplicationProfile("edge").Confirm(), `{"drop_replication_profile": "edge", "hmac": "confirm"}`),
		operation("create_publication", admin.CreatePublication("app_main", admin.WholeRepo("app", "main")),
			`{"create_publication": "app_main", "scopes": [{"db": "app", "repo": "main"}]}`),
		operation("go: create_publication of every size", admin.CreatePublication("all", admin.WholeDatabase("logs"), admin.OneTable("app", "main", "users")),
			`{"create_publication": "all", "scopes": [{"db": "logs"}, {"db": "app", "repo": "main", "table": "users"}]}`),
		operation("drop_publication", admin.DropPublication("app_main").Confirm(), `{"drop_publication": "app_main", "hmac": "confirm"}`),
		operation("create_subscription", admin.CreateSubscription("edge_1", admin.Subscription{
			Upstream: "leader.example.com:8443", Publication: "app_main", Profile: "edge",
		}).Paused(), `{
			"create_subscription": "edge_1",
			"upstream": "leader.example.com:8443",
			"publication": "app_main",
			"profile": "edge",
			"paused": true
		}`),
		operation("drop_subscription", admin.DropSubscription("edge_1").ConfirmQuarantine().Confirm(),
			`{"drop_subscription": "edge_1", "hmac": "confirm", "confirm_quarantine": true}`),
		operation("alter_subscription", admin.SetSubscriptionProfile("edge_1", "edge2"),
			`{"alter_subscription": "edge_1", "action": {"set_profile": "edge2"}}`),
		operation("alter_subscription to pause", admin.PauseSubscription("edge_1"), `{"alter_subscription": "edge_1", "action": "pause"}`),
		operation("alter_subscription to resume", admin.ResumeSubscription("edge_1"), `{"alter_subscription": "edge_1", "action": "resume"}`),
		operation("list_publications", admin.ListPublications(), `{"list_publications": true}`),
		operation("list_subscriptions", admin.ListSubscriptions(), `{"list_subscriptions": true}`),
		operation("replication_status", admin.ReplicationStatus(), `{"replication_status": true}`),
		operation("list_journal_holds", admin.ListJournalHolds("main"), `{"list_journal_holds": "main"}`),
		operation("cancel_journal_hold", admin.CancelJournalHold("main", "hold-7"), `{"cancel_journal_hold": "hold-7", "repo": "main"}`),
	}
}

func jobCases() []testCase {
	cases := []testCase{
		operation("start_backup", admin.StartBackup("nightly"), `{"start_backup": true, "to": "nightly"}`),
		operation("backup_status", admin.BackupStatus(), `{"backup_status": true}`),
		operation("cancel_backup", admin.CancelBackup(), `{"cancel_backup": true}`),
		operation("go: start_export of a table", admin.StartExport(admin.OneTable("app", "main", "users")).SchemaOnly(),
			`{"start_export": true, "database": "app", "repo": "main", "table": "users", "schema_only": true}`),
		operation("start_export of the database", admin.StartExport(admin.WholeDatabase("app")), `{"start_export": true, "database": "app"}`),
		operation("export_status", admin.ExportStatus(), `{"export_status": true}`),
		operation("cancel_export", admin.CancelExport(), `{"cancel_export": true}`),
		operation("list_activity", admin.ListActivity(admin.Own, admin.Everything).Limit(20).After("page-2"),
			`{"list_activity": true, "scope": "own", "kind": "all", "limit": 20, "continuation": "page-2"}`),
		operation("cancel_request", admin.CancelRequest(77), `{"cancel_request": 77}`),
		operation("cancel_tx", admin.CancelTx(math.MaxUint64), `{"cancel_tx": {"$u64": "18446744073709551615"}}`),
		operation("cancel_cursor_admin", admin.CancelCursor(12), `{"cancel_cursor_admin": 12}`),
		operation("list_shape_stats", admin.ListShapeStats("main").Limit(10), `{"list_shape_stats": true, "repo": "main", "limit": 10}`),
		operation("reset_shape_stats", admin.ResetShapeStats("main"), `{"reset_shape_stats": true, "repo": "main"}`),
	}
	for _, kind := range []admin.ActivityKind{admin.Sessions, admin.Requests, admin.Transactions, admin.Cursors} {
		cases = append(cases, operation("list_activity of "+string(kind), admin.ListActivity(admin.Everybody, kind),
			fmt.Sprintf(`{"list_activity": true, "scope": "all", "kind": %q}`, string(kind))))
	}
	return cases
}

// observeCases ask the server about itself.
func observeCases() []testCase {
	from, through := time.Unix(1_700_000_000, 0), time.Unix(1_700_000_060, 0)
	const times = `"from_time_ns": {"$i64": "1700000000000000000"}, "through_time_ns": {"$i64": "1700000060000000000"}`
	cases := []testCase{
		operation("read_log", admin.ReadLog().Source(admin.LogFile).MinLevel(admin.LogWarn).Target("shamir_server").Containing("refused").
			Since(from).Until(through).Limit(50).After("page-2"), `{
			"read_log": true,
			"source": "file",
			"min_level": "warn",
			"target_prefix": "shamir_server",
			"substring": "refused",
			`+times+`,
			"limit": 50,
			"continuation": "page-2"
		}`),
		operation("read_log of the newest lines", admin.ReadLog(), `{"read_log": true}`),
		operation("go: read_log of the beginning of 1970", admin.ReadLog().Since(time.Unix(0, 0)).Until(time.Unix(0, 1)),
			`{"read_log": true, "from_time_ns": 0, "through_time_ns": 1}`),
		operation("read_audit", admin.ReadAudit().Since(from).Until(through).User("alice").Event("restore").Result("ok").Limit(50).After("page-2"), `{
			"read_audit": true,
			`+times+`,
			"user": "alice",
			"event": "restore",
			"result": "ok",
			"limit": 50,
			"continuation": "page-2"
		}`),
		operation("read_audit of the newest records", admin.ReadAudit(), `{"read_audit": true}`),
		operation("go: read_audit of events without a user", admin.ReadAudit().User(""), `{"read_audit": true, "user": ""}`),
		operation("server_metrics", admin.ServerMetrics().NamePrefix("shamir_").Limit(50), `{"server_metrics": true, "name_prefix": "shamir_", "limit": 50}`),
		operation("server_metrics without a filter", admin.ServerMetrics(), `{"server_metrics": true}`),
	}
	for _, level := range []admin.LogLevel{admin.LogTrace, admin.LogDebug, admin.LogInfo, admin.LogError} {
		cases = append(cases, operation("read_log from "+string(level), admin.ReadLog().Source(admin.LogRing).MinLevel(level),
			fmt.Sprintf(`{"read_log": true, "source": "ring", "min_level": %q}`, string(level))))
	}
	return cases
}

func rootCases() []testCase {
	// The bytes 1 to 32 and 1 to 64, as the rows of named_vectors.json have them.
	const keyBin = `{"$bin": "AQIDBAUGBwgJCgsMDQ4PEBESExQVFhcYGRobHB0eHyA"}`
	const signatureBin = `{"$bin": "AQIDBAUGBwgJCgsMDQ4PEBESExQVFhcYGRobHB0eHyAhIiMkJSYnKCkqKywtLi8wMTIzNDU2Nzg5Ojs8PT4_QA"}`
	signature := make([]byte, 64)
	for i := range signature {
		signature[i] = byte(i + 1)
	}
	key := bytes.Clone(signature[:32])
	return []testCase{
		whole("status", admin.StatusRequest(), `{"op": "status"}`),
		whole("go: get_ddl_op_status", admin.DDLOpStatusRequest("app", "main", "users", recordID),
			`{"op": "get_ddl_op_status", "db": "app", "repo": "main", "table": "users", "op_id": "`+recordText+`"}`),
		whole("logout", admin.LogoutRequest(), `{"op": "logout", "other_sessions": false}`),
		whole("logout everywhere", admin.LogoutEverywhereRequest(), `{"op": "logout", "other_sessions": true}`),
		whole("kick_sessions", admin.KickSessionRequest("alice", 19).Confirm(),
			`{"op": "kick_sessions", "user": "alice", "session": 19, "hmac": "confirm"}`),
		whole("kick_sessions all", admin.KickAllSessionsRequest("alice").Confirm(),
			`{"op": "kick_sessions", "user": "alice", "session": null, "hmac": "confirm"}`),
		whole("go: kick_sessions without a confirmation", admin.KickAllSessionsRequest("alice"),
			`{"op": "kick_sessions", "user": "alice", "session": null}`),
		whole("repl hello", admin.ReplHelloRequest("node-1", "identity_fence"),
			`{"op": "repl", "variant": "hello", "proto_ver": 1, "node_id": "node-1", "capabilities": ["identity_fence"]}`),
		whole("go: repl hello without capabilities", admin.ReplHelloRequest("node-1"),
			`{"op": "repl", "variant": "hello", "proto_ver": 1, "node_id": "node-1"}`),
		whole("repl pull", admin.ReplPullRequest("app", "main", 1<<53+1, 100, admin.WaitForChanges(250*time.Millisecond)), `{
			"op": "repl",
			"variant": "pull",
			"db": "app",
			"repo": "main",
			"from_version": {"$i64": "9007199254740993"},
			"limit": 100,
			"wait_ms": 250
		}`),
		whole("go: repl pull with capabilities", admin.ReplPullRequest("app", "main", 0, 1, admin.Capabilities("a"), admin.Capabilities("b")), `{
			"op": "repl",
			"variant": "pull",
			"db": "app",
			"repo": "main",
			"from_version": 0,
			"limit": 1,
			"capabilities": ["a", "b"]
		}`),
		whole("create_scram_user", admin.CreateScramUserRequest("alice", "not-a-secret", "reader").Confirm(),
			`{"op": "create_scram_user", "name": "alice", "password": "not-a-secret", "roles": ["reader"], "hmac": "confirm"}`),
		whole("set_superuser", admin.GrantSuperuserRequest("bob").Confirm(), `{"op": "set_superuser", "user": "bob", "on": true, "hmac": "confirm"}`),
		whole("go: set_superuser off", admin.RevokeSuperuserRequest("bob").Confirm(),
			`{"op": "set_superuser", "user": "bob", "on": false, "hmac": "confirm"}`),
		whole("set_replicator", admin.RevokeReplicatorRequest("carol").Confirm(),
			`{"op": "set_replicator", "user": "carol", "on": false, "hmac": "confirm"}`),
		whole("go: set_replicator on", admin.GrantReplicatorRequest("carol").Confirm(),
			`{"op": "set_replicator", "user": "carol", "on": true, "hmac": "confirm"}`),
		whole("list_auth_keys", admin.ListAuthKeysRequest(admin.ForUser("alice")), `{"op": "list_auth_keys", "for_user": "alice"}`),
		whole("list_auth_keys of the caller", admin.ListAuthKeysRequest(), `{"op": "list_auth_keys", "for_user": null}`),
		whole("begin_auth_key_enrollment", admin.BeginAuthKeyEnrollmentRequest(key, "laptop", admin.ForUser("alice")), `{
			"op": "begin_auth_key_enrollment",
			"for_user": "alice",
			"algorithm": "ed25519",
			"public_key": `+keyBin+`,
			"label": "laptop"
		}`),
		whole("add_auth_key", admin.AddAuthKeyRequest("challenge-7", key, signature), `{
			"op": "add_auth_key",
			"for_user": null,
			"challenge_id": "challenge-7",
			"public_key": `+keyBin+`,
			"signature": `+signatureBin+`
		}`),
		whole("go: add_auth_key for another user", admin.AddAuthKeyRequest("c", key, signature, admin.ForUser("alice")), `{
			"op": "add_auth_key",
			"for_user": "alice",
			"challenge_id": "c",
			"public_key": `+keyBin+`,
			"signature": `+signatureBin+`
		}`),
		whole("revoke_auth_key", admin.RevokeAuthKeyRequest("key_7", admin.ForUser("alice")), `{"op": "revoke_auth_key", "for_user": "alice", "kid": "key_7"}`),
		whole("go: revoke_auth_key with the longest id", admin.RevokeAuthKeyRequest(strings.Repeat("Az09_-xy", 8)),
			`{"op": "revoke_auth_key", "for_user": null, "kid": "`+strings.Repeat("Az09_-xy", 8)+`"}`),
	}
}
