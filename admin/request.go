package admin

import (
	"crypto/ed25519"
	"fmt"
	"strings"
	"time"
	"unicode"

	"github.com/shamir-db/shamir-db-go/internal/named/draft"
	"github.com/shamir-db/shamir-db-go/internal/named/form"
	"github.com/shamir-db/shamir-db-go/query"
	"github.com/shamir-db/shamir-db-go/value"
)

// Request is a request of its own, no operation of a batch, ready for the client that sends
// it. It does not change, so it may be sent several times and by many goroutines.
type Request struct{ made draft.Object }

func newRequest(call, op string, members ...string) draft.Object {
	return draft.Operation("admin.Request", call, append([]string{"op"}, members...)...).Set("op", op)
}

// Confirm says that the request is meant, see the package comment. It is refused for one
// that needs no confirmation.
func (r Request) Confirm() Request {
	if !r.made.IsEmpty() && !r.made.Knows("hmac") {
		r.made = r.made.Note(form.Refuse("the server asks for no confirmation of this request"), "Confirm")
		return r
	}
	r.made = confirmed(r.made)
	return r
}

// Format shows which request it is and to whom it goes, and none of the values.
func (r Request) Format(state fmt.State, _ rune) { r.made.Show(state) }

// Named gives the request as JSON text with names, see query.Request.Named. An error is a
// *query.Error.
func (r Request) Named() ([]byte, error) { return r.body().Named(refuse) }

func refuse(place, reason string) error { return &query.Error{Place: place, Reason: reason} }

func init() { form.Register(refuse, Request.body) }

func (r Request) body() form.Request {
	if r.made.IsEmpty() {
		// It says so itself.
		return form.Request{}
	}
	part := r.made.Part()
	members, _ := part.Tree.(value.Object)
	op := ""
	if len(members) > 0 {
		op, _ = members[0].Value.(string)
	}
	return form.NewRequest(op, func(o *form.Object) {
		o.Fail(part.Err)
		for i, member := range members {
			if i > 0 {
				o.Set(member.Name, member.Value)
			}
		}
	})
}

// StatusRequest asks for the state of the whole server: its repositories, their journals
// and its part in a replication. It is for a superuser.
func StatusRequest() Request { return Request{newRequest("StatusRequest", "status")} }

// DDLOpStatusRequest asks what has become of an operation on the indexes of a table, by the
// id that RequestID gave it or that its reply had. It is for an operation whose reply was
// lost, or that a restart of the server has interrupted. Client.WaitIndexChange asks it until
// the operation has ended.
func DDLOpStatusRequest(db, repo, table string, id value.RecordID) Request {
	made := newRequest("DDLOpStatusRequest", "get_ddl_op_status", "db", "repo", "table", "op_id")
	made = made.Put("db", draft.Name(db, "a database"), "db").Put("repo", draft.Name(repo, "a repository"), "repo").
		Named("table", table, "a table").Set("op_id", id.String())
	if id == (value.RecordID{}) {
		made = made.Note(form.Refuse("the id is empty: it is the one given to RequestID, or the one in the reply"), "id")
	}
	return Request{made}
}

// CreateScramUserRequest makes a user that logs in with a password, for a superuser. It
// needs Confirm. What the roles are is said at CreateUserOp.Roles. CreateUser does the same
// as an operation of a batch.
//
// The password goes to the server, encrypted like every request that leaves the host; the
// server keeps only what it needs to check it, and has no request without it. A user who
// wants one that nobody else knows changes it with Client.ChangePassword.
func CreateScramUserRequest(name, password string, roles ...string) Request {
	made := newRequest("CreateScramUserRequest", "create_scram_user", "name", "password", "roles", "hmac")
	made = made.Named("name", name, "a user").Put("password", secret(password), "password")
	return Request{made.Put("roles", labels(roles), "roles")}
}

// GrantSuperuserRequest lets a user do everything. It needs Confirm.
func GrantSuperuserRequest(user string) Request {
	return rightRequest("GrantSuperuserRequest", "set_superuser", user, true)
}

// RevokeSuperuserRequest takes that away. It needs Confirm. The last superuser stays one.
func RevokeSuperuserRequest(user string) Request {
	return rightRequest("RevokeSuperuserRequest", "set_superuser", user, false)
}

