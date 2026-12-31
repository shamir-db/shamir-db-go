package shamir

import (
	"cmp"
	"context"
	"errors"

	"github.com/shamir-db/shamir-db-go/internal/ids/dictionary"
	"github.com/shamir-db/shamir-db-go/internal/ids/naming"
	"github.com/shamir-db/shamir-db-go/internal/ids/outcome"
	"github.com/shamir-db/shamir-db-go/internal/named"
	"github.com/shamir-db/shamir-db-go/internal/named/tree"
	"github.com/shamir-db/shamir-db-go/internal/session/account"
	"github.com/shamir-db/shamir-db-go/internal/session/credential"
	"github.com/shamir-db/shamir-db-go/internal/session/crypto"
	"github.com/shamir-db/shamir-db-go/internal/transport/keeper"
	"github.com/shamir-db/shamir-db-go/internal/transport/link"
)

// ActiveKeys says what a change of the password does to the login keys of the account that are
// in use. There is no default: the server wants to be told, and so does ChangePassword.
type ActiveKeys uint8

const (
	// KeepActiveKeys leaves them in use: for a routine change.
	KeepActiveKeys = ActiveKeys(credential.KeepKeys)
	// RevokeActiveKeys ends every one of them for good: when somebody else may have had access,
	// who could have enrolled a key of his own.
	RevokeActiveKeys = ActiveKeys(credential.RevokeKeys)
)

// ChangePassword changes the password of the account of this client. The server gets neither
// of the two: the client proves that it knows the old one, and makes of the new one what the
// server keeps. A wrong old password is ErrAccessDenied, a new one that is too weak is
// ErrInvalidPassword, and nothing has changed then.
//
// The server ends every session of the account with it, those of other programs too and that
// of this client, with its transactions, cursors and subscriptions. The client goes on: from
// now on it logs in with the new password, or with its login key when it has one that stays in
// use. Other programs need the new password. The client keeps a password only for its next
// login: the new one unless it logs in with a key, and no longer the old one.
//
// Store the new password before the call, and keep the old one until the outcome is known.
//
// When the answer is lost, the client logs in with the new password to find out, and the
// change is a success when that works. Where nobody knows, the error has OutcomeUnknown, and
// the client keeps its credentials: if the change is in effect and they are the old password,
// every further call fails with ErrLoginRefused until SetCredentials. A login with the new
// password tells. The same call again does no harm: when the change is in effect already, it is
// refused with ErrAccessDenied, or with ErrLoginRefused before it begins. With a new password
// that is the old one a login proves nothing about the login keys, so the error stays, and the
// same call again is the way on.
//
// In a session that was opened with the one-time token of a new server, that token is the old
// password: so the first administrator gets a password of his own, once.
//
// Nobody can do this for somebody else: the server has no request with which an administrator
// gives an account another password. When a user has lost his, enroll a login key for him, see
// EnrollKey and admin.ForUser. The administrator of the host has the command
// `recover-superuser` of the server for the account of a superuser.
func (c *Client) ChangePassword(ctx context.Context, old, fresh string, keys ActiveKeys) error {
	if keys != KeepActiveKeys && keys != RevokeActiveKeys {
		return invalid("say what becomes of the login keys of the account: KeepActiveKeys or RevokeActiveKeys", nil)
	}
	was, will := secretOf(old), secretOf(fresh)
	defer was.Wipe()
	defer will.Wipe()
	// The server knows one change of a session at a time.
	select {
	case c.changing <- struct{}{}:
		defer func() { <-c.changing }()
	case <-ctx.Done():
		return failed(ctx.Err(), outcome.Effects{}, NotApplied)
	}
	if c.isClosed() {
		return errClosed()
	}
	l, err := c.exchange.Link(ctx)
	if err != nil {
		return failed(err, outcome.Effects{}, NotApplied)
	}
	change, err := l.Session().ChangePassword(was, will, credential.ActiveKeys(keys), nil)
	if err != nil {
		if isOver(l) {
			// It has no secrets any more.
			err = l.Err()
		}
		return failed(err, outcome.Effects{}, NotApplied)
	}
	defer change.Wipe()
	body, err := change.Begin()
	if err != nil {
		return failed(err, outcome.Effects{}, NotApplied)
	}
	asked, err := c.tell(ctx, l, "change_password_challenge", body, "change_password_challenge", nil)
	if err != nil {
		return changesNothing(err)
	}
	challenge := credential.PasswordChallenge{KDF: crypto.KDFParams{
		MemoryKB: uint32(unsigned(asked.Get("kdf_memory_kb"))), Time: uint32(unsigned(asked.Get("kdf_time"))),
		Parallelism: uint32(unsigned(asked.Get("kdf_parallelism"))), Version: uint8(unsigned(asked.Get("kdf_argon2_version"))),
	}}
	challenge.ServerNonce, _ = asked.Get("server_nonce_cp").([]byte)
	challenge.Salt, _ = asked.Get("salt").([]byte)
	if err = link.Derive(ctx, func() error {
		body, err = change.Answer(ctx, challenge)
		return err
	}); err != nil {
		return failed(err, outcome.Effects{}, NotApplied)
	}

	next := &replacement{with: link.Password{Account: l.Session().Account(), Secret: will.Clone()}}
	if !c.await(l, next) {
		clear(body)
		return errClosed()
	}
	adopt := func() { c.adopt(next, keys) }
	_, err = c.tell(ctx, l, "change_password_verify", body, "change_password_ok", adopt)
	var failure *Error
	if err == nil || !errors.As(err, &failure) {
		return err
	}
	switch {
	case failure.Outcome == NotApplied:
		c.mu.Lock()
		next.drop()
		c.mu.Unlock()
		if failure.Code == ErrAccessDenied {
			failure.Message = "the server did not accept the old password: this call has changed nothing, but an earlier one whose outcome was unknown may have"
		}
	case old == fresh:
		failure.Message += "; the new password is the old one, so a login does not tell whether the change is in effect: call it again"
	case ctx.Err() == nil:
		// A late answer may take next meanwhile.
		trial := link.Password{Account: next.with.Account, Secret: will.Clone()}
		tried := c.exchange.Try(ctx, trial)
		trial.Secret.Wipe()
		if tried == nil {
			adopt()
			// Nothing continues it, and the next request need not find that out.
			l.EndSession()
			return nil
		}
		if keeper.Refused(tried) {
			failure.Message += "; the server has refused the new password since, so it seems that the old one is still in effect"
			break
		}
		fallthrough
	default:
		failure.Message += "; nobody knows which password is in effect: a login with the new one tells, and this client goes on with it after SetCredentials"
	}
	return failure
}

