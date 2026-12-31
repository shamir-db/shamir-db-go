package shamir

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/shamir-db/shamir-db-go/internal/ids/dictionary"
	"github.com/shamir-db/shamir-db-go/internal/ids/naming"
	"github.com/shamir-db/shamir-db-go/internal/ids/outcome"
	"github.com/shamir-db/shamir-db-go/internal/named"
	"github.com/shamir-db/shamir-db-go/internal/session/fault"
	"github.com/shamir-db/shamir-db-go/internal/transport/keeper"
	"github.com/shamir-db/shamir-db-go/internal/transport/link"
	"github.com/shamir-db/shamir-db-go/value"
)

// Code is the word for what went wrong. It is an error itself, so that errors.Is finds it in
// an *Error:
//
//	if errors.Is(err, shamir.ErrNotFound) { ... }
//
// The server has more codes than there are constants here; Code("rename_index_failed") works
// for each of them.
type Code string

// Error gives the word with the name of the package before it.
func (c Code) Error() string { return "shamir: " + string(c) }

// Codes of this client.
const (
	// ErrInvalid: the request, the address or an option is wrong. Nothing was sent; a
	// session exchange step used out of order is also reported this way.
	ErrInvalid Code = "invalid_input"
	// ErrClosed: this program has closed the client.
	ErrClosed Code = "closed"
	// ErrCanceled: the context of the call has ended. Its own error is in the chain too.
	ErrCanceled Code = "canceled"
	// ErrConnection: there was no connection, or it broke; low-level close, end, I/O and
	// truncated-frame causes are reported with this public code too.
	ErrConnection Code = "connection_failed"
	// ErrProtocol: the server has sent what this client does not understand, including a bad
	// wire layout, KDF parameters, session binding or request sequence.
	ErrProtocol Code = "protocol_violation"
	// ErrDecode: a result does not fit the Go type it is decoded into.
	ErrDecode Code = "decode_failed"
	// ErrLoginRefused: a password proof was judged wrong, or a key is unknown, wrong or revoked,
	// or has all its sessions in use.
	// A silent close before judgment is ErrLoginSilent; a close after acceptance is ErrLoginFull.
	ErrLoginRefused Code = "login_refused"
	// ErrLoginSilent: no proof was judged and the login may be retried. It can still mean a
	// permanent authority, version or binding mismatch, or a locked account.
	ErrLoginSilent Code = "login_silent"
	// ErrLoginFull: proof was accepted but admission failed, mostly because sessions are full;
	// shutdown or account changes can have the same result. It may be retried.
	ErrLoginFull Code = "login_full"
	// ErrInvalidPassword: the new password is too weak. It needs 12 characters at least and
	// 1024 at most, and is neither only white space nor one character repeated. The server
	// never sees it, so only the client can tell.
	ErrInvalidPassword Code = "invalid_password"
	// ErrInvalidUsername: the account name is invalid before login.
	ErrInvalidUsername Code = "invalid_username"
	// ErrEnvironment: the local clock or pin store failed.
	ErrEnvironment Code = "environment"
	// ErrSigner: the login-key signer failed.
	ErrSigner Code = "signer_failed"
	// ErrFrameTooLarge: a request of this program is larger than a frame. A server that sends such a
	// frame breaks the protocol: ErrProtocol.
	ErrFrameTooLarge Code = "frame_too_large"
	// ErrChallengeExpired: a signed short-lived challenge expired. It is Retryable when the proof
	// was late; else the clock of this computer is wrong.
	ErrChallengeExpired Code = "challenge_expired"
	// ErrQueryVersionIncompatible: client and server have no compatible query version.
	ErrQueryVersionIncompatible Code = "query_version_incompatible"
	// ErrPrimaryLoginRequired: the session ended and needs a new login.
	ErrPrimaryLoginRequired Code = "primary_login_required"
	// ErrReconnectRefused: reconnect was refused or another reconnect is in progress; retry later.
	ErrReconnectRefused Code = "reconnect_refused"
	// ErrIdentitySignature: the server identity signature did not verify. Treat this and
	// ErrPinMismatch as a possible attack; stop and investigate before trusting the server.
	ErrIdentitySignature Code = "identity_sig_invalid"
	// ErrServerAuthentication: the server did not prove knowledge of the account key.
	ErrServerAuthentication Code = "server_authentication_failed"
	// ErrUnknownServer: there is no pin of the server yet. ErrPinRotated: the server has
	// another key than that of the pin, which has signed the change; TrustRotation follows
	// it. ErrPinMismatch: it is another server, or somebody in its place. Treat either
	// ErrIdentitySignature or ErrPinMismatch as a possible attack; Error.ServerPin has the
	// pin that the server has shown, and is nil when the store has another pin than WithPin
	// and nothing was asked of the server.
	ErrUnknownServer Code = "unknown_server"
	ErrPinRotated    Code = "pin_rotated"
	ErrPinMismatch   Code = "pin_mismatch"
	// ErrCertificate: the TLS certificate of the server is not one of WithRoots.
	ErrCertificate Code = "certificate_rejected"
	// ErrJournalGap: the journal of the repository does not have all changes that were asked
	// for, see Error.Gap.
	ErrJournalGap Code = "journal_gap"
	// ErrSlowReader: a subscription has ended because its events were not read fast enough.
	ErrSlowReader Code = "slow_consumer"
	// ErrSubscriptionEnded: the server has ended a subscription and gives no reason.
	ErrSubscriptionEnded Code = "subscription_ended"
	// ErrJobFailed: a job of the server that was waited for has ended, and not well, or
	// nothing moves it any more.
	ErrJobFailed Code = "job_failed"
)

