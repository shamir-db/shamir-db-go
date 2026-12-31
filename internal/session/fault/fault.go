// Package fault holds the errors of the session layer.
package fault

import (
	"encoding/hex"
	"strconv"
	"strings"
)

// Kind says who is at fault.
type Kind uint8

const (
	// Local is a mistake of the caller, or a failure of the clock, the random source or a signer.
	Local Kind = iota + 1
	// Transport is a connection that broke or was closed.
	Transport
	// Protocol is a peer that sent what the protocol does not allow.
	Protocol
	// Refused is a server that refused the login, the reconnect or the request.
	Refused
	// Identity is a server that did not prove to be the expected one.
	Identity
)

// String names the kind.
func (k Kind) String() string {
	switch k {
	case Local:
		return "local"
	case Transport:
		return "transport"
	case Protocol:
		return "protocol"
	case Refused:
		return "refused"
	case Identity:
		return "server identity"
	default:
		return "unknown"
	}
}

// Codes the client gives itself. A refusal of the server carries the server's own code.
const (
	CodeInput          = "invalid_input"
	CodeAccount        = "invalid_username"
	CodePassword       = "invalid_password"
	CodeEnvironment    = "environment"
	CodeSigner         = "signer_failed"
	CodeCanceled       = "canceled"
	CodeWrongState     = "wrong_state"
	CodeClosed         = "connection_closed"
	CodeEnded          = "connection_ended"
	CodeIO             = "io_failed"
	CodeTruncated      = "truncated_frame"
	CodeTooLarge       = "frame_too_large"
	CodeLayout         = "invalid_layout"
	CodeKDF            = "kdf_params_rejected"
	CodeExpired        = "challenge_expired"
	CodeMismatch       = "session_mismatch"
	CodeQueryVersion   = "query_version_incompatible"
	CodeSequence       = "sequence_exhausted"
	CodeLoginRefused   = "login_refused"
	CodePrimaryLogin   = "primary_login_required"
	CodeReconnect      = "reconnect_refused"
	CodeReconnectBusy  = "reconnect_in_progress"
	CodePinMismatch    = "pin_mismatch"
	CodeSignature      = "identity_sig_invalid"
	CodeServerProof    = "server_authentication_failed"
	CodeUnknownServer  = "unknown_server"
	CodePinStoreChange = "pin_store_changed"
)

// Targets for errors.Is. The first five match every error of their kind, a
// target without a kind matches its code.
var (
	ErrLocal     error = &Error{Kind: Local}
	ErrTransport error = &Error{Kind: Transport}
	ErrProtocol  error = &Error{Kind: Protocol}
	ErrRefused   error = &Error{Kind: Refused}
	ErrIdentity  error = &Error{Kind: Identity}

	ErrWrongState error = &Error{Code: CodeWrongState}
	// ErrClosed is a close the peer announced, ErrEnded a stream that ended
	// between two frames without a word.
	ErrClosed       error = &Error{Kind: Transport, Code: CodeClosed}
	ErrEnded        error = &Error{Kind: Transport, Code: CodeEnded}
	ErrTooLarge     error = &Error{Code: CodeTooLarge}
	ErrLayout       error = &Error{Kind: Protocol, Code: CodeLayout}
	ErrKDFRejected  error = &Error{Kind: Protocol, Code: CodeKDF}
	ErrExpired      error = &Error{Kind: Protocol, Code: CodeExpired}
	ErrQueryVersion error = &Error{Kind: Protocol, Code: CodeQueryVersion}
	ErrLoginRefused error = &Error{Kind: Refused, Code: CodeLoginRefused}
	// ErrPrimaryLoginRequired says that only a login helps, ErrReconnectRefused
	// that another try after a pause can still continue the session, and
	// ErrReconnectBusy that another reconnect of the session is under way.
	ErrPrimaryLoginRequired error = &Error{Kind: Refused, Code: CodePrimaryLogin}
	ErrReconnectRefused     error = &Error{Kind: Refused, Code: CodeReconnect}
	ErrReconnectBusy        error = &Error{Kind: Local, Code: CodeReconnectBusy}
	ErrPinMismatch          error = &Error{Kind: Identity, Code: CodePinMismatch}
	ErrIdentitySignature    error = &Error{Kind: Identity, Code: CodeSignature}
	ErrServerProof          error = &Error{Kind: Identity, Code: CodeServerProof}
	ErrUnknownServer        error = &Error{Kind: Identity, Code: CodeUnknownServer}
)

// Error is every error of the session layer. It never holds a secret.
type Error struct {
	Kind Kind
	// Code is the server's code for Refused where the server sent one, else one of the Code constants.
	Code string
	// Step names the message at hand, for example "auth_ok".
	Step string
	// Detail explains the failure to a person.
	Detail string
	// Late says of CodeExpired that the measured time has run out, so another try can help.
	Late bool
	// Server is set when Kind is Identity and the server showed a key.
	Server *Server
	// Err is the cause, if there is one.
	Err error
}

// Server is what a login learned about a server it did not accept.
type Server struct {
	// PresentedPin is SHA-256 of the public key the server showed.
	PresentedPin [32]byte
	// Rotation is the verified change of the pinned key to the shown one, or nil.
	// It is not consent: compare NewPin with a trusted source first.
	Rotation *Rotation
}

// Rotation is a change of the server's key, signed by the old key.
type Rotation struct {
	PreviousPin [32]byte
	NewPin      [32]byte
	// UntilNS is the end of the overlap in Unix nanoseconds.
	UntilNS uint64
}

// New returns an error without a cause.
func New(kind Kind, code, step, detail string) *Error {
	return &Error{Kind: kind, Code: code, Step: step, Detail: detail}
}

// Wrap returns an error with a cause.
func Wrap(kind Kind, code, step, detail string, cause error) *Error {
	return &Error{Kind: kind, Code: code, Step: step, Detail: detail, Err: cause}
}

// maxPrintedCode bounds how much of a code the server chose is printed.
const maxPrintedCode = 64

// Error describes the failure without secrets.
func (e *Error) Error() string {
	var b strings.Builder
	b.WriteString("shamir session: ")
	if e.Step != "" {
		b.WriteString(e.Step)
		b.WriteString(": ")
	}
	b.WriteString(e.Kind.String())
	if e.Code != "" {
		code := e.Code
		if len(code) > maxPrintedCode {
			code = code[:maxPrintedCode]
		}
		b.WriteString(" [")
		// The server chose the code: quote what is not plain text.
		quoted := strconv.QuoteToASCII(code)
		b.WriteString(quoted[1 : len(quoted)-1])
		b.WriteByte(']')
	}
	if e.Detail != "" {
		b.WriteString(": ")
		b.WriteString(e.Detail)
	}
	if e.Server != nil {
		b.WriteString(" (presented pin ")
		b.WriteString(hex.EncodeToString(e.Server.PresentedPin[:]))
		b.WriteByte(')')
	}
	if e.Err != nil {
		b.WriteString(": ")
		b.WriteString(e.Err.Error())
	}
	return b.String()
}

// Unwrap returns the cause.
func (e *Error) Unwrap() error { return e.Err }

// Is matches a target whose kind and code are each empty or equal.
func (e *Error) Is(target error) bool {
	t, ok := target.(*Error)
	return ok && (t.Kind == 0 || t.Kind == e.Kind) && (t.Code == "" || t.Code == e.Code)
}
