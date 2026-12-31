# Tables, indexes and migrations

A table needs only its name: records may have any fields. Indexes make reads quick, and rules
keep wrong records out. A program brings all three with it as migrations.

## Migrations at the start of a program

A migration is a numbered change of the structure. The database remembers which ones it has, and
`migrate.Set.Up` applies those that it lacks:

```go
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
```

```go
start := func() error {
	applied, err := schema.Up(ctx, client, db)
	if err != nil {
		return err
	}
	fmt.Println("migrations applied at this start:", len(applied))
	return nil
}
```

Two starts of the program one after the other print:

```text
migrations applied at this start: 2
migrations applied at this start: 0
```

- Call `Up` at every start, in every copy of the program. When several start at once, one of
  them applies and the others wait.
- A migration that was interrupted, by a crash of the server for example, is taken up again by
  the next `Up`.
- A migration never changes once it was applied somewhere. The database knows its checksum, and
  an edited one is `migrate.ErrChanged`. Repair a mistake with a further migration.
- A migration with a step that the server refuses was not applied, such as one that makes a unique
  index over two equal values. The error names it, and every start ends there. Correct this very
  migration, or the data: the steps before the refused one have run, so leave them as they are.
- A program that is older than the database gets `migrate.ErrAhead`, before it does harm.
- `migrate.Set.Check` finds a mistake in the list in a test of your program, without a server.

The database and its repository are there before that: the administrator makes them once and
gives them to the user of the program, as the [first steps](../first-steps.md) do. The owner of
both may make tables and indexes by a migration. Sent alone, the same operations are for a
superuser.

A migration can not remove a table or an index, because that needs a confirmation. A superuser
sends such an operation by itself; the owner of the database can not.

## Rules

```go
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
```

```text
less than nothing: true
map[note:by post state:open total:12]
```

A rule is about one field; fields without a rule, such as the note, are free. The server looks at
every write, by whatever program, and `Error.Place` names the field. Records that were there
before are not looked at.

| Rule | Asks for |
|---|---|
| `Required`, `Nullable` | the field to be there; null beside the type |
| `Min`, `Max`, `MinLen`, `MaxLen` | bounds of a number or of a length |
| `OneOf`, `TextFormat` | one of these values; an address, a date |
| `Compare` | a relation to another field of the record |
| `Unique` | no second record with the value; it needs an index |
| `ForeignKey` | a value that a record of another table has; that table needs an index |
| `Default`, `AutoNow`, `AutoNowAdd` | nothing: they fill the field in |

## Read rules back

`receipt.Rule.HasDefault` is true when the rule has a default, including an explicit null.
`Default == nil` alone cannot tell that from no default. The separate `settings` table below
demonstrates reading rules back and restoring their `Required`, `Min`, nullability, and default
information. It is not a complete schema clone: this reconstruction omits `Unsigned`, `Max`, `Len`,
`MinLen`, `MaxLen`, `OneOf`, `ArrayOf`, `Scalar`, `TextFormat`, `Compare`, `Unique`, `ForeignKey`,
`AutoNow`, and `AutoNowAdd`.

`receipt.Rule.Required` is a `*bool`, and `Min` is `any`; the server may omit either. Apply
`Required` only when its pointer is non-nil and true. Check `Min`'s concrete type before applying
it: an integer minimum is `int64`, and a fractional minimum is `float64`. Call `Default` only when
`HasDefault` is true, since `Default == nil` can mean an explicit null.

```go
if _, err := client.Run(ctx, db, ddl.CreateTable("settings").Schema(
	ddl.Rule(query.Field("missing"), ddl.Any),
	ddl.Rule(query.Field("null"), ddl.Any).Nullable().Default(nil),
	ddl.Rule(query.Field("set"), ddl.Any).Default("ready"),
	ddl.Rule(query.Field("required"), ddl.Int).Required().Min(1),
)); err != nil {
	return err
}

checkRequired := func(label string, schema receipt.Schema) error {
	for _, read := range schema.Rules {
		if len(read.Path) != 1 || read.Path[0] != "required" {
			continue
		}
		minimum, ok := read.Min.(int64)
		if read.Required == nil || !*read.Required || !ok || minimum != 1 {
			return fmt.Errorf("%s: required field rule is missing or changed", label)
		}
		fmt.Printf("%s required: %t, minimum: %d\n", label, *read.Required, minimum)
		return nil
	}
	return fmt.Errorf("%s: required field rule was not found", label)
}

schema, err := shamir.Fetch[receipt.Schema](ctx, client, db, ddl.GetTableSchema("settings"))
if err != nil {
	return err
}
if err := checkRequired("before reconstruction", schema); err != nil {
	return err
}
rules := make([]ddl.FieldRule, len(schema.Rules))
for i, read := range schema.Rules {
	rule := ddl.Rule(query.Path(read.Path...), ddl.FieldType(read.Type))
	if read.Required != nil && *read.Required {
		rule = rule.Required()
	}
	if minimum, ok := read.Min.(int64); ok {
		rule = rule.Min(minimum)
	} else if minimum, ok := read.Min.(float64); ok {
		rule = rule.MinFloat(minimum)
	}
	if read.Nullable != nil && *read.Nullable {
		rule = rule.Nullable()
	}
	if read.HasDefault {
		rule = rule.Default(read.Default)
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
if err := checkRequired("after reconstruction", restored); err != nil {
	return err
}
fmt.Println("settings schema restored")
```

```text
before reconstruction required: true, minimum: 1
after reconstruction required: true, minimum: 1
settings schema restored
```

A new table has no index yet, so `Unique` and a `ForeignKey` to itself come later, by
`ddl.AddSchemaRule`, which changes that field's rule and leaves every other rule intact. These
two, `OneOf`, `Scalar` and `Compare` stand in no migration.

## Indexes

```go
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
```

```text
FullScan
IndexScan
```

`Explain` reads nothing and tells how the server would do it, outside of a transaction: a read in a
`query.Snapshot` or `query.Serializable` one, and in a batch with `Transactional`, uses no index.
What a table has is the answer of `ddl.DescribeTable`, for `shamir.Fetch` with the type
`receipt.Table`.

| Index | Answers |
|---|---|
| `ddl.Hash` | equal values |
| `ddl.Unique` | equal values, and lets no second record have them |
| `ddl.Sorted` | ranges, the order with a `Limit`, [pages behind a record](../data/large-tables.md#one-page-after-the-other-a-list-for-people), the least and the greatest value |
| `ddl.FullText` | the words of a text, `FTS` |
| `ddl.Functional` | a function of a field, for example without regard to capitals |
| `ddl.Vector` | the nearest vectors |

Only a `ddl.Hash` index is built while others write. Every other kind holds back all writes to
the table until it is done, which takes minutes on a large one: make them before the data comes.
When the answer is lost meanwhile, see [Long jobs](jobs.md#an-index).

## What destroys needs a confirmation

```go
_, err := client.Run(ctx, db, ddl.DropTable("notes"))
fmt.Println("refused:", errors.Is(err, shamir.ErrConfirmationRequired))

if _, err := client.Run(ctx, db, ddl.DropTable("notes").Confirm()); err != nil {
	return err
}
_, err = client.Run(ctx, db, query.From("notes"))
fmt.Println("gone:", errors.Is(err, shamir.ErrUnknownTable))
```

```text
refused: true
gone: true
```

`Confirm` stands only where a person or a program has decided it, so a request that was built by
mistake can not remove a table. All operations of the package `ddl` take effect at once, also in
a batch with `Transactional`, and nothing undoes them.