// Codes of the server that programs ask for most.
const (
	// ErrAccessDenied: the user has no right to this database, repository, table or function.
	// ErrPermissionDenied: the request is for a superuser, or needs a login of the last five
	// minutes.
	ErrAccessDenied     Code = "access_denied"
	ErrPermissionDenied Code = "permission_denied"
	// ErrNotFound: there is no such thing. It is also the error of Fetch and Decode when one
	// record is wanted and there is none.
	ErrNotFound Code = "not_found"
	// ErrAlreadyExists: the name is taken; IfNotExists makes that a success.
	ErrAlreadyExists Code = "exists"
	// ErrUnknownDatabase, ErrUnknownRepo, ErrUnknownTable: there is none of this name. A table
	// that the user may not read looks the same.
	ErrUnknownDatabase Code = "unknown_db"
	ErrUnknownRepo     Code = "unknown_repo"
	ErrUnknownTable    Code = "unknown_table"
	// ErrStillReferenced: it is not empty, or something else needs it; see the steps Cascade.
	ErrStillReferenced Code = "still_referenced"
	// ErrValidation: a rule of the table or a limit of the batch refuses the request.
	// ErrInvalidRequest: the operation is not possible in this way or at this place.
	ErrValidation     Code = "validation"
	ErrInvalidRequest Code = "invalid_request"
	// ErrUniqueViolation: another record has these values of a unique index.
	// ErrForeignKeyViolation: a field points at no record, or records still point at this one.
	ErrUniqueViolation     Code = "unique_violation"
	ErrForeignKeyViolation Code = "fk_violation"
	// ErrVersionConflict: somebody has changed the record since the version that
	// ExpectedVersion names. ErrTransactionConflict: another transaction was faster, see
	// Error.Restart.
	ErrVersionConflict     Code = "version_conflict"
	ErrTransactionConflict Code = "tx_conflict"
	// ErrTransactionNotFound: the transaction is over, for example with its connection.
	ErrTransactionNotFound Code = "tx_not_found"
	// ErrConfirmationRequired: the operation destroys something or gives rights, and its step
	// Confirm is missing.
	ErrConfirmationRequired Code = "hmac_required"
	// ErrReadOnly: the server is a replica and takes writes only from its leader.
	ErrReadOnly Code = "read_only_replica"
	// ErrLockTimeout: another transaction has held a lock for too long. ErrTimeout: the batch
	// took longer than query.MaxExecutionTime allows.
	ErrLockTimeout Code = "lock_timeout"
	ErrTimeout     Code = "timeout"
	// ErrResultTooLarge: the results are larger than query.MaxResultSize. What the batch has
	// written may be in effect. A Cursor reads more.
	ErrResultTooLarge Code = "result_too_large"
	// ErrServerBusy: the server has too much to do at once; try again later.
	ErrServerBusy Code = "server_busy"
	// ErrRateLimited: the session has sent more requests than the server takes in a second. The
	// client waits a moment and sends such a request again until its context ends, so this is
	// never the Code of an error: errors.Is finds it behind that of what has ended the waiting.
	ErrRateLimited Code = "rate_limited"
	// ErrCursorNotFound: the cursor was read to its end or closed, or its session is over.
	// ErrCursorExpired: nobody has asked it for a page for too long; or the place where
	// admin.ReadLog or admin.ReadAudit was to go on is gone: begin again without After.
	ErrCursorNotFound Code = "cursor_not_found"
	ErrCursorExpired  Code = "cursor_expired"
	// ErrSessionExpired: the session has come to its end. The next request opens another one.
	ErrSessionExpired Code = "session_expired"
	// ErrResyncRequired: this replica needs a new first copy, see Client.WaitReplica.
	ErrResyncRequired Code = "resync_required"

	// ErrDictionaryMismatch: the ids of the field names belong to a dictionary that the server
	// does not have any more. It was started again, or the repository was replaced: the code does
	// not say which. The client sends a request once more with the present ids where it may.
	ErrDictionaryMismatch Code = "dictionary_mismatch"
	// ErrRepositoryReplaced: the repository is another one now, under the same name. Versions
	// and positions of the former one mean nothing in it.
	ErrRepositoryReplaced Code = "repository_replaced"
	// ErrTransactionRollbackOnly: a batch of the transaction was refused or has no answer, so
	// only Tx.Rollback is left.
	ErrTransactionRollbackOnly Code = "tx_rollback_only"
)