// GrantReplicatorRequest lets a user read the journals for a replica. It needs Confirm.
func GrantReplicatorRequest(user string) Request {
	return rightRequest("GrantReplicatorRequest", "set_replicator", user, true)
}

// RevokeReplicatorRequest takes that away. It needs Confirm.
func RevokeReplicatorRequest(user string) Request {
	return rightRequest("RevokeReplicatorRequest", "set_replicator", user, false)
}

func rightRequest(call, op, user string, on bool) Request {
	return Request{newRequest(call, op, "user", "on", "hmac").Named("user", user, "a user").Set("on", on)}
}

// LogoutRequest ends this session with its transactions, cursors and subscriptions. The next
// request of the client opens another one, so at the end of a program it is Client.Close that
// is needed.
func LogoutRequest() Request {
	return Request{newRequest("LogoutRequest", "logout", "other_sessions").Set("other_sessions", false)}
}

// LogoutEverywhereRequest ends this session and every other one of the same user. Programs that
// still have the right credentials log in again: change the password or revoke the key to keep
// them out.
func LogoutEverywhereRequest() Request {
	return Request{newRequest("LogoutEverywhereRequest", "logout", "other_sessions").Set("other_sessions", true)}
}

// KickSessionRequest ends one session of a user, by the number that ListActivity shows:
// receipt.Activity.Session. It is for a superuser and needs Confirm.
func KickSessionRequest(user string, session uint64) Request {
	return kick("KickSessionRequest", user, session)
}

// KickAllSessionsRequest ends every session of a user, see LogoutEverywhereRequest. It is for a
// superuser and needs Confirm.
func KickAllSessionsRequest(user string) Request { return kick("KickAllSessionsRequest", user, nil) }

func kick(call, user string, session any) Request {
	made := newRequest(call, "kick_sessions", "user", "session", "hmac").Named("user", user, "a user")
	return Request{made.Set("session", session)}
}

// KeyOption changes whose login keys a request is about.
type KeyOption func(*keyOf)

type keyOf struct{ made draft.Object }

// ForUser is about the keys of another user, for a superuser. Without it a request is about
// those of the user of the session.
func ForUser(name string) KeyOption {
	return func(k *keyOf) { k.made = k.made.Put("for_user", draft.Name(name, "a user"), "ForUser") }
}

// keyRequest begins a request about login keys.
func keyRequest(call, op string, options []KeyOption, members ...string) draft.Object {
	k := keyOf{newRequest(call, op, append([]string{"for_user"}, members...)...).Set("for_user", nil)}
	form.Apply(&k, options)
	return k.made
}

// ListAuthKeysRequest asks for the login keys of a user, those too that were revoked.
//
// This request and the other three about login keys are refused with `permission_denied`
// when the login of the session is older than five minutes, or when the connection is one of
// the browser profile. A session that was resumed counts from its first login.
func ListAuthKeysRequest(options ...KeyOption) Request {
	return Request{keyRequest("ListAuthKeysRequest", "list_auth_keys", options)}
}

// The limits of what names a key.
const (
	maxLabelBytes = 128
	maxKeyIDBytes = 64
)

// BeginAuthKeyEnrollmentRequest begins to give a user a login key: the reply is a challenge
// that the new key signs, and AddAuthKeyRequest ends it. Client.EnrollKey does both. The label
// is for people. The login must be fresh, see ListAuthKeysRequest.
func BeginAuthKeyEnrollmentRequest(key ed25519.PublicKey, label string, options ...KeyOption) Request {
	made := keyRequest("BeginAuthKeyEnrollmentRequest", "begin_auth_key_enrollment", options, "algorithm", "public_key", "label")
	part := form.Part{Tree: label, Err: form.Text(label)}
	switch {
	case part.Err != nil:
	case len(label) > maxLabelBytes:
		part.Err = form.Refuse("the label has more than %d bytes", maxLabelBytes)
	case strings.ContainsFunc(label, unicode.IsControl):
		part.Err = form.Refuse("the label has a control character")
	}
	return Request{made.Set("algorithm", "ed25519").Put("public_key", sized(key, ed25519.PublicKeySize), "key").Put("label", part, "label")}
}

