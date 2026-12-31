// Package guide runs the examples of the guide against a real server.
package guide

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	shamir "github.com/shamir-db/shamir-db-go"
	"github.com/shamir-db/shamir-db-go/ddl"
	"github.com/shamir-db/shamir-db-go/internal/transport/livetest"
	"github.com/shamir-db/shamir-db-go/query"
)

// at is what the examples of one package share.
var at struct {
	server *livetest.Server
	client *shamir.Client
	// databases counts those that were made.
	databases int
}

// Main is the TestMain of a package of examples. Without a server program they do not run; where
// SHAMIR_LIVE_REQUIRED is set that is a failure.
func Main(m *testing.M) {
	livetest.Helper()
	os.Exit(run(m))
}

func run(m *testing.M) int {
	program, err := livetest.Program()
	if err == nil && program == "" {
		fmt.Println("the examples did not run:", livetest.Missing)
		return 0
	}
	if err == nil {
		at.server, err = livetest.Start(program, livetest.Exporting)
	}
	if err != nil {
		fmt.Println(err)
		return 1
	}
	defer at.server.Stop()
	ctx, cancel := context.WithTimeout(context.Background(), livetest.Patience)
	defer cancel()
	at.client, err = Open(ctx)
	if err != nil {
		fmt.Println(err)
		return 1
	}
	defer at.client.Close(context.Background())
	code := m.Run()
	if code != 0 {
		fmt.Printf("the log of the server:\n%s\n", at.server.Log().Tail())
	}
	return code
}

// Run runs an example with a client of the administrator, in a database of its own that has the
// shop of the guide. What goes wrong is printed, so that it is not the output of the example.
func Run(example func(ctx context.Context, client *shamir.Client, db string) error) {
	if err := Do(example); err != nil {
		fmt.Println("the example has failed:", err)
	}
}

// Do is Run for a test, which looks at the error itself.
func Do(test func(ctx context.Context, client *shamir.Client, db string) error) error {
	ctx, cancel := context.WithTimeout(context.Background(), livetest.Patience)
	defer cancel()
	db, err := openShop(ctx)
	if err != nil {
		return err
	}
	return test(ctx, at.client, db)
}

// Open opens another client of the administrator. It uses the local address, which stays when
// the server is started again.
func Open(ctx context.Context, options ...shamir.Option) (*shamir.Client, error) {
	return shamir.Open(ctx, at.server.Endpoints()["local"].String(),
		shamir.Password(livetest.Superuser, livetest.Password), append(options, shamir.WithPin(Pin()))...)
}

// Address is how another program reaches the server.
func Address() string { return at.server.Endpoints()["tls"].String() }

// Pin is the pin of the server, as its log has it.
func Pin() shamir.Pin {
	pin, err := shamir.ParsePin(at.server.Pin())
	if err != nil {
		panic(err)
	}
	return pin
}

// Directory is a place on the host of the server that is not there yet.
func Directory(name string) string { return filepath.Join(at.server.Dir, name) }

// Stop stops the server in order. Start has to follow.
func Stop() error {
	if err := at.server.Interrupt(); err != nil {
		return err
	}
	select {
	case <-at.server.Exited():
		return nil
	case <-time.After(livetest.Patience):
		return errors.New("the server does not stop")
	}
}

// Start starts the server again, with all that it had.
func Start() error {
	select {
	case <-at.server.Exited():
		return at.server.Run()
	default:
		return errors.New("the server is still at work")
	}
}

// Users and Orders are the records of the shop, as docs/README.md describes them.
var (
	Users = []map[string]any{
		{"name": "Ada", "email": "ada@example.com", "age": 37},
		{"name": "Bo", "email": "bo@example.com", "age": 40},
		{"name": "Kim", "email": "kim@example.com", "age": 12},
	}
	Orders = []map[string]any{
		{"number": 1, "user": "Ada", "total": 30, "state": "open"},
		{"number": 2, "user": "Kim", "total": 20, "state": "paid"},
		{"number": 3, "user": "Bo", "total": 50, "state": "open"},
		{"number": 4, "user": "Ada", "total": 45, "state": "paid"},
	}
)

func openShop(ctx context.Context) (string, error) {
	at.databases++
	db := fmt.Sprintf("shop_%d", at.databases)
	for _, step := range []struct {
		db string
		op query.Operation
	}{
		{"default", ddl.CreateDatabase(db)},
		{db, ddl.CreateRepo("main")},
		{db, ddl.CreateTable("users")},
		{db, ddl.CreateTable("orders")},
		{db, ddl.CreateTable("products")},
		{db, ddl.CreateTable("notes")},
		{db, ddl.CreateIndex("users", "by_email", ddl.Unique(query.Field("email")))},
		{db, query.Insert("users", Users...)},
		{db, query.Insert("orders", Orders...)},
	} {
		if _, err := at.client.Run(ctx, step.db, step.op); err != nil {
			return "", fmt.Errorf("the shop: %w", err)
		}
	}
	return db, nil
}