// Outcome says what a request that failed has left on the server.
type Outcome uint8

const (
	// OutcomeUnknown: some or all of it may be in effect, or nothing. What is there now is in
	// effect. What is missing may still come, because the server may be at work on it: so send
	// again only what does no harm twice, such as an insert with a key that a unique index
	// keeps, see query.InsertOp.OnConflictSelect.
	OutcomeUnknown Outcome = iota
	// NotApplied: nothing of it is in effect, which the client can prove. Send it again
	// when Error.Retryable says so; otherwise correct first what the code names.
	NotApplied
	// Applied: all of it was carried out and only a later step failed. Do not send it
	// again.
	Applied
)

// String is "applied", "not applied" or "outcome unknown".
func (o Outcome) String() string {
	switch o {
	case NotApplied:
		return "not applied"
	case Applied:
		return "applied"
	default:
		return "outcome unknown"
	}
}

func outcomeOf(o outcome.Outcome) Outcome {
	switch o {
	case outcome.NotApplied:
		return NotApplied
	case outcome.Applied:
		return Applied
	default:
		return OutcomeUnknown
	}
}

// Error is every error of a Client.
type Error struct {
	Code Code
	// Message says what is wrong in words. It shows names of the request, never values.
	Message string
	// Place is where in the request: `operation "orders", record 3, field "address.city"`.
	Place string
	// Outcome is what the request has left on the server.
	Outcome Outcome
	// Retryable: the same request can succeed later without anything else being done, at
	// once or after a pause. It is never set when a write may be in effect.
	Retryable bool
	// Restart: a conflict proved that the transaction's non-administrative work was not applied,
	// so it can be rerun in a new transaction, reads too. Transact does this only while no later
	// administrative operation or commit has intervened. For a manual Begin, later administrative
	// work or a later commit can invalidate an earlier Restart: administrative work takes effect at
	// once, and a subsequent commit may apply the transaction.
	Restart bool
	// restartTx is a transaction-private key marking a conflict from its origin.
	restartTx *Tx
	// Gap says what the journal of a repository lacks, with ErrJournalGap.
	Gap *Gap
	// Fault is all that the server has said, nil when it has not refused the request.
	Fault *Fault
	// Transaction is what became of a transaction that was not committed.
	Transaction *Transaction
	// ServerPin is set only when the server has proved the key it showed.
	ServerPin *Pin
	// NotBefore is set when a password was sent and the connection broke before an answer:
	// the client sends it once more, but not before this moment, because the server counts
	// wrong passwords. SetCredentials ends the wait.
	NotBefore time.Time
	// Requested, VisibleThrough and BlockingVersion are the exact values in an
	// as_of_visibility_timeout reply; they are zero for other errors.
	Requested, VisibleThrough, BlockingVersion uint64
	// Err is the cause, if there is one.
	Err error
}

