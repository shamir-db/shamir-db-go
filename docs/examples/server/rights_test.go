package server_test

import (
	"context"
	"errors"
	"reflect"
	"testing"

	shamir "github.com/shamir-db/shamir-db-go"
	"github.com/shamir-db/shamir-db-go/admin"
	"github.com/shamir-db/shamir-db-go/ddl"
	"github.com/shamir-db/shamir-db-go/docs/examples/internal/guide"
	"github.com/shamir-db/shamir-db-go/query"
)

// The digits of docs/server/users.md do what the page says, for a user who is neither the owner
// nor in the group.
func TestDigits(t *testing.T) {
	rows, err := guide.Rows("../../server/users.md", "A user who may only read one table")
	if err != nil {
		t.Fatal(err)
	}
	if want := [][]string{
		{"4", "read", "send requests to it, see what is in it"},
		{"2", "write; changing and removing also need 4", "–"},
		{"1", "–", "pass through to what is in it"},
	}; !reflect.DeepEqual(rows, want) {
		t.Fatalf("the page says %q, and this test knows %q", rows, want)
	}
	isFirst := query.Field("text").Eq("first")
	read, add := query.From("notes"), query.Insert("notes", map[string]any{"text": "another"})
	change := query.Update("notes", map[string]any{"text": "first"}, isFirst)
	if err := guide.Do(func(ctx context.Context, client *shamir.Client, db string) error {
		password := "a long password for a guest"
		if _, err := client.Do(ctx, admin.CreateScramUserRequest("guest", password).Confirm()); err != nil {
			return err
		}
		if _, err := client.Run(ctx, db, query.Insert("notes", map[string]any{"text": "first"})); err != nil {
			return err
		}
		guest, err := shamir.Open(ctx, guide.Address(), shamir.Password("guest", password), shamir.WithPin(guide.Pin()))
		if err != nil {
			return err
		}
		defer guest.Close(ctx)
		for _, c := range []struct {
			database, repo, table uint16
			op                    query.Operation
			refusal               shamir.Code
		}{
			{5, 1, 4, read, ""},
			{5, 1, 4, add, shamir.ErrAccessDenied},
			{5, 1, 2, add, ""},
			{5, 1, 2, read, shamir.ErrUnknownTable},
			{5, 1, 2, change, shamir.ErrUnknownTable},
			{5, 1, 6, change, ""},
			{1, 1, 6, read, shamir.ErrAccessDenied},
			{4, 1, 6, read, shamir.ErrUnknownTable},
			{5, 0, 6, read, shamir.ErrUnknownTable},
			{7, 7, 7, ddl.CreateTable("more"), shamir.ErrPermissionDenied},
		} {
			for _, op := range []query.Operation{
				admin.Chmod(admin.Database(db), 0o700+c.database).Confirm(),
				admin.Chmod(admin.Repo(db, "main"), 0o700+c.repo).Confirm(),
				admin.Chmod(admin.Table(db, "main", "notes"), 0o700+c.table).Confirm(),
			} {
				if _, err := client.Run(ctx, db, op); err != nil {
					return err
				}
			}
			_, err := guest.Run(ctx, db, c.op)
			if c.refusal == "" && err != nil || c.refusal != "" && !errors.Is(err, c.refusal) {
				t.Errorf("with %d, %d and %d %v gives %v, want %q", c.database, c.repo, c.table, c.op, err, c.refusal)
			}
		}
		return nil
	}); err != nil {
		t.Error(err)
	}
}
