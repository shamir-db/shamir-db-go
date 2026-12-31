package program_test

import (
	"context"
	"errors"
	"fmt"
	"time"

	shamir "github.com/shamir-db/shamir-db-go"
	"github.com/shamir-db/shamir-db-go/ddl"
	"github.com/shamir-db/shamir-db-go/docs/examples/internal/guide"
	"github.com/shamir-db/shamir-db-go/query"
	"github.com/shamir-db/shamir-db-go/value"
)

func Example_code() {
	guide.Run(func(ctx context.Context, client *shamir.Client, db string) error {
		_, err := client.Run(ctx, db, query.Insert("users",
			map[string]any{"name": "Eve", "email": "ada@example.com"}))
		switch {
		case errors.Is(err, shamir.ErrUniqueViolation):
			fmt.Println("this address is taken")
		case err != nil:
			return err
		}
		return nil
	})
	// Output:
	// this address is taken
}

// advice says what a program does after a request that was to change something.
func advice(err error) string {
	var failure *shamir.Error
	switch {
	case err == nil:
		return "go on"
	case !errors.As(err, &failure):
		return "this error is not one of the client"
	case failure.Outcome == shamir.Applied:
		return "go on: it is in effect, and only something after it has failed"
	case failure.Outcome == shamir.OutcomeUnknown:
		return "what is there is in effect, and what is missing may still come"
	case failure.Retryable:
		return "send the same again"
	default:
		return "nothing has changed, and first something else has to: " + string(failure.Code)
	}
}

func Example_outcome() {
	guide.Run(func(ctx context.Context, client *shamir.Client, db string) error {
		eve := map[string]any{"name": "Eve", "email": "eve@example.com"}
		for range 2 {
			_, err := client.Run(ctx, db, query.Insert("users", eve))
			fmt.Println(advice(err))
		}
		return nil
	})
	// Output:
	// go on
	// nothing has changed, and first something else has to: unique_violation
}

// place stores an order once, however often it is called with the same key. The caller has made
// the key before the first call, and the table has a unique index on the field `key`. It gives up
// after a minute; then the caller may call it again.
func place(ctx context.Context, client *shamir.Client, db, key string, total int) (value.RecordID, error) {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	insert := query.Insert("purchases", map[string]any{"key": key, "total": total}).
		OnConflictSelect(query.Field("key"))
	for {
		result, err := client.Run(ctx, db, insert)
		if err == nil {
			// The new record, or the one that is there already.
			return result.Rows[0].ID, nil
		}
		var failure *shamir.Error
		if !errors.As(err, &failure) || failure.Outcome == shamir.NotApplied && !failure.Retryable {
			return value.RecordID{}, err
		}
		// Maybe it is stored, maybe not: the same again is right in both cases.
		select {
		case <-time.After(time.Second):
		case <-ctx.Done():
			return value.RecordID{}, err
		}
	}
}

func Example_repeat() {
	guide.Run(func(ctx context.Context, client *shamir.Client, db string) error {
		for _, op := range []query.Operation{
			ddl.CreateTable("purchases"),
			ddl.CreateIndex("purchases", "by_key", ddl.Unique(query.Field("key"))),
		} {
			if _, err := client.Run(ctx, db, op); err != nil {
				return err
			}
		}
		key := value.NewRecordID().String()
		first, err := place(ctx, client, db, key, 80)
		if err != nil {
			return err
		}
		second, err := place(ctx, client, db, key, 80)
		if err != nil {
			return err
		}
		fmt.Println("the same order:", first == second)
		return nil
	})
	// Output:
	// the same order: true
}