// Error describes the failure and its outcome.
func (e *Error) Error() string {
	var text strings.Builder
	text.WriteString("shamir: ")
	if e.Place != "" {
		text.WriteString(e.Place + ": ")
	}
	text.WriteString(e.Message)
	fmt.Fprintf(&text, " [%s, %s]", string(e.Code), e.Outcome)
	return text.String()
}

// Unwrap gives Err, for errors.Is and errors.As.
func (e *Error) Unwrap() error { return e.Err }

// Is matches the Code of the error, and those of the faults behind it.
func (e *Error) Is(target error) bool {
	code, ok := target.(Code)
	return ok && (code == e.Code || e.Fault.has(code))
}

// Fault is a refusal of the server with names in the place of its numbers.
type Fault struct {
	Code Code
	// Repo and Path are the refused field. A part of the path without a name is empty;
	// then PathIDs has the numbers of the whole path.
	Repo    string
	Path    []string
	PathIDs []uint64
	// Operations are the aliases of the refused operation, from the outermost batch
	// inwards, Column is an output column of it.
	Operations []string
	Column     string
	// Row is the record of the operation, Turn that of a loop, both counted from 0, and
	// Limit the limit that was passed. They are nil when the server does not say them.
	Row, Turn, Limit *uint64
	// Member is the number of a member of the request that the server could not read, as its
	// wire dictionary has it.
	Member *uint64
	// Unnamed says in words what the client has no name for: "the operation [1 9]". It is
	// empty but for a request that the client has written wrongly.
	Unnamed string
	// Faults are the refusals behind this one, one for each field.
	Faults []Fault
}

func (f *Fault) has(code Code) bool {
	if f == nil {
		return false
	}
	for i := range f.Faults {
		if f.Faults[i].Code == code || f.Faults[i].has(code) {
			return true
		}
	}
	return f.Code == code
}

func faultOf(f *naming.Fault) *Fault {
	out := &Fault{
		Code: Code(f.Code), Repo: f.Repo, Path: f.Path, PathIDs: f.PathIDs, Operations: f.Operations, Column: f.Column,
		Row: f.Row, Turn: f.Turn, Limit: f.Limit, Member: f.GrammarMember, Unnamed: unnamedOf(f),
	}
	for _, leaf := range f.Faults {
		out.Faults = append(out.Faults, *faultOf(leaf))
	}
	return out
}

func unnamedOf(f *naming.Fault) string {
	var parts []string
	if f.RepoSlot != nil {
		parts = append(parts, fmt.Sprintf("the repository %d", *f.RepoSlot))
	}
	if f.OperationSlots != nil {
		parts = append(parts, fmt.Sprintf("the operation %d", f.OperationSlots))
	}
	if f.ColumnSlot != nil {
		parts = append(parts, fmt.Sprintf("the column %d", *f.ColumnSlot))
	}
	return strings.Join(parts, ", ")
}

// place says where in the request a fault is. With one refused field it is that field.
func (f *Fault) place() string {
	var parts []string
	if len(f.Operations) > 0 {
		parts = append(parts, fmt.Sprintf("operation %q", strings.Join(f.Operations, ".")))
	}
	if f.Turn != nil {
		parts = append(parts, fmt.Sprintf("turn %d", *f.Turn))
	}
	field := f
	if f.Path == nil && len(f.Faults) == 1 {
		field = &f.Faults[0]
	}
	for _, row := range []*uint64{f.Row, field.Row} {
		if row != nil {
			parts = append(parts, fmt.Sprintf("record %d", *row))
			break
		}
	}
	if f.Column != "" {
		parts = append(parts, fmt.Sprintf("column %q", f.Column))
	}
	switch {
	case field.Path != nil && field.PathIDs == nil:
		parts = append(parts, fmt.Sprintf("field %q", strings.Join(field.Path, ".")))
	case field.PathIDs != nil:
		parts = append(parts, fmt.Sprintf("the field with the ids %d", field.PathIDs))
	}
	if repo := field.Repo; repo != "" && (repo != "main" || field.Path == nil && field.PathIDs == nil) {
		parts = append(parts, fmt.Sprintf("repository %q", repo))
	}
	if f.Member != nil {
		parts = append(parts, fmt.Sprintf("member %d of the wire dictionary", *f.Member))
	}
	if f.Unnamed != "" {
		parts = append(parts, f.Unnamed)
	}
	return strings.Join(parts, ", ")
}

