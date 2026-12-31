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
	case errors.Is(err, shamir.ErrConnection), errors.Is(err, shamir.ErrServerBusy):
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

31 requests are at work at the same time, and further ones wait for their turn; so a program
starts as many goroutines as it likes. Many small writes are faster as one `query.Insert` with
many records than as many requests.

## When the connection breaks

The client opens another one by itself when the next request needs it, and goes on with its
session or logs in again. Requests that were at work get an error that says what is known about
them: [Errors and outcomes](errors.md). Transactions, cursors and subscriptions end.

The opening of another connection takes as long as the context lets it, two minutes at most. For
a load balancer that asks whether the program can work, a short deadline is right:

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

## Transactions side by side

A session has one open transaction, and a client is one session. A second `shamir.Transact` of
the same client waits for the end of the first one. That is enough where transactions are short.
Where many of them have to run at the same time, open a few more clients at the start and give
each transaction one that is free; a buffered channel of clients does that. A user may have 16
sessions.

A single operation and a batch with `Transactional` need none of this: any number of them run at
once in one client.

## The end of the program

`Client.Close` logs out. Without it the server keeps the session until it runs out, and a user has
room for 16 only. So a program that is told to stop finishes what is at work and closes the client
last:

```go
// serve answers requests until ctx ends. Then it finishes those at work, and logs out.
func serve(ctx context.Context, listener net.Listener, shop Shop) error {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /orders", shop.Orders)
	mux.HandleFunc("GET /ready", shop.Ready)
	server := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	failed := make(chan error, 1)
	go func() { failed <- server.Serve(listener) }()
	select {
	case err := <-failed:
		return err
	case <-ctx.Done():
	}
	end, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return errors.Join(server.Shutdown(end), shop.client.Close(end))
}
```

In `main` the context comes from `signal.NotifyContext`, which ends it at `Ctrl+C` or when the
system stops the program. After a request to `/ready` and such an end:

```text
200 OK
the end: <nil>
```

A program that runs for months keeps no password: [a login key](../server/users.md#a-login-key-in-the-place-of-a-password)
is made for it.
