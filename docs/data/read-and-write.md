# Reading and writing

A request is made of values: `query.From("users")` is a read, `query.Insert` a write, and each
step such as `Where` gives a new value and leaves the old one as it was. Nothing is sent before
`Client.Run`, `shamir.Fetch` or `Client.Execute` gets it. The examples use
[the shop](../README.md#the-shop-of-the-examples).

## Write new records

```go
added, err := client.Run(ctx, db, query.Insert("users",
	map[string]any{"name": "Lea", "email": "lea@example.com", "age": 29},
	map[string]any{"name": "Tom", "email": "tom@example.com"},
))
if err != nil {
	return err
}
for _, row := range added.Rows {
	fmt.Println("added", row.Fields["name"])
}
```

```text
added Lea
added Tom
```

A record is a map, a [struct with tags](values.md#records-and-structs), or a `value.Object` where
the order of the fields matters; `query.Insert("users", list)` takes a slice of them. A table does
not say which fields there are, so Tom needs no age. Both records are stored together, or none of
them. The answer has them as they were stored, each with the id that the server has given it, in
`Row.ID`; `Returning` keeps the answer small.

## Read

```go
adults, err := shamir.Fetch[[]User](ctx, client, db, query.From("users").
	Where(query.Field("age").Gte(18)).
	OrderBy(query.Field("name").Asc()).
	Limit(10))
if err != nil {
	return err
}
for _, user := range adults {
	fmt.Println(user.Name, user.Age)
}
```

```text
Ada 37
Bo 40
```

`shamir.Fetch` runs one operation and makes a Go value of the answer; `[]User` takes all
records. Without `OrderBy` the order is no promise.

A type that is no slice wants exactly one record. None is `ErrNotFound`, and several are an
error too:

```go
for _, address := range []string{"ada@example.com", "eve@example.com"} {
	user, err := shamir.Fetch[User](ctx, client, db,
		query.From("users").Where(query.Field("email").Eq(address)))
	switch {
	case errors.Is(err, shamir.ErrNotFound):
		fmt.Println("nobody has the address", address)
	case err != nil:
		return err
	default:
		fmt.Println(user.Name, "has the address", address)
	}
}
```

```text
Ada has the address ada@example.com
nobody has the address eve@example.com
```

## Conditions

A condition is a value too, so it can have a name and be used again. Several arguments of
`Where`, and several calls of it, have to hold together.

```go
isYoung := query.Field("age").Lt(18)
isBo := query.Field("email").Like("bo@%")
users, err := shamir.Fetch[[]User](ctx, client, db, query.From("users").
	Where(query.Or(isYoung, isBo)).
	OrderBy(query.Field("age").Desc()))
if err != nil {
	return err
}
for _, user := range users {
	fmt.Println(user.Name)
}
```

```text
Bo
Kim
```

| Condition | Methods of a field |
|---|---|
| compare | `Eq`, `Ne`, `Gt`, `Gte`, `Lt`, `Lte`, `Between` |
| one of several | `In`, `NotIn`; a slice is spread, `In(query.List(names)...)` |
| texts | `Like`, `ILike`, `Regex`, `FTS` for whole words |
| lists | `Contains`, `ContainsAny`, `ContainsAll` |
| missing or null | `IsNull`, `IsNotNull`, `Exists`, `NotExists` |
| together | `query.And`, `query.Or`, `query.Not` |

`query.Path("address", "city")` is a field inside of another one. A value from outside, such as
the text of a form, is always data: it can not become a part of the query.

## Count and add up

```go
type Spent struct {
	User   string `shamir:"user"`
	Orders int    `shamir:"orders"`
	Total  int    `shamir:"spent"`
}
all, err := shamir.Fetch[[]Spent](ctx, client, db, query.From("orders").
	Select(
		query.Field("user"),
		query.CountAll().As("orders"),
		query.Sum(query.Field("total")).As("spent"),
	).
	GroupBy(query.Field("user")).
	OrderBy(query.Field("spent").Desc()))
if err != nil {
	return err
}
for _, spent := range all {
	fmt.Println(spent.User, spent.Orders, spent.Total)
}
```

```text
Ada 2 75
Bo 1 50
Kim 1 20
```

`Select` chooses the columns, `As` names them, and `Having` is a condition on the groups.

## Change

```go
paid, err := client.Run(ctx, db, query.Update("orders",
	map[string]any{"state": "paid"},
	query.And(query.Field("user").Eq("Ada"), query.Field("state").Eq("open")),
).Returning(query.ReturnChanged, query.Field("number")))
if err != nil {
	return err
}
for _, row := range paid.Rows {
	fmt.Println("the order", row.Fields["number"], "is paid")
}
```

```text
the order 1 is paid
```

The fields of the map are set and all others stay. A list or an object is one value: the new one
takes the place of the whole old one. An update that finds nothing is no error. The answer does
not say how many records were changed: that is what `Returning` is for. `query.UpdateAll` changes
every record of the table; there is no way to do that by leaving something out.

### Read, change, write back

An update takes a struct as well:

```go
isBo := query.Field("email").Eq("bo@example.com")
bo, err := shamir.Fetch[User](ctx, client, db, query.From("users").Where(isBo))
if err != nil {
	return err
}
bo.Name = "Bob"
bo.Age++
changed, err := client.Run(ctx, db, query.Update("users", bo, isBo).Returning(query.ReturnChanged))
if err != nil {
	return err
}
fmt.Println(changed.Rows[0].Fields)
```

```text
map[age:41 email:bo@example.com name:Bob]
```

The struct sets all of its fields, also those that nobody has changed, and an empty one becomes
empty. So it is for a record that was read into it before; a single field is set with a map. The
`_id` that the struct has from reading is left out and chooses nothing: that is what the condition
is for. A field of the record that the struct does not have stays as it was. An object inside is
replaced as a whole, so its struct needs a `rest` when it may have more fields.

When somebody else changes the record between the two requests, that change is overwritten. Both
belong into a [transaction](transactions.md#two-at-the-same-time) then.

### Change or add

`query.Upsert` changes the record with this key, or adds it:

```go
_, err := client.Run(ctx, db, query.Upsert("users",
	map[string]any{"email": "bo@example.com"},
	map[string]any{"email": "bo@example.com", "age": 41}))
if err != nil {
	return err
}
```

The key is written into the new record too, because it is not added by itself. Two upserts of
the same new key at the same moment add two records unless a unique index forbids it, so make
one: [Tables, indexes and migrations](../server/schema.md).

## Remove

```go
removed, err := client.Run(ctx, db,
	query.Delete("orders", query.Field("state").Eq("paid")).Returning(query.Field("number")))
if err != nil {
	return err
}
fmt.Println(len(removed.Rows), "orders are gone")
```

```text
2 orders are gone
```

## One record by its id

```go
id := added.Rows[0].ID

reply, err := client.Do(ctx, query.GetRecordRequest(db, "main", "users", id))
if err != nil {
	return err
}
lea, err := shamir.Decode[User](reply)
if err != nil {
	return err
}
fmt.Println(lea.Name, lea.ID == id)
```

```text
Lea true
```

The id is not a field, and no condition finds a record by it: this request reads one. To change
or remove a record, ask for a field of your own that is unique. The text of an id,
`id.String()`, can stand in a field of another record, and `value.ParseRecordID` reads it again.

Next: [Values and types](values.md), and [Batches and references](batches.md) for several
operations in one request.