// vague says what may stand behind a code that the server gives for many reasons. It sends
// no words, so without a detail beside the code only its log has the reason.
var vague = map[Code]string{
	ErrValidation:           "a rule of the table, a field name that the server keeps for itself, or a limit of the batch such as query.MaxQueries",
	ErrInvalidRequest:       "an operation that is not possible in this way or at this place",
	"unsupported_operation": "the server does not do this, at least not in this combination",
	"internal":              "a failure inside of the server",
}

// hint is what to add to the words of a refusal that names nothing.
func (f *Fault) hint() string {
	why := vague[f.Code]
	if why == "" || f.place() != "" || len(f.Faults) > 0 || f.Limit != nil {
		return ""
	}
	return ": " + why + "; the server says no more here, its log has the reason"
}

// refusalOf is the error of a request that the server has refused or not committed.
func refusalOf(r *naming.Refusal) *Error {
	f := faultOf(r.Fault)
	e := &Error{
		Code: f.Code, Message: r.Message, Place: f.place(), Outcome: outcomeOf(r.Outcome), Retryable: r.Retryable, Fault: f,
		Requested: r.Requested, VisibleThrough: r.VisibleThrough, BlockingVersion: r.BlockingVersion,
	}
	switch members := r.Transaction.(type) {
	case map[string]any:
		e.Transaction = transactionOf(members)
	case value.Object:
		// The reply was named for a text.
		named := make(map[string]any, len(members))
		for _, member := range members {
			named[member.Name] = member.Value
		}
		e.Transaction = transactionOf(named)
	}
	e.Message += f.hint()
	for i := range f.Faults {
		between := ", "
		if i == 0 {
			between = ": "
		}
		e.Message += between + string(f.Faults[i].Code)
		// The field of a single one is in Place already.
		if place := f.Faults[i].place(); place != "" && len(f.Faults) > 1 {
			e.Message += " (" + place + ")"
		}
	}
	return e
}

// invalid is an error of the caller: nothing was sent.
func invalid(message string, cause error) *Error {
	return &Error{Code: ErrInvalid, Message: message, Outcome: NotApplied, Err: cause}
}

// failed makes the public error of what a request met on its way. outcome is what it has
// left on the server when the error does not say it.
func failed(err error, effects outcome.Effects, left Outcome) *Error {
	var names *dictionary.Error
	if errors.As(err, &names) {
		// Nothing of the request itself was sent, or its reply is there and has no names.
		e := *failed(names.Err, effects, left)
		e.Message, e.Outcome, e.Err = names.Error(), left, err
		// To register a name twice does no more than once, so a lost answer is no obstacle.
		e.Retryable = (e.Retryable || e.Code == ErrConnection) && left == NotApplied
		if errors.Is(err, dictionary.ErrReplaced) {
			e.Code = ErrDictionaryMismatch
		}
		return &e
	}
	var known *Error
	if errors.As(err, &known) {
		return known
	}
	e := &Error{Code: ErrProtocol, Message: err.Error(), Outcome: left, Err: err}
	var request *link.RequestError
	if errors.As(err, &request) {
		e.Outcome = NotApplied
		if request.Outcome != link.NotApplied {
			e.Outcome = outcomeOf(effects.WithoutReply())
		}
	}
	var form *named.Error
	var cause *fault.Error
	var opening *link.OpenError
	var password *keeper.RefusedError
	var loginCause *fault.Error
	if errors.As(err, &opening) && errors.Is(err, fault.ErrLoginRefused) &&
		(opening.Stage == link.StageSilent || opening.Stage == link.StageAccepted) {
		// These stages are distinct: no credentials were judged at StageSilent, while
		// StageAccepted means the credentials were accepted but admission failed.
		if opening.Stage == link.StageSilent {
			e.Code, e.Message, e.Retryable = ErrLoginSilent, "the server closed before judging the login; try again later", true
			if errors.As(opening.Err, &loginCause) && loginCause.Detail != "" {
				e.Message += ": " + loginCause.Detail
			}
		} else {
			e.Code, e.Message, e.Retryable = ErrLoginFull, "credentials were accepted but admission failed; try again later", true
			if errors.As(opening.Err, &loginCause) && loginCause.Detail != "" {
				e.Message += ": " + loginCause.Detail
			}
		}
		e.Err = err
		return e
	}
	if errors.As(err, &password) {
		defer func() {
			// Until then every call gives the same answer without a connection.
			e.Message, e.Retryable, e.NotBefore = password.Error(), false, password.Again
		}()
	}
	switch {
	case errors.Is(err, link.ErrClosed):
		e.Code, e.Message = ErrClosed, "the client was closed"
	case errors.As(err, &cause) && cause.Code != fault.CodeCanceled:
		e.take(cause)
	case cause != nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded):
		e.Code, e.Message = ErrCanceled, "nobody waits for the answer any more"
		if cause != nil && cause.Step == "connect" {
			// It says what the attempts to connect have met.
			e.Message = cause.Detail
		}
	case errors.As(err, &form):
		e.Code, e.Place, e.Message = ErrInvalid, form.Path, form.Message
	}
	if request != nil && request.Refusal != nil {
		e.held()
	}
	return e
}

