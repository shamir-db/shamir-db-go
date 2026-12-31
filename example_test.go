package shamir_test

import (
	"context"
	"errors"
	"fmt"
	"log"
	"time"

	shamir "github.com/shamir-db/shamir-db-go"
	"github.com/shamir-db/shamir-db-go/query"
	"github.com/shamir-db/shamir-db-go/value"
)

type User struct {
	ID    value.RecordID `shamir:"_id"`
	Name  string         `shamir:"name"`
	Age   int            `shamir:"age"`
	Email *string        `shamir:"email"`
}

// A whole program: it connects, writes, reads and changes records, and tells the outcomes of
// its requests apart.
func Example() {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()

	client, err := shamir.Open(ctx, "shamir+tcp://db.example.com:7331",
		shamir.Password("alice", "correct horse battery staple"), shamir.WithPinFile("pins.json"))
	if errors.Is(err, shamir.ErrUnknownServer) {
		var unknown *shamir.Error
		errors.As(err, &unknown)
		log.Fatalf("ask the administrator whether this is the pin of the server: %v", unknown.ServerPin)
	}
	if err != nil {
		log.Fatal(err)
	}
	defer client.Close(context.Background())

	// The email index is unique. Keep this key if a lost answer makes the batch uncertain.
	key := value.NewRecordID().String()
	results, err := client.Execute(ctx, "app", query.NewBatch().Transactional().
		Add("users", query.Insert("users",
			map[string]any{"name": "Ada", "age": 37, "email": "request-" + key + "@example.com"},
			map[string]any{"name": "Kim", "age": 12, "email": "kim-" + key + "@example.com"},
		)).
		Add("note", query.Insert("notes", map[string]any{"text": "two users"}), query.NoResult()))
	var failure *shamir.Error
	switch {
	case err == nil:
	case errors.Is(err, shamir.ErrUniqueViolation):
		log.Fatal("one of them is there already")
	case errors.As(err, &failure) && failure.Outcome == shamir.OutcomeUnknown:
		log.Fatal("retry only with the same key protected by the unique email index: ", key, ": ", failure)
	default:
		log.Fatal(err)
	}
	for _, row := range results.Get("users").Rows {
		fmt.Println(row.ID, row.Fields["name"])
	}

	adults, err := shamir.Fetch[[]User](ctx, client, "app",
		query.From("users").Where(query.Field("age").Gte(18)).OrderBy(query.Field("name").Asc()))
	if err != nil {
		log.Fatal(err)
	}
	for _, user := range adults {
		_, err := client.Run(ctx, "app",
			query.Update("users", map[string]any{"checked": true}, query.Field("name").Eq(user.Name)))
		if err != nil {
			log.Fatal(err)
		}
		fmt.Println(user.Name, user.Age)
	}
}

func ExampleFetch() {
	var client *shamir.Client // of shamir.Open
	users, err := shamir.Fetch[[]User](context.Background(), client, "app",
		query.From("users").Where(query.Field("name").Eq("Ada")).Limit(10))
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(len(users))
}

func ExampleClient_DoNamed() {
	var client *shamir.Client // of shamir.Open
	reply, err := client.DoNamed(context.Background(), []byte(`{
		"op": "execute",
		"query_version": 5,
		"db": "app",
		"batch": {"id": 1, "queries": {"users": {"from": "users"}}}
	}`))
	if err != nil {
		// When the server has refused the request, reply says so in JSON.
		log.Print(err)
	}
	fmt.Println(string(reply))
}
