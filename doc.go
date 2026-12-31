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
// The guide, https://github.com/shamir-db/shamir-db-go/blob/master/docs/README.md, begins with
// the start of a server and has a page for each thing that a program does. What follows here is
// what holds for all of it.
//
// # Results
//
// A Result has rows as Go maps with the names of their fields, and the id of each record
// apart from them. Decode makes structs of them, and query.Insert, Update and Upsert write the
// same structs; package receipt has the types for what the administrative operations answer.
// Integers, floats and bytes keep their kind and their value.
//
// # Errors
//
// Every error is an *Error. Its Code says what is wrong, and errors.Is finds it; its Outcome
// says what is left on the server, which decides what a program does next:
//
//	NotApplied      nothing: send it again if Retryable, else correct what the code names
//	Applied         everything: go on, and do not send it again
//	OutcomeUnknown  what is there is in effect, and what is missing may still come: send again
//	                only what does no harm twice
//
// The client sends a request a second time only when it certainly has not run: by itself
// when the field names it was written with were out of date, and when the server had more
// requests than it takes from a session in a second; otherwise only when Limits.Retries asks
// for it.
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
// # The own account
//
// ChangePassword changes the password and EnrollKey enrolls a login key, which GenerateSigner
// makes; a program that logs in with a key keeps no password anywhere. The sessions of the
// account are in the answer of admin.ListActivity with admin.Own and admin.Sessions.
// admin.LogoutRequest ends the own one, admin.LogoutEverywhereRequest all of the account, and a
// superuser ends those of others with admin.KickSessionRequest and KickAllSessionsRequest.
//
// A session may end under a client: a change of the password, of the rights or of the roles ends
// every one of the account, the end of a login key those that it has opened. When a request of
// this client may have done that to its own session, the client finds out before it sends
// anything else over the connection. Requests at work are answered or fail, the
// transactions, cursors and subscriptions of the session end, and the next request logs in
// anew. When the server does not accept the credentials any more, every further call fails
// with ErrLoginRefused until SetCredentials. Client.Session tells of the session and of the pin
// of its server.
//
// # Long jobs
//
// The server builds indexes and makes backups for longer than a request should take, and it
// tells nobody when it is done. WaitBackup, WaitExport, WaitIndex, WaitIndexChange,
// WaitReplica and WaitVisible ask it once a second, or as WaitEvery says, until the end or
// until the context ends; then the job goes on without them. Wait does the same with a
// question of the program, and FollowLog gives the lines of the log of the server as they come.
//
// The migrations of an application are such a job too: package migration builds them, package
// migrate has a Set of them, and its method Up belongs into the start of a program.
//
// # Servers and pins
//
// A login proves that the server has the key whose SHA-256 is its pin; with TLS, the proof is
// bound to that TLS connection. A certificate is not needed to authenticate the key. A pin
// authenticates the server but does not encrypt plain=1: a live relay can read or change traffic.
// On a shared host use TLS, or a local socket in a directory only the server's user can write.
// The pin comes from the administrator, in the address or by WithPin, and WithPinFile beside it
// keeps it for the next start; or TrustNewServer takes that of the first connection and saves it
// in the file.
//
// # Ways to a server
//
// The address chooses TCP with TLS, WebSocket, a local socket, or TCP without TLS on literal
// loopback IP addresses. Plain loopback has no encryption, so a live relay can read or change
// traffic. On a shared host use TLS, or a local socket in a directory only the server's user can
// write; see Open. QUIC is the module github.com/shamir-db/shamir-db-go/quic, whose option
// quic.Transport() makes addresses of the form shamir+quic:// work.
//
// # Field names
//
// The server stores numbers in the place of field names, which each repository gives itself.
// The client learns them and nobody sees them. One thing shows: a write that names a new
// field registers it first, under the rights of the user, and the name stays although the
// write is refused. A read registers nothing, but for the two names of the full history, see
// Client.Do.
package shamir
