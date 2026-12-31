# One client for many goroutines

A server program opens one client at its start, gives it to everything that needs it, and closes
it at its end. The client is made for that: it has one connection, over which the requests of all
goroutines go at the same time. There is no pool to set up.

## In a handler

```go
// Shop has what all requests of the program share.
type Shop struct {
	client *shamir.Client
	db     string
}

// Orders answers GET /orders?user=Ada.
func (s Shop) Orders(w http.ResponseWriter, r *http.Request) {
	user := r.URL.Query().Get("user")
	orders, err := shamir.Fetch[[]Order](r.Context(), s.client, s.db, query.From("orders").
		Where(query.Field("user").Eq(user)).
		OrderBy(query.Field("number").Asc()))
	switch {
	case r.Context().Err() != nil:
		return // The visitor has gone.
	case errors.Is(err, shamir.ErrConnection), errors.Is(err, shamir.ErrServerBusy),
		errors.Is(err, shamir.ErrCanceled):
		http.Error(w, "please try again later", http.StatusServiceUnavailable)
		return
	case err != nil:
		log.Print(err)
		http.Error(w, "something is wrong here", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(orders); err != nil {
		log.Print(err)
	}
}
```

The answer to `/orders?user=Bo`, where `Order` has tags for JSON too:

```text
200 [{"number":3,"user":"Bo","total":50,"state":"open"}]
```

The context of the request goes to the client, so nobody waits any more when the browser has
gone. What the visitor writes is data and nothing else, whatever it looks like. An error of the
client may stand in the log, because it shows no values.

## Many at once

```go
var work sync.WaitGroup
errs := make([]error, 10)
for i := range errs {
	work.Go(func() {
		_, errs[i] = client.Run(ctx, db, query.Insert("notes", map[string]any{"order": i}))
	})
}
work.Wait()
if err := errors.Join(errs...); err != nil {
	return err
}
notes, err := client.Run(ctx, db, query.From("notes"))
if err != nil {
	return err
}
fmt.Println(len(notes.Rows), "notes")
```

```text
10 notes
```

31 requests are at work at the same time, and further ones wait here for their turn. So many
goroutines do no harm by their number, and their speed has a limit: the server takes 500 requests
of a session in a second, and a client is one session. It refuses what is more before it has
looked at it. Then the client sends nothing for a tenth of a second, and for longer, up to a second,
as long as no answer shows that the server takes some. After that the refused requests go first and
the others follow. That needs no setting, and a program notices only that it takes longer.

A request waits for its turn until its context ends, or for 35 seconds when that has no deadline.
The error is `ErrCanceled` then, nothing of the request has run, and `errors.Is` finds
`ErrRateLimited` too when it was waiting for this reason. A program that has more to do in a second
has these ways:

- One request with much in it: `query.Insert` takes many records at once, and a batch many
  operations. That is faster in any case.
- Several clients, each with 500 requests in a second. A user may have 16.

## When the connection breaks

The client opens another one by itself when the next request needs it, and goes on with its
session or logs in again. Requests that were at work get an error that says what is known about
them: [Errors and outcomes](errors.md). Transactions, cursors and subscriptions end.

A request waits for the connection as long as its context lets it, and 35 seconds when that has
no deadline. Then its error is `ErrCanceled`, and the client goes on trying for the next one. When
it has tried in vain for about two minutes, all who wait get `ErrConnection`, and the next request
begins anew. So a program that lives longer than an outage of its server only has to ask again.

For a load balancer that asks whether the program can work, a short deadline is right:

```go
// Ready answers GET /ready, by which a load balancer asks whether the program can work.
func (s Shop) Ready(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	if err := s.client.Ping(ctx); err != nil {
		http.Error(w, "the database is away", http.StatusServiceUnavailable)
	}
}
```

## When the login is refused

The client logs in again after a loss, and when a session has come to its end, which is after 8
hours. When somebody has changed the password meanwhile, the server refuses that with
`ErrLoginRefused`. The server counts wrong passwords and locks the account, so the client does not
send the same one again: from then on every call fails, until `Client.SetCredentials` gives it
another one. A program that is to outlast that reads its password anew where it is kept, sets it,
and goes on; or it ends, and what has started it does so again.

When the connection breaks just while the password is on its way, nobody knows whether it was
right. Then the client waits six minutes before it sends it once more, `Error.NotBefore` has the
moment, and `Client.SetCredentials` with the same password ends the wait. Without TLS and over a
local address a broken connection looks like a refusal, so there it always needs that call.

With [a login key](../server/users.md#a-login-key-in-the-place-of-a-password) nothing of this
happens: nobody counts it, it does not change with the password, and the client simply logs in
again. That is the best reason to make one for a program that runs for months.

## Transactions side by side

A session has one open transaction, and a client is one session. A second `Client.Transact` of
the same client waits for the end of the first one. That is enough where transactions are short.
Where many of them have to run at the same time, open a few more clients at the start and give
each transaction one that is free; a buffered channel of clients does that.

A single operation and a batch with `Transactional` need none of this: any number of them run at
once in one client.

## The end of the program

`Client.Close` logs out. Without it the server keeps the session, and a user has
[room for 16 only](limits.md#the-limits-of-a-server). So a program that is told to stop finishes
what is at work and closes the client last:

```go
// serve answers requests until ctx ends or it can not go on. Then it finishes those at work,
// and logs out.
func serve(ctx context.Context, listener net.Listener, shop Shop) error {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /orders", shop.Orders)
	mux.HandleFunc("GET /ready", shop.Ready)
	server := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	failed := make(chan error, 1)
	go func() { failed <- server.Serve(listener) }()
	var err error
	select {
	case err = <-failed:
	case <-ctx.Done():
	}
	end, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return errors.Join(err, server.Shutdown(end), shop.client.Close(end))
}
```

In `main` the context comes from `signal.NotifyContext`, which ends it at `Ctrl+C` or when the
system stops the program. After a request to `/ready` and such an end:

```text
200 OK
the end: <nil>
```
