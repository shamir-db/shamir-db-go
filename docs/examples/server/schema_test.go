package server_test

import (
	"context"
	"errors"
	"fmt"

	shamir "github.com/shamir-db/shamir-db-go"
	"github.com/shamir-db/shamir-db-go/ddl"
	"github.com/shamir-db/shamir-db-go/docs/examples/internal/guide"
	"github.com/shamir-db/shamir-db-go/migrate"
	"github.com/shamir-db/shamir-db-go/migration"
	"github.com/shamir-db/shamir-db-go/query"
	"github.com/shamir-db/shamir-db-go/receipt"
)

// schema is what the program needs of its database. A change is a new migration at the end;
// those that were applied somewhere stay as they are.
var schema = migrate.NewSet(
	migration.New("customers", 1, "who buys",
		ddl.CreateTable("customers"),
		ddl.CreateIndex("customers", "by_email", ddl.Unique(query.Field("email")))),
	migration.New("invoices", 2, "",
		ddl.CreateTable("invoices"),
		ddl.CreateIndex("invoices", "by_day", ddl.Sorted(query.Field("day")))),
)

func Example_migrations() {
	guide.Run(func(ctx context.Context, client *shamir.Client, db string) error {
		start := func() error {
			applied, err := schema.Up(ctx, client, db)
			if err != nil {
				return err
			}
			fmt.Println("migrations applied at this start:", len(applied))
			return nil
		}
		if err := start(); err != nil {
			return err
		}
		return start()
	})
	// Output:
	// migrations applied at this start: 2
	// migrations applied at this start: 0
}

func Example_rules() {
	guide.Run(func(ctx context.Context, client *shamir.Client, db string) error {
		_, err := client.Run(ctx, db, ddl.CreateTable("bills").Schema(
			ddl.Rule(query.Field("total"), ddl.Int).Required().Min(0),
			ddl.Rule(query.Field("state"), ddl.String).OneOf("open", "paid").Default("open"),
		))
		if err != nil {
			return err
		}

		_, err = client.Run(ctx, db, query.Insert("bills", map[string]any{"total": -1}))
		fmt.Println("less than nothing:", errors.Is(err, shamir.Code("out_of_range")))

		if _, err = client.Run(ctx, db, query.Insert("bills", map[string]any{"total": 12, "note": "by post"})); err != nil {
			return err
		}
		bills, err := client.Run(ctx, db, query.From("bills"))
		if err != nil {
			return err
		}
		fmt.Println(bills.Rows[0].Fields)
		return nil
	})
	// Output:
	// less than nothing: true
	// map[note:by post state:open total:12]
}

func Example_index() {
	guide.Run(func(ctx context.Context, client *shamir.Client, db string) error {
		ofAda := query.From("orders").Where(query.Field("user").Eq("Ada"))
		plan := func() error {
			result, err := client.Run(ctx, db, ofAda.Explain())
			if err != nil {
				return err
			}
			fmt.Println(result.Explain.Plan)
			return nil
		}
		if err := plan(); err != nil {
			return err
		}
		if _, err := client.Run(ctx, db, ddl.CreateIndex("orders", "by_user", ddl.Hash(query.Field("user")))); err != nil {
			return err
		}
		return plan()
	})
	// Output:
	// FullScan
	// IndexScan
}

func Example_schema_round_trip() {
	guide.Run(func(ctx context.Context, client *shamir.Client, db string) error {
		if _, err := client.Run(ctx, db, ddl.CreateTable("settings").Schema(
			ddl.Rule(query.Field("missing"), ddl.Any),
			ddl.Rule(query.Field("null"), ddl.Any).Nullable().Default(nil),
			ddl.Rule(query.Field("set"), ddl.Any).Default("ready"),
			ddl.Rule(query.Field("required"), ddl.Int).Required().Min(2),
		)); err != nil {
			return err
		}

		schema, err := shamir.Fetch[receipt.Schema](ctx, client, db, ddl.GetTableSchema("settings"))
		if err != nil {
			return err
		}
		rules := make([]ddl.FieldRule, len(schema.Rules))
		for i, read := range schema.Rules {
			rule, err := ddl.RuleFromReceipt(read)
			if err != nil {
				return err
			}
			rules[i] = rule
		}
		if _, err := client.Run(ctx, db, ddl.SetTableSchema("settings", rules...).ExpectedVersion(schema.SchemaVersion)); err != nil {
			return err
		}
		restored, err := shamir.Fetch[receipt.Schema](ctx, client, db, ddl.GetTableSchema("settings"))
		if err != nil {
			return err
		}
		if len(restored.Rules) != 4 {
			return fmt.Errorf("got %d schema rules, want four", len(restored.Rules))
		}
		var gotNull, gotValue, gotRequired bool
		for _, read := range restored.Rules {
			if len(read.Path) != 1 {
				continue
			}
			switch read.Path[0] {
			case "null":
				gotNull = read.HasDefault && read.Default == nil && read.Nullable != nil && *read.Nullable
			case "set":
				gotValue = read.HasDefault && read.Default == "ready"
			case "required":
				gotRequired = read.Required != nil && *read.Required && read.Min == int64(2)
			}
		}
		if !gotNull || !gotValue || !gotRequired {
			return fmt.Errorf("restored schema lost nullability, default presence, or minimum")
		}
		fmt.Println("settings schema restored")
		return nil
	})
	// Output:
	// settings schema restored
}

func Example_confirm() {
	guide.Run(func(ctx context.Context, client *shamir.Client, db string) error {
		_, err := client.Run(ctx, db, ddl.DropTable("notes"))
		fmt.Println("refused:", errors.Is(err, shamir.ErrConfirmationRequired))

		if _, err := client.Run(ctx, db, ddl.DropTable("notes").Confirm()); err != nil {
			return err
		}
		_, err = client.Run(ctx, db, query.From("notes"))
		fmt.Println("gone:", errors.Is(err, shamir.ErrUnknownTable))
		return nil
	})
	// Output:
	// refused: true
	// gone: true
}