// sized takes bytes of this length.
func sized(bytes []byte, length int) form.Part {
	if len(bytes) != length {
		return form.Part{Err: form.Refuse("it has %d bytes, not %d", length, len(bytes))}
	}
	return form.Part{Tree: append([]byte{}, bytes...)}
}

// AddAuthKeyRequest ends the enrollment that this challenge has begun, by the signature of
// the new key. The login must be fresh, see ListAuthKeysRequest.
func AddAuthKeyRequest(challenge string, key ed25519.PublicKey, signature []byte, options ...KeyOption) Request {
	made := keyRequest("AddAuthKeyRequest", "add_auth_key", options, "challenge_id", "public_key", "signature")
	return Request{made.Put("challenge_id", draft.Name(challenge, "the challenge"), "challenge").
		Put("public_key", sized(key, ed25519.PublicKeySize), "key").
		Put("signature", sized(signature, ed25519.SignatureSize), "signature")}
}

// RevokeAuthKeyRequest ends the use of a login key, by the id that ListAuthKeysRequest
// shows, and every session that was opened with it. The login must be fresh, see there. The
// last way into an account stays: its only key is not revoked when it has no password.
func RevokeAuthKeyRequest(id string, options ...KeyOption) Request {
	made := keyRequest("RevokeAuthKeyRequest", "revoke_auth_key", options, "kid")
	isPlain := func(char rune) bool {
		return char == '_' || char == '-' || char < unicode.MaxASCII && (unicode.IsLetter(char) || unicode.IsDigit(char))
	}
	part := form.Part{Tree: id}
	if id == "" || len(id) > maxKeyIDBytes || strings.ContainsFunc(id, func(char rune) bool { return !isPlain(char) }) {
		part.Err = form.Refuse("the id of a key has 1 to %d of the characters A-Z, a-z, 0-9, _ and -", maxKeyIDBytes)
	}
	return Request{made.Put("kid", part, "id")}
}

// replicationVersion is the version of the requests between a replica and its leader.
const replicationVersion = 1

// ReplHelloRequest begins a replication: the reply names what may be pulled. The node is the
// name of the replica. It is for a replicator, see GrantReplicatorRequest, that writes a
// replica of its own; a server that subscribes sends it itself.
func ReplHelloRequest(node string, capabilities ...string) Request {
	made := newRequest("ReplHelloRequest", "repl", "variant", "proto_ver", "node_id", "capabilities")
	made = made.Set("variant", "hello").Set("proto_ver", uint64(replicationVersion)).Named("node_id", node, "a node")
	return Request{able(made, capabilities)}
}

func able(made draft.Object, capabilities []string) draft.Object {
	if len(capabilities) == 0 {
		return made
	}
	return made.Put("capabilities", draft.Names(capabilities, "a capability"), "capabilities")
}

// PullOption changes ReplPullRequest: WaitForChanges or Capabilities.
type PullOption func(*pull)

type pull struct {
	made         draft.Object
	capabilities []string
}

// maxWait is what fits into the member for it.
const maxWait = 1<<32 - 1

// WaitForChanges keeps the request open for so long when there is nothing yet, in whole
// milliseconds.
func WaitForChanges(most time.Duration) PullOption {
	return func(p *pull) {
		part := draft.Whole(most, time.Millisecond, "milliseconds")
		if wait, _ := part.Tree.(uint64); wait > maxWait {
			part.Err = form.Refuse("%s is too long", most)
		}
		p.made = p.made.Put("wait_ms", part, "WaitForChanges")
	}
}

// Capabilities names what the replica can do, in the words of the protocol.
func Capabilities(names ...string) PullOption {
	return func(p *pull) { p.capabilities = append(p.capabilities, names...) }
}

// ReplPullRequest asks for the changes of a repository from this version on, which is one of
// them, and at most so many commits. See ReplHelloRequest.
func ReplPullRequest(db, repo string, from uint64, limit uint32, options ...PullOption) Request {
	made := newRequest("ReplPullRequest", "repl", "variant", "db", "repo", "from_version", "limit", "wait_ms", "capabilities")
	made = made.Set("variant", "pull").Put("db", draft.Name(db, "a database"), "db").Named("repo", repo, "a repository")
	p := pull{made: made.Set("from_version", from).Put("limit", draft.Positive(uint64(limit), "it"), "limit")}
	form.Apply(&p, options)
	return Request{able(p.made, p.capabilities)}
}
