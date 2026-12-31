package shamir

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"errors"
	"fmt"
	"strings"
	"unicode"

	"github.com/shamir-db/shamir-db-go/admin"
	"github.com/shamir-db/shamir-db-go/internal/ids/naming"
	"github.com/shamir-db/shamir-db-go/internal/ids/outcome"
	"github.com/shamir-db/shamir-db-go/internal/named"
	"github.com/shamir-db/shamir-db-go/internal/named/draft"
	"github.com/shamir-db/shamir-db-go/internal/named/form"
	"github.com/shamir-db/shamir-db-go/internal/named/tree"
	"github.com/shamir-db/shamir-db-go/internal/session/account"
	"github.com/shamir-db/shamir-db-go/internal/session/credential"
	"github.com/shamir-db/shamir-db-go/internal/session/crypto"
	"github.com/shamir-db/shamir-db-go/internal/session/login"
	"github.com/shamir-db/shamir-db-go/internal/transport/link"
	"github.com/shamir-db/shamir-db-go/query"
	"github.com/shamir-db/shamir-db-go/receipt"
	"github.com/shamir-db/shamir-db-go/value"
)

const maxAuthKeyLabelBytes = 128

type authKeyAdded struct {
	Key receipt.AuthKey `shamir:"key"`
}

// GenerateSigner makes a new login key for Client.EnrollKey. seed is the key itself: a program
// keeps its 32 bytes where nobody else can read them, gives them to NewSigner at its next
// start, and clears this copy.
func GenerateSigner() (signer Signer, seed []byte, err error) {
	seed = make([]byte, ed25519.SeedSize)
	if err := crypto.Random(nil, seed); err != nil {
		return nil, nil, failed(err, outcome.Effects{}, NotApplied)
	}
	if signer, err = NewSigner(seed); err != nil {
		return nil, nil, err
	}
	return signer, seed, nil
}

// LoginKey is a login key that the server has taken. A program remembers its Account and its
// ID beside the seed of the key.
type LoginKey struct {
	receipt.AuthKey
	// Account is the one that the key opens.
	Account string

	signer Signer
}

// Credentials log in with the key, now in Client.SetCredentials and later in Open.
func (k LoginKey) Credentials() Credentials { return Key(k.Account, k.ID, k.signer) }

// Format shows which key it is, whatever the verb is.
func (k LoginKey) Format(state fmt.State, _ rune) {
	_, _ = fmt.Fprintf(state, "shamir.LoginKey{account: %q, id: %q, label: %q}", k.Account, k.ID, k.Label)
}

// EnrollKey gives the account of this client a login key: the server asks for a signature, and
// the key makes it, so that nobody can enroll a key that he does not have. The label is for
// people who look at the list of keys. With admin.ForUser a superuser does it for another user,
// also for one who has lost his password.
//
//	signer, seed, err := shamir.GenerateSigner()
//	...
//	key, err := client.EnrollKey(ctx, signer, "laptop of Ann")
//	...
//	err = client.SetCredentials(key.Credentials())
//
// The server wants a login that is younger than five minutes for everything about login keys,
// else it refuses with ErrPermissionDenied: a program that has run for longer opens another
// client for it. An account has 8 keys in use at most.
//
// Store the seed before the call: when the answer is lost, the server may have the key already.
// To enroll a key twice does no more than once, so the call can be repeated when the error has
// OutcomeUnknown, also when the key is the last one that the account may have.
// admin.ListAuthKeysRequest and admin.RevokeAuthKeyRequest are for Client.Do.
func (c *Client) EnrollKey(ctx context.Context, signer Signer, label string, options ...admin.KeyOption) (*LoginKey, error) {
	if signer == nil {
		return nil, invalid("the login key is missing: GenerateSigner makes one", nil)
	}
	public := signer.PublicKey()
	begin, err := authKeyEnrollmentRequest(public[:], label, options)
	if err != nil {
		return nil, err
	}
	begun, err := c.run(ctx, begin, naming.Values)
	if err != nil {
		if errors.Is(err, ErrValidation) && ctx.Err() == nil {
			// The account has all the keys that it may have. An earlier call that lost its answer
			// may have enrolled this one as the last of them.
			if key := c.enrolled(ctx, begun.link, begin, signer, options); key != nil {
				return key, nil
			}
		}
		return nil, aboutKeys(changesNothing(err))
	}
	// The pin of the server and the account are those of the session, never of the reply.
	session := begun.link.Session()
	owner, err := ownerOf(begin, session)
	if err != nil {
		return nil, failed(err, outcome.Effects{}, NotApplied)
	}
	enrollment, err := session.EnrollOwnKey()
	if user, isOther := tree.TextOf(begin.Get("for_user")); isOther {
		enrollment, err = session.EnrollKeyFor(user)
	}
	if err != nil {
		return nil, failed(err, outcome.Effects{}, NotApplied)
	}
	challenge := credential.EnrollmentChallenge{ID: text(begun.reply.Get("challenge_id")), ExpiresAtNS: unsigned(begun.reply.Get("expires_at_ns"))}
	challenge.Nonce, _ = begun.reply.Get("nonce").([]byte)
	transcript, err := enrollment.Transcript(public, challenge)
	if err != nil {
		return nil, failed(err, outcome.Effects{}, NotApplied)
	}
	signature, err := credential.Sign(ctx, signer, transcript)
	if err != nil {
		return nil, failed(err, outcome.Effects{}, NotApplied)
	}
	add, err := authKeyAddRequest(challenge.ID, public[:], signature[:], options)
	if err != nil {
		return nil, err
	}
	added, err := c.run(ctx, add, naming.Values)
	if err != nil {
		var failure *Error
		if errors.As(err, &failure) && failure.Outcome == OutcomeUnknown && ctx.Err() == nil {
			// The list tells, and nothing else can have this key.
			if key := c.enrolled(ctx, begun.link, begin, signer, options); key != nil {
				return key, nil
			}
		}
		return nil, aboutKeys(err)
	}
	key, err := Decode[authKeyAdded](replyOf(added.reply, add, added.scope))
	if err != nil {
		return nil, err
	}
	return &LoginKey{AuthKey: key.Key, Account: owner, signer: signer}, nil
}

