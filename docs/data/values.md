# Values and types

## Records and structs

A struct says with the tag `shamir` which field goes where, when it is read and when it is written:

```go
type Size struct {
	Width  int `shamir:"width"`
	Height int `shamir:"height"`
}

type Product struct {
	Name   string         `shamir:"name"`
	Price  value.Decimal  `shamir:"price"`
	Weight *float64       `shamir:"weight"`
	Tags   []string       `shamir:"tags"`
	Size   Size           `shamir:"size"`
	Since  time.Time      `shamir:"since"`
	Note   string         `shamir:"note,omitzero"`
	Rest   map[string]any `shamir:",rest"`
}
```

`query.Insert`, `query.Update` and `query.Upsert` take such a struct, or a pointer to one, in the
place of a map:

```go
since := time.Date(2026, time.March, 1, 9, 30, 0, 0, time.UTC)
_, err := client.Run(ctx, db, query.Insert("products", Product{
	Name:  "lamp",
	Price: "19.90",
	Tags:  []string{"light", "home"},
	Size:  Size{Width: 12, Height: 40},
	Since: since,
	Rest:  map[string]any{"colour": "red"},
}))
if err != nil {
	return err
}
read, err := client.Run(ctx, db, query.From("products"))
if err != nil {
	return err
}
fmt.Println(read.Rows[0].Fields)
lamp, err := shamir.Decode[Product](read)
if err != nil {
	return err
}
fmt.Println(lamp.Name, lamp.Price, lamp.Size.Height, lamp.Since.Equal(since), lamp.Rest)
```

```text
map[colour:red name:lamp price:19.90 since:2026-03-01T09:30:00Z size:map[height:40 width:12] tags:[light home] weight:<nil>]
lamp 19.90 40 true map[colour:red]
```

| Tag | Read | Written |
|---|---|---|
| `shamir:"name"` | the field `name` | the same, also when it is empty |
| `shamir:"name,omitzero"` | the same | left out when it is the zero value |
| `shamir:"name,nullzero"` | null is the zero value | the zero value is null |
| `shamir:",rest"` | all fields that have no place of their own, in a `map[string]any` | its entries, beside the other fields |
| `shamir:"_id"` | the id of the record, a `value.RecordID` | never, see below |
| `shamir:"-"` | not a field of the record | not either |

Every exported field needs a tag. Fields of the record that the struct does not have are passed
over unless there is a `rest`, and a field that the record does not have stays zero: a program
that has to tell the difference takes a pointer.

**What is empty is written too.** A pointer, a slice and a map that are nil are stored as null, an
empty text as an empty text, and a slice without items as an empty list. An id or a time that was
never set is written like any other: a `value.RecordID` as `1111111111111111`, a `time.Time` as
`0001-01-01T00:00:00Z`. Such a field wants `nullzero` or `omitzero`, or to be a pointer. A
`value.Decimal` that was never set is no number and is refused.

`omitzero` is the option of `encoding/json` with this name: a new record does not have the field
then, and an update leaves the stored one as it was. So an update can not empty a field with this
option. `omitempty` is refused. A type with a method `IsZero` decides itself what is zero, for
`omitzero` and for `nullzero`: what it calls zero is left out, or becomes null.

A [rule of the table](../server/schema.md) takes null only when it is `Nullable`, and it gives its
`Default` only to a field that is not there. `omitzero` leaves the field out, but a zero that means
something goes the same way: with `Default(true)`, a `bool` that the program has set to false would
be stored as true. A pointer with `omitzero` tells the two apart: nil is left out, and false is
written.

In a map, and in a field of the type `any`, nil means something else: a nil `[]string` or `[]byte`
is an empty list or empty bytes there, and a nil `map[string]any` an empty object. Slices and maps
of structs are null in both.

