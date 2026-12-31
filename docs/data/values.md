# Values and types

## Records and structs

A struct says with the tag `shamir` which field goes where:

```go
type Product struct {
	Name   string        `shamir:"name"`
	Price  value.Decimal `shamir:"price"`
	Weight *float64      `shamir:"weight"`
	Tags   []string      `shamir:"tags"`
	Size   struct {
		Width  int `shamir:"width"`
		Height int `shamir:"height"`
	} `shamir:"size"`
	Since time.Time      `shamir:"since"`
	Rest  map[string]any `shamir:",rest"`
}
```

Structs are for reading. What is written is a map, whose values are ordinary Go values:

```go
since := time.Date(2026, time.March, 1, 9, 30, 0, 0, time.UTC)
_, err := client.Run(ctx, db, query.Insert("products", map[string]any{
	"name":   "lamp",
	"price":  value.Decimal("19.90"),
	"tags":   []string{"light", "home"},
	"size":   map[string]any{"width": 12, "height": 40},
	"since":  since.Format(time.RFC3339Nano),
	"colour": "red",
}))
if err != nil {
	return err
}
lamp, err := shamir.Fetch[Product](ctx, client, db, query.From("products"))
if err != nil {
	return err
}
fmt.Println(lamp.Name, lamp.Price, lamp.Tags, lamp.Size.Height)
fmt.Println(lamp.Weight == nil, lamp.Since.Equal(since), lamp.Rest)
```

```text
lamp 19.90 [light home] 40
true true map[colour:red]
```

| Tag | Meaning |
|---|---|
| `shamir:"name"` | the field `name` |
| `shamir:"_id"` | the id of the record, a `value.RecordID` |
| `shamir:"name,nullzero"` | a null is the zero value |
| `shamir:",rest"` | all fields that have no place of their own, in a `map[string]any` |
| `shamir:"-"` | not a field of the record |

Every exported field needs a tag. Fields of the record that the struct does not have are passed
over unless there is a `rest`, and a field that the record does not have stays zero: a program
that has to tell the difference takes a pointer.

## Nothing is rounded

An integer stays an integer and a float a float, also when both are 5:

```go
_, err := client.Run(ctx, db, query.Insert("products", map[string]any{
	"count": 5,
	"whole": 5.0,
	"most":  uint64(math.MaxUint64),
	"bytes": []byte{0, 255},
}))
if err != nil {
	return err
}
read, err := client.Run(ctx, db, query.From("products"))
if err != nil {
	return err
}
for _, name := range []string{"count", "whole", "most", "bytes"} {
	fmt.Printf("%s: %T %v\n", name, read.Rows[0].Fields[name], read.Rows[0].Fields[name])
}
```

```text
count: int64 5
whole: float64 5
most: uint64 18446744073709551615
bytes: []uint8 [0 255]
```

| Go value | Stored as | Read back into `any` |
|---|---|---|
| `int` and its like | integer | `int64`, or `uint64` above its range |
| `float64`, `float32` | float | `float64` |
| `string`, `bool`, `nil` | the same | the same |
| `[]byte` | bytes | `[]byte` |
| slices | list | `[]any` |
| `map[string]any`, `value.Object` | object | `map[string]any` |
| `value.Decimal`, `value.RecordID` | their text | `string`; a struct field of the type reads it again |
| `time.Time` | refused: write a text or a number | `string` or `int64` |

A rule of the table that asks for `ddl.Float` takes no integer: write `float64(n)`.

**Money and other decimals.** The server has no decimal type. A `value.Decimal` keeps its digits
and comes back as it was, but the server compares it as a text, where "9" comes after "10". Where
amounts are compared or added up, store an integer of the smallest unit: 1990 cents. A text from
outside becomes a decimal by `value.ParseDecimal`, which refuses what is none.

**Times.** `time.RFC3339Nano` in UTC is readable, and `time.Time` in a struct reads it. For
comparisons in a query an integer is better, `t.UnixMilli()`: the function
`query.Fn("datetime/now")` counts in milliseconds too.

## When a value does not fit

```go
type Wrong struct {
	Name int `shamir:"name"`
}
_, err := shamir.Fetch[[]Wrong](ctx, client, db, query.From("users").Limit(1))
fmt.Println(err)
fmt.Println(errors.Is(err, shamir.ErrDecode))
```

```text
shamir: row 0, field "name": a text does not fit a int [decode_failed, applied]
true
```

An integer that is too large for its field, a float for an integer, and null for a field that is
no pointer are the same kind of error. The error never shows the value, which may be a secret.
`applied` says that the request itself has run; see [Errors and outcomes](../program/errors.md).

## Null and missing

A field may be there with null, or not be there. Most conditions make no difference:

```go
colour := query.Field("colour")
for _, filter := range []query.Filter{colour.IsNull(), colour.NotExists(), colour.Ne("red")} {
	found, err := shamir.Fetch[[]Coloured](ctx, client, db,
		query.From("products").Where(filter).OrderBy(query.Field("name").Asc()))
	if err != nil {
		return err
	}
	fmt.Println(found)
}
```

Of a cup without the field, a pen with null and a red bag this gives:

```text
[{cup } {pen }]
[{cup }]
[{cup } {pen }]
```

The last line is not what SQL does: a record without a colour is not red, so `Ne` finds it.
Here `Coloured` reads the colour into a string, with `nullzero` for the null of the pen:

```go
type Coloured struct {
	Name   string `shamir:"name"`
	Colour string `shamir:"colour,nullzero"`
}
```