// authKeyTarget applies the public options without exposing enrollment requests as admin API.
func authKeyTarget(options []admin.KeyOption) (any, error) {
	request, err := lower(admin.ListAuthKeysRequest(options...))
	if err != nil {
		var mistake *query.Error
		if errors.As(err, &mistake) {
			return nil, unbuilt(&query.Error{Place: "EnrollKey: ForUser", Reason: mistake.Reason})
		}
		return nil, err
	}
	return request.Get("for_user"), nil
}

func authKeyEnrollmentRequest(public []byte, label string, options []admin.KeyOption) (*named.Request, error) {
	target, err := authKeyTarget(options)
	if err != nil {
		return nil, err
	}
	labelPart := form.Part{Tree: label, Err: form.Text(label)}
	switch {
	case labelPart.Err != nil:
	case len(label) > maxAuthKeyLabelBytes:
		labelPart.Err = form.Refuse("the label has more than %d bytes", maxAuthKeyLabelBytes)
	case strings.ContainsFunc(label, unicode.IsControl):
		labelPart.Err = form.Refuse("the label has a control character")
	}
	made := authKeyRequest("BeginAuthKeyEnrollmentRequest", "begin_auth_key_enrollment", target, "algorithm", "public_key", "label")
	made = made.Set("algorithm", "ed25519").
		Put("public_key", keyBytes(public, ed25519.PublicKeySize), "key").
		Put("label", labelPart, "label")
	return lowerAuthKeyRequest(made)
}

func authKeyAddRequest(challenge string, public, signature []byte, options []admin.KeyOption) (*named.Request, error) {
	target, err := authKeyTarget(options)
	if err != nil {
		return nil, err
	}
	made := authKeyRequest("AddAuthKeyRequest", "add_auth_key", target, "challenge_id", "public_key", "signature")
	made = made.Put("challenge_id", draft.Name(challenge, "the challenge"), "challenge").
		Put("public_key", keyBytes(public, ed25519.PublicKeySize), "key").
		Put("signature", keyBytes(signature, ed25519.SignatureSize), "signature")
	return lowerAuthKeyRequest(made)
}

func authKeyRequest(call, op string, target any, members ...string) draft.Object {
	made := draft.Operation("shamir.AuthKeyEnrollment", call, append([]string{"op", "for_user"}, members...)...).Set("op", op).Set("for_user", nil)
	if user, isUser := target.(string); isUser {
		made = made.Put("for_user", draft.Name(user, "a user"), "ForUser")
	}
	return made
}

func lowerAuthKeyRequest(made draft.Object) (*named.Request, error) {
	part := made.Part()
	if part.Err != nil {
		var mistake *form.Mistake
		if errors.As(part.Err, &mistake) {
			return nil, unbuilt(&query.Error{Place: strings.Join(mistake.Steps, ": "), Reason: mistake.Reason})
		}
		return nil, unbuilt(part.Err)
	}
	root, ok := part.Tree.(value.Object)
	if !ok {
		return nil, invalid("the login-key request builder made no object", nil)
	}
	lowered, err := named.New(root)
	if err != nil {
		return nil, unbuilt(err)
	}
	return lowered, nil
}

func keyBytes(bytes []byte, length int) form.Part {
	if len(bytes) != length {
		return form.Part{Err: form.Refuse("it has %d bytes, not %d", length, len(bytes))}
	}
	return form.Part{Tree: append([]byte{}, bytes...)}
}

// ownerOf is the account that a request about login keys is about.
func ownerOf(request *named.Request, session *login.Session) (string, error) {
	if user, isOther := tree.TextOf(request.Get("for_user")); isOther {
		return account.Normalize(user)
	}
	return session.Account(), nil
}

// enrolled looks for the key among those in use that the account of begin has, and gives nil
// when it is not found.
func (c *Client) enrolled(ctx context.Context, l *link.Link, begin *named.Request, signer Signer, options []admin.KeyOption) *LoginKey {
	if l == nil {
		return nil
	}
	owner, err := ownerOf(begin, l.Session())
	if err != nil {
		return nil
	}
	public := signer.PublicKey()
	reply, err := c.Do(ctx, admin.ListAuthKeysRequest(options...))
	if err != nil {
		return nil
	}
	list, err := Decode[receipt.AuthKeys](reply)
	if err != nil {
		return nil
	}
	for _, key := range list.Keys {
		if key.RevokedAt == nil && bytes.Equal(key.PublicKey, public[:]) {
			return &LoginKey{AuthKey: key, Account: owner, signer: signer}
		}
	}
	return nil
}

// aboutKeys says what may stand behind a refusal, which the server does not say.
func aboutKeys(err error) error {
	var failure *Error
	if !errors.As(err, &failure) {
		return err
	}
	switch failure.Code {
	case ErrPermissionDenied:
		failure.Message += ": the login of this session is older than five minutes, so another client is needed for this, " +
			"or the key is for another user and this one is no superuser"
	case ErrValidation:
		failure.Message += "; for a login key it is mostly that the account has 8 of them in use already, which is the most"
	}
	return err
}