// held says that the request was kept back, because the server had too many of the session, when
// something else has ended the waiting. The server has not looked at it.
func (e *Error) held() {
	e.Message += "; the server had more requests of this session than it takes in a second (rate_limited), so this one was waiting"
	e.Err = errors.Join(e.Err, ErrRateLimited)
	e.Retryable = e.Retryable || e.Code == ErrCanceled
}

// take reads an error of the session or of the connection.
func (e *Error) take(cause *fault.Error) {
	e.Code = Code(cause.Code)
	switch cause.Kind {
	case fault.Local:
		switch cause.Code {
		case fault.CodeInput:
			e.Code = ErrInvalid
		case fault.CodeAccount:
			e.Code = ErrInvalidUsername
		case fault.CodePassword:
			e.Code = ErrInvalidPassword
		case fault.CodeEnvironment:
			e.Code = ErrEnvironment
		case fault.CodeSigner:
			e.Code = ErrSigner
		case fault.CodeWrongState:
			e.Code = ErrInvalid
		case fault.CodeTooLarge:
			e.Code = ErrFrameTooLarge
		case fault.CodeSequence:
			e.Code = ErrProtocol
		case fault.CodeReconnectBusy:
			e.Code, e.Retryable = ErrReconnectRefused, e.Outcome == NotApplied
		}
	case fault.Transport:
		e.Code, e.Retryable = ErrConnection, e.Outcome == NotApplied
	case fault.Protocol:
		switch cause.Code {
		case fault.CodeExpired:
			e.Code, e.Retryable = ErrChallengeExpired, cause.Late && e.Outcome == NotApplied
		case fault.CodeQueryVersion:
			e.Code = ErrQueryVersionIncompatible
		default:
			e.Code = ErrProtocol
		}
	case fault.Refused:
		switch cause.Code {
		case fault.CodePrimaryLogin:
			e.Code, e.Retryable = ErrPrimaryLoginRequired, e.Outcome == NotApplied
		case fault.CodeReconnect:
			e.Code, e.Retryable = ErrReconnectRefused, e.Outcome == NotApplied
		case "session_expired", "session_invalidated":
			e.Retryable = e.Outcome == NotApplied
		}
	case fault.Identity:
		if cause.Code == fault.CodePinStoreChange {
			e.Code = ErrPinChanged
		}
	}
	if cause.Detail != "" {
		e.Message = cause.Detail
		if cause.Err != nil {
			e.Message += ": " + cause.Err.Error()
		}
	}
	if cause.Server != nil {
		pin := Pin(cause.Server.PresentedPin)
		e.ServerPin = &pin
		if cause.Server.Rotation != nil {
			e.Code = ErrPinRotated
		}
		e.Message += "; the server has shown the pin " + pin.String()
	}
}
