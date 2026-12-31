package server_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	shamir "github.com/shamir-db/shamir-db-go"
	"github.com/shamir-db/shamir-db-go/admin"
	"github.com/shamir-db/shamir-db-go/docs/examples/internal/guide"
	"github.com/shamir-db/shamir-db-go/query"
	"github.com/shamir-db/shamir-db-go/receipt"
)

// mistype reads a table that is not there, which the server writes into its log.
func mistype(ctx context.Context, client *shamir.Client, db string) error {
	if _, err := client.Run(ctx, db, query.From("order")); !errors.Is(err, shamir.ErrUnknownTable) {
		return fmt.Errorf("a table that is not there gives %v", err)
	}
	return nil
}

func Example_log() {
	guide.Run(func(ctx context.Context, client *shamir.Client, db string) error {
		began := time.Now()
		if err := mistype(ctx, client, db); err != nil {
			return err
		}

		refused := admin.ReadLog().MinLevel(admin.LogWarn).Containing("request refused").Since(began)
		log, err := shamir.Fetch[receipt.Log](ctx, client, db, refused)
		if err != nil {
			return err
		}
		for _, line := range log.Lines {
			fmt.Println(line.Level, "because of an unknown table:", strings.Contains(line.Message, "unknown_table"))
		}
		return nil
	})
	// Output:
	// warn because of an unknown table: true
}

func Example_follow() {
	guide.Run(func(ctx context.Context, client *shamir.Client, db string) error {
		refused := admin.ReadLog().MinLevel(admin.LogWarn).Containing("request refused").Since(time.Now())
		if err := mistype(ctx, client, db); err != nil {
			return err
		}

		base := refused
		number := 0
		for {
			follower := client.FollowLog(db, refused)
			retry := false
			for page, err := range follower.Pages(ctx) {
				if err != nil {
					if ctx.Err() != nil || !errors.Is(err, shamir.ErrCanceled) {
						return err
					}
					position := follower.Position()
					refused = base
					if position != "" {
						refused = base.After(position)
					}
					retry = true
					break
				}
				if page.Lost > 0 || page.Restarted {
					fmt.Println("some lines are gone")
				}
				for _, line := range page.Lines {
					number++
					fmt.Println(number, line.Level)
				}
				if number >= 2 {
					return nil
				}
				if err := mistype(ctx, client, db); err != nil {
					return err
				}
			}
			if !retry {
				return nil
			}
		}
	})
	// Output:
	// 1 warn
	// 2 warn
}

// auditOf gives all records of a kind, the newest one first.
func auditOf(ctx context.Context, client *shamir.Client, db string, kind admin.ReadAuditOp) ([]receipt.AuditRecord, error) {
	var records []receipt.AuditRecord
	for {
		page, err := shamir.Fetch[receipt.Audit](ctx, client, db, kind)
		if err != nil {
			return nil, err
		}
		records = append(records, page.Records...)
		if page.Continuation == "" {
			return records, nil
		}
		kind = kind.After(page.Continuation)
	}
}

func Example_audit() {
	guide.Run(func(ctx context.Context, client *shamir.Client, db string) error {
		since := time.Now()

		failures, err := auditOf(ctx, client, db, admin.ReadAudit().Event("auth_failed").Since(since))
		if err != nil {
			return err
		}
		fmt.Println("logins that have failed:", len(failures))

		// Whoever reads the audit log leaves a record too.
		reads, err := auditOf(ctx, client, db, admin.ReadAudit().Event("read_audit").Since(since))
		if err != nil {
			return err
		}
		for _, read := range reads {
			details, _ := read.Details.(map[string]any)
			fmt.Println(read.User, "has read", details["event"], "with the result", read.Result)
		}
		return nil
	})
	// Output:
	// logins that have failed: 0
	// admin has read auth_failed with the result ok
}

func Example_metrics() {
	guide.Run(func(ctx context.Context, client *shamir.Client, db string) error {
		metrics, err := shamir.Fetch[receipt.Metrics](ctx, client, db, admin.ServerMetrics().NamePrefix("shamir_active_"))
		if err != nil {
			return err
		}
		for _, metric := range metrics.Samples {
			if metric.Name == "shamir_active_sessions" && metric.Value != nil && metric.Value.Gauge != nil {
				fmt.Println("somebody is here:", *metric.Value.Gauge >= 1)
			}
		}
		fmt.Println(metrics.Total, "metrics, all of them:", !metrics.Truncated)
		return nil
	})
	// Output:
	// somebody is here: true
	// 4 metrics, all of them: true
}
