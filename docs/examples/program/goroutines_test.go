package program_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"time"

	shamir "github.com/shamir-db/shamir-db-go"
	"github.com/shamir-db/shamir-db-go/admin"
	"github.com/shamir-db/shamir-db-go/docs/examples/internal/guide"
	"github.com/shamir-db/shamir-db-go/query"
)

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
		errors.Is(err, shamir.ErrRateLimited), errors.Is(err, shamir.ErrCanceled):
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

func Example_handler() {
	guide.Run(func(ctx context.Context, client *shamir.Client, db string) error {
		answer := httptest.NewRecorder()
		Shop{client, db}.Orders(answer, httptest.NewRequestWithContext(ctx, http.MethodGet, "/orders?user=Bo", nil))
		fmt.Println(answer.Code, answer.Body)
		return nil
	})
	// Output:
	// 200 [{"number":3,"user":"Bo","total":50,"state":"open"}]
}

func Example_goroutines() {
	guide.Run(func(ctx context.Context, client *shamir.Client, db string) error {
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
		return nil
	})
	// Output:
	// 10 notes
}

// Ready answers GET /ready, by which a load balancer asks whether the program can work.
func (s Shop) Ready(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	if err := s.client.Ping(ctx); err != nil {
		http.Error(w, "the database is away", http.StatusServiceUnavailable)
	}
}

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

func Example_serve() {
	guide.Run(func(ctx context.Context, client *shamir.Client, db string) error {
		_, err := client.Do(ctx, admin.CreateScramUserRequest("web", "a long password for it").Confirm())
		if err != nil {
			return err
		}
		own, err := shamir.Open(ctx, guide.Address(), shamir.Password("web", "a long password for it"), shamir.WithPin(guide.Pin()))
		if err != nil {
			return err
		}
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			return errors.Join(err, own.Close(ctx))
		}
		running, stop := context.WithCancel(ctx)
		defer stop()
		ended := make(chan error, 1)
		go func() { ended <- serve(running, listener, Shop{own, db}) }()
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+listener.Addr().String()+"/ready", nil)
		if err != nil {
			return err
		}
		answer, err := http.DefaultClient.Do(request)
		if err != nil {
			return err
		}
		if err := answer.Body.Close(); err != nil {
			return err
		}
		stop()
		fmt.Println(answer.Status)
		fmt.Println("the end:", <-ended)
		return nil
	})
	// Output:
	// 200 OK
	// the end: <nil>
}
