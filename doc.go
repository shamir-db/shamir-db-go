// Package shamir is the client of ShamirDB, a database with a protocol of its own.
//
//	client, err := shamir.Open(ctx, "shamir+tcp://db.example.com:7331",
//		shamir.Password("alice", password), shamir.WithPinFile("pins.json"))
//	if err != nil {
//		return err
//	}
//	defer client.Close(ctx)
//
//	adults, err := shamir.Fetch[[]User](ctx, client, "app",
//		query.From("users").Where(query.Field("age").Gte(18)))
//
// Requests are made by builders: package query for reading and writing records, others for
// the structure of the data and for administration. Execute sends a batch of operations, Run
// and Fetch a single one, Do any request, and DoNamed one that is written as JSON.
//
// # Results
//
// A Result has rows as Go maps with the names of their fields, and the id of each record
// apart from them. Decode makes structs of them; package receipt has the types for what the
// administrative operations answer. Integers, floats and bytes keep their kind and their
// value.
//
// # Errors
//
// Every error is an *Error. Its Code says what is wrong, and errors.Is finds it; its Outcome
// says what is left on the server, which decides what a program does next:
//
//	NotApplied      nothing: send it again if Retryable, else correct what the code names
//	Applied         everything: go on, and do not send it again
//	OutcomeUnknown  read what the request was to change, and send only what is missing
//
// The client sends a request a second time only when it certainly has not run: by itself
// when the field names it was written with were out of date, and otherwise only when
// Limits.Retries asks for it.
//
// # What belongs to a session
//
// Transact runs a function in a transaction of several requests, Begin gives the transaction
// itself. Cursor reads the rows of a query page by page, Subscribe gives the changes of tables
// while they happen, and ChangesSince reads the journal of a repository. The last three are
// loops over an iterator, whose error stands beside each value:
//
//	for row, err := range cursor.Rows(ctx) {
//
// They end with their connection or their session. The client never continues them in silence
// where something may be missing: the loop gets an error, and Journal.Position and
// Subscription.Position say where to go on.
//
// # Servers and pins
//
// A login proves that the server has the key whose SHA-256 is its pin, on this very
// connection, so no certificate is needed for that. The pin comes from the administrator, in
// the address or by WithPin, and WithPinFile beside it keeps it for the next start; or
// TrustNewServer takes that of the first connection and saves it in the file.
//
// # Ways to a server
//
// The address chooses TCP with TLS, WebSocket, a local socket, or TCP without TLS on loopback,
// see Open. QUIC is the module github.com/shamir-db/shamir-db-go/quic, whose option
// quic.Transport() makes addresses of the form shamir+quic:// work.
//
// # Field names
//
// The server stores numbers in the place of field names, which each repository gives itself.
// The client learns them and nobody sees them. One thing shows: a write that names a new
// field registers it first, under the rights of the user, and the name stays although the
// write is refused. A read registers nothing, but for the two names of the full history, see
// Client.Do.
//
// # Not there yet
//
// The change of a password, the enrolment of login keys and the runner of the migrations of an
// application have no methods of their own.
package shamir