**The id belongs to the server.** An update and an upsert leave out the `_id` that a struct has from
reading, so a record can be [read, changed and written back](read-and-write.md#read-change-write-back).
A new record has none yet: `query.Insert` refuses a struct whose `_id` is set, because the record
would get another one. To store a copy of a record, clear the field.

**A struct that can not be read again is refused**, before anything is sent. So is a value that has
no form, and the error says where it is, here in the second record:

```go
_, err := client.Run(ctx, db, query.Insert("products", []Product{
	{Name: "cup", Price: "3"},
	{Name: "pen"},
}))
fmt.Println(err)
```

```text
shamir: operation "result": record 1: "price": the text of the decimal is no plain number: it has digits and a fraction behind a point, no exponent and no `+` [invalid_input, not applied]
```

Structs may stand inside of a map too, alone, in slices and in maps. That is the way to write a
few fields, and those that the server works out:

```go
_, err := client.Run(ctx, db, query.Insert("products", map[string]any{
	"name":  "lamp",
	"size":  Size{Width: 12, Height: 40},
	"boxes": []Size{{20, 50}, {60, 50}},
	"seen":  query.Fn("datetime/now"),
}))
if err != nil {
	return err
}
lamp, err := shamir.Fetch[Product](ctx, client, db, query.From("products"))
if err != nil {
	return err
}
fmt.Println(lamp.Size.Height, lamp.Rest["boxes"])
```

```text
40 [map[height:50 width:20] map[height:50 width:60]]
```

In a struct an expression such as `query.Fn` stands in a field of the type `any`, or in the `rest`.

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
| `[]byte`, in a struct also `[32]byte` | bytes | `[]byte` |
| slices | list | `[]any` |
| `map[string]any`, `value.Object`, structs | object | `map[string]any` |
| `value.Decimal`, `value.RecordID` | their text | `string`; a struct field of the type reads it again |
| `time.Time` in a struct | RFC3339Nano text | a struct field of that type reads it again |
| `time.Time` in a map | refused: use formatted text or an integer | `string` or `int64` |
| `time.Duration` in a struct | signed integer nanoseconds | `int64` |


A `time.Time` and a `time.Duration` are distinct. A `time.Time` in a struct has the RFC3339Nano text
form above; it is refused in a map. A `time.Duration` in a struct is written as signed integer
nanoseconds; administrative receipt duration members decode from the unit named by each member. A
`time.Duration` does not mean a date or timestamp. When putting one in a map, convert it explicitly
into an integer in the intended unit, for example `int64(d)` for nanoseconds or
`int64(d / time.Millisecond)` for milliseconds.

A field of a struct may also have a type that is based on one of these, such as `type Level string`,
and any type that has `MarshalText` and `UnmarshalText`. In a map they are converted first.

A few values can be read and not written: a `big.Int` beyond 64 bits, which another program has
stored as a text, and a `value.Decimal` with an exponent or a `+`. They are refused, not changed.

A rule of the table that asks for `ddl.Float` takes no integer: write `float64(n)`.

**Money and other decimals.** The server has no decimal type. A `value.Decimal` keeps its digits
and comes back as it was, but the server compares it as a text, where "9" comes after "10". Where
amounts are compared or added up, store an integer of the smallest unit: 1990 cents. A text from
outside becomes a decimal by `value.ParseDecimal`, which refuses what is none.

**Times.** A `time.Time` in a struct is stored as text, `2026-03-01T09:30:00Z`; in a map,
`t.Format(time.RFC3339Nano)` gives the same. Its offset is preserved, so call `t.UTC()` where all
values should look alike; offsets with seconds, as old local times have, are refused. A time in a
map is refused: put its formatted text or an integer there. Text timestamps are for reading, not for
ranges or ordering, even in UTC: as text, `09:30:00.5Z` comes before `09:30:00Z`. For comparisons,
store an integer, `t.UnixMilli()` in an `int64` field; `query.Fn("datetime/now")` counts in
milliseconds too. `time.Duration` is a signed integer number of nanoseconds, not a timestamp;
convert it explicitly to the intended integer unit before putting it in a map.

## Administrative receipt times

Administrative receipts, root replies, and the query-result index status described here decode temporal wire members; record fields and
function values do not, even when a field is named `created_at_ns` or `time_ns`. The Unix-nanosecond
timestamps `started_at_unix_ns`, `next_run_unix_ns`, `time_ns`, `timestamp_ns`, `created_at_ns`,
`revoked_at_ns` and `expires_at_ns` decode to UTC `time.Time`; `completed_at` and
`completed_at_restart` are Unix milliseconds and decode to UTC `time.Time`. In `receipt.IndexWork`,
`receipt.IndexWorkState`'s `CompletedAt` is a `*time.Time` for either successful state, including success via crash recovery. A query result's `CompletedAt` on `shamir.Result` is `*time.Time` as well. `receipt.AuthKeyEnrollmentChallenge` has `ExpiresAt` as a `time.Time` decoded from Unix nanoseconds. For the deadline of a signed rotation, use `Until` on `shamir.KeyChange` (`time.Time`). `applied_at_unix_micros`
is Unix microseconds and decodes to UTC `time.Time`. The durations `idle_ns`,
`elapsed_ns`, `open_ns`, `total_nanos`, `receipt_age_ns`, `first_pending_age_ns` and `sync_duration_ns`
are nanoseconds; `uptime_ms` and `ttl_ms` are milliseconds; `max_age_secs`,
`changelog_retention_max_age_secs`, `interval_seconds` and `expires_in_secs` are seconds. They decode
to `time.Duration` in those units. An absent or null optional time or duration remains nil; an absent
non-pointer field remains zero. When decoded as `time.Duration`, `max_age_secs`, `ttl_ms` and
`changelog_retention_max_age_secs` saturate at the maximum `time.Duration`; an excessive count for
any other duration field is a decode error.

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
