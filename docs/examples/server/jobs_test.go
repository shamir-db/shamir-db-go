package server_test

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	shamir "github.com/shamir-db/shamir-db-go"
	"github.com/shamir-db/shamir-db-go/admin"
	"github.com/shamir-db/shamir-db-go/ddl"
	"github.com/shamir-db/shamir-db-go/docs/examples/internal/guide"
	"github.com/shamir-db/shamir-db-go/query"
	"github.com/shamir-db/shamir-db-go/receipt"
)

func Example_backup() {
	guide.Run(func(ctx context.Context, client *shamir.Client, db string) error {
		directory := guide.Directory("backups")
		started, err := shamir.Fetch[receipt.BackupStarted](ctx, client, db, admin.StartBackup(directory))
		if err != nil {
			return err
		}

		hour, cancel := context.WithTimeout(ctx, time.Hour)
		defer cancel()
		backup, err := client.WaitBackup(hour, db, started.Payload.ID)
		switch {
		case err == nil:
			fmt.Println("the backup is complete")
		case errors.Is(err, shamir.ErrJobFailed):
			fmt.Println("there is no backup:", backup.LastError)
		case errors.Is(err, shamir.ErrCanceled):
			fmt.Println("nobody waits any more, and the backup goes on")
		default:
			return err
		}
		return nil
	})
	// Output:
	// the backup is complete
}

// It runs before the examples of the other files: a migration or a group on the server, in
// whatever database, ends every export.
func Example_export() {
	guide.Run(func(ctx context.Context, client *shamir.Client, db string) error {
		orders := admin.OneTable(db, "main", "orders")
		started, err := shamir.Fetch[receipt.ExportStarted](ctx, client, db, admin.StartExport(orders))
		if err != nil {
			return err
		}
		export, err := client.WaitExport(ctx, db, started.ID)
		if err != nil {
			return err
		}
		fmt.Println(export.Phase, export.Artifact != "")
		return nil
	})
	// Output:
	// done true
}

// The page says why the whole shop can not be exported: it has an index.
func TestExportOfTheWholeShop(t *testing.T) {
	if err := guide.Do(func(ctx context.Context, client *shamir.Client, db string) error {
		started, err := shamir.Fetch[receipt.ExportStarted](ctx, client, db, admin.StartExport(admin.WholeDatabase(db)))
		if err != nil {
			return err
		}
		export, err := client.WaitExport(ctx, db, started.ID, shamir.WaitEvery(10*time.Millisecond))
		if !errors.Is(err, shamir.ErrJobFailed) || export == nil || export.Failure != "unsupported_content" {
			t.Errorf("the export is %+v, %v", export, err)
		}
		return nil
	}); err != nil {
		t.Error(err)
	}
}

// createIndex makes an index and waits for it, also when the answer is lost on the way.
func createIndex(ctx context.Context, client *shamir.Client, db string) error {
	_, err := client.Run(ctx, db, ddl.CreateIndex("orders", "by_total", ddl.Sorted(query.Field("total"))))
	var failure *shamir.Error
	if errors.As(err, &failure) && failure.Outcome == shamir.OutcomeUnknown {
		return client.WaitIndex(ctx, db, "main", "orders", "by_total")
	}
	return err
}

func Example_lostAnswer() {
	guide.Run(func(ctx context.Context, client *shamir.Client, db string) error {
		if err := createIndex(ctx, client, db); err != nil {
			return err
		}
		fmt.Println("the index is ready")
		return client.WaitIndex(ctx, db, "main", "orders", "by_total")
	})
	// Output:
	// the index is ready
}

func Example_wait() {
	guide.Run(func(ctx context.Context, client *shamir.Client, db string) error {
		isOpen := query.Field("state").Eq("open")

		if _, err := client.Run(ctx, db, query.Update("orders", map[string]any{"state": "paid"}, isOpen)); err != nil {
			return err
		}

		_, err := shamir.Wait(ctx, func(ctx context.Context) (left int, done bool, err error) {
			open, err := client.Run(ctx, db, query.From("orders").Where(isOpen))
			if err != nil {
				return 0, false, err
			}
			return len(open.Rows), len(open.Rows) == 0, nil
		}, shamir.WaitEvery(5*time.Second))
		if err != nil {
			return err
		}
		fmt.Println("everything is paid")
		return nil
	})
	// Output:
	// everything is paid
}
