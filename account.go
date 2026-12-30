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

// LoginKeys says what a change of the password does to the login keys of the account. There
// is no default: the server wants to be told, and so does ChangePassword.
type LoginKeys uint8

const (
	// KeepLoginKeys leaves the login keys in use: for a routine change.
	KeepLoginKeys = LoginKeys(credential.KeepKeys)
	// RevokeLoginKeys ends every one of them for good: when somebody else may have had access,
	// who could have enrolled a key of his own.
	RevokeLoginKeys = LoginKeys(credential.RevokeKeys)
)

// ChangePassword changes the password of the account of this client. The server gets neither
// of the two: the client proves that it knows the old one, and makes of the new one what the
// server keeps. A wrong old password is ErrAccessDenied, a new one that is too weak is
// ErrInvalidPassword, and nothing has changed then.
//
// The server ends every session of the account with it, those of other programs too and that
// of this client, with its transactions, cursors and subscriptions. The client goes on: from
// now on it logs in with the new password, or with its login key when it has one that stays in
// use. Other programs need the new password.
//
// When the answer is lost, the client logs in with the new password to find out, and the
// change is a success when that works. Where nobody knows, the error has OutcomeUnknown: a
// login tells which password is in effect, and the same call again does no harm, because it is
// refused when the change is in effect.
//
// In a session that was opened with the one-time token of a new server, that token is the old
// password: so the first administrator gets a password of his own, once.
//
// Nobody can do this for somebody else: the server has no request with which an administrator
// gives an account another password. When a user has lost his, enroll a login key for him, see
// EnrollKey and admin.ForUser. The administrator of the host has the command
// `recover-superuser` of the server for the account of a superuser.
func (c *Client) ChangePassword(ctx context.Context, old, fresh string, keys LoginKeys) error {
	if keys != KeepLoginKeys && keys != RevokeLoginKeys {
		return invalid("say what becomes of the login keys of the account: KeepLoginKeys or RevokeLoginKeys", nil)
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
		return storesNothing(err)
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

	next := link.Password{Account: l.Session().Account(), Secret: will.Clone()}
	if !c.wipeLater(next.Secret.Wipe) {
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
		next.Secret.Wipe()
		if failure.Code == ErrAccessDenied {
			failure.Message = "the server did not accept the old password, so the password is the same as before"
		}
	case ctx.Err() == nil:
		tried := c.exchange.Try(ctx, next)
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
		failure.Message += "; nobody knows which password is in effect: a login with the new one tells"
	}
	return failure
}

func secretOf(text string) crypto.Secret {
	raw := []byte(text)
	defer clear(raw)
	return crypto.NewSecret(raw)
}

// wipeLater keeps what clears a secret for the end of the client. When the client is closed
// already, it runs at once, and the answer is false.
func (c *Client) wipeLater(wipe func()) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		wipe()
		return false
	}
	c.wipe = append(c.wipe, wipe)
	return true
}

// adopt logs in with a new password from now on. A login key that is still in use stays. It may
// run on the goroutine that reads the connection.
func (c *Client) adopt(next link.Password, keys LoginKeys) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, hasKey := c.with.(link.Key); c.closed || hasKey && keys == KeepLoginKeys {
		return
	}
	c.with = next
	// It refuses only what is no credential.
	_ = c.exchange.SetCredentials(next)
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

// endsOwnSession reports whether a request ends the session that it is sent in. After it the
// server reads nothing more from the connection, so the next request needs another one.
func endsOwnSession(request *named.Request, l *link.Link) bool {
	switch request.Op() {
	case "logout":
		return true
	case "kick_sessions":
		user, _ := tree.TextOf(request.Get("user"))
		name, err := account.Normalize(user)
		return err == nil && name == l.Session().Account() && request.Get("session") == nil
	}
	return false
}