func secretOf(text string) crypto.Secret {
	raw := []byte(text)
	defer clear(raw)
	return crypto.NewSecret(raw)
}

// replacement is the new password as long as it is not known whether the server has taken it.
// The mutex of the client guards it.
type replacement struct {
	with link.Password
	// settled: the client has adopted it, or it was cleared.
	settled bool
}

// drop clears a password that nobody has adopted.
func (r *replacement) drop() {
	if !r.settled {
		r.settled = true
		r.with.Secret.Wipe()
	}
}

// awaited is a new password that an answer over the link may still put into effect, also when
// nobody waits for it any more.
type awaited struct {
	link *link.Link
	next *replacement
}

// await clears next when the answer can no longer come: when l is gone, or the client is
// closed. If that is so already, the answer is false.
func (c *Client) await(l *link.Link, next *replacement) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		next.drop()
		return false
	}
	c.awaited = append(c.awaited, awaited{l, next})
	return true
}

// adopt logs in with a new password from now on. A login key that is still in use stays. It may
// run on the goroutine that reads the connection.
func (c *Client) adopt(next *replacement, keys ActiveKeys) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, hasKey := c.with.(link.Key); c.closed || hasKey && keys == KeepActiveKeys {
		next.drop()
	}
	if next.settled {
		return
	}
	// It refuses only what is no credential.
	if c.exchange.SetCredentials(next.with, c.wipe) == nil {
		next.settled = true
		c.with, c.wipe = next.with, next.with.Secret.Wipe
	}
}

// tell sends a body that the session layer has written, because there are secrets in it, over
// the link that it was written for. op is the name of the request, kind that of its reply.
// ended is set when such a reply ends the session: it runs before anybody hears of that.
func (c *Client) tell(ctx context.Context, l *link.Link, op string, body []byte, kind string, ended func()) (*naming.Reply, error) {
	if _, has := ctx.Deadline(); !has && c.limits.Request >= 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, cmp.Or(c.limits.Request, defaultRequest))
		defer cancel()
	}
	s := sent{plan: naming.PlanOf(op), scope: &dictionary.Scope{}, link: l, session: c.sessionOf(l)}
	body, err := c.exchange.DoEnding(ctx, l, body, func(reply []byte) bool {
		if ended == nil || !s.isAnswered(reply, kind) {
			return false
		}
		ended()
		return true
	})
	if err != nil {
		return nil, failed(err, s.plan.Effects(), NotApplied)
	}
	reply, err := c.name(ctx, body, s, naming.Values)
	switch {
	case err != nil:
		return nil, err
	case reply.Refusal != nil:
		return nil, refusalOf(reply.Refusal)
	case reply.Kind != kind:
		return nil, &Error{
			Code: ErrProtocol, Message: "the server has answered " + op + " with a " + reply.Kind,
			Outcome: outcomeOf(s.plan.Effects().WithoutReply()),
		}
	}
	return reply, nil
}

// isAnswered reports whether a reply is of this kind, and so no refusal.
func (s sent) isAnswered(reply []byte, kind string) bool {
	opened, err := s.plan.Open(reply)
	if err != nil {
		return false
	}
	named, err := opened.Named(s.scope, naming.Values, true)
	return err == nil && named.Kind == kind
}

// mayHaveApplied reports whether a reply leaves it possible that the request has done something.
func (s sent) mayHaveApplied(reply []byte) bool {
	opened, _ := s.plan.Open(reply)
	return opened.Outcome != outcome.NotApplied
}

// sessionEnd says what a request does to the session that it is sent in. When it has ended that,
// the server reads nothing more from the connection, so the next request needs another one.
type sessionEnd uint8

const (
	keepsSession sessionEnd = iota
	mayEndSession
	endsSession
)

// aboutAccounts are the requests and the operations after which the server ends sessions of the
// account that they name, each with the member that names it. The reply does not say whether the
// session that it comes over is among them. The places are those of the server, under
// crates/server/.
var aboutAccounts = map[string]string{
	// The session with the number of the request (shamir-server, guards/identity_admin/kick.rs).
	"kick_sessions": "user",
	// Those that the key has opened (shamir-server-security, user_directory/directory/key_admin.rs).
	"revoke_auth_key": "for_user",
	// All: the account has other rights now, or is gone (directory/directory_admin.rs, and
	// update_roles in directory.rs).
	"set_superuser":  "user",
	"set_replicator": "user",
	"grant_role":     "user",
	"revoke_role":    "user",
	"drop_user":      "drop_user",
}

// endOf tells it for a request in a session of the account own.
func endOf(request *named.Request, own string) sessionEnd {
	isOwn := func(name string, member func(name string) any) bool {
		naming, isListed := aboutAccounts[name]
		if !isListed {
			return false
		}
		user, isNamed := tree.TextOf(member(naming))
		if !isNamed {
			// Only a request about keys may leave it out, and means the own account then.
			return naming == "for_user"
		}
		normal, err := account.Normalize(user)
		return err == nil && normal == own
	}
	op := request.Op()
	switch {
	case op == "logout":
		return endsSession
	case isOwn(op, func(name string) any { return request.Get(name) }):
		if op == "kick_sessions" && request.Get("session") == nil {
			return endsSession
		}
		return mayEndSession
	}
	for name, operation := range request.Entries() {
		if isOwn(name, func(name string) any {
			member, _ := tree.Get(operation, name)
			return member
		}) {
			return mayEndSession
		}
	}
	return keepsSession
}
