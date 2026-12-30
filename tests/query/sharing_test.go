package query_test

import (
	"fmt"
	"math/big"
	"sync"
	"testing"

	"github.com/shamir-db/shamir-db-go/query"
	"github.com/shamir-db/shamir-db-go/value"
)

// Many goroutines extend one base and write it; `go test -race` watches them.
func TestSharedBase(t *testing.T) {
	filter := query.And(age.Gte(18), age.Lt(65))
	read := users.
		Where(filter).
		Select(name, age).
		GroupBy(name, age).
		OrderBy(name.Asc()).
		Limit(10)
	nested := query.SubBatch(query.NewBatch().Add("found", read)).Bind("a", 1)
	update := query.Update("users", map[string]any{"seen": query.Fn("NOW")}).Where(filter)
	options := []query.AddOption{query.DependsOn("read"), query.When(query.Literal(1).Eq(1))}
	base := query.NewBatch().Add("read", read).Add("nested", nested, options...).Limits(query.MaxQueries(9))
	request := query.Execute("app", base)
	before := namedText(t, request)

	extend := func(i int) query.Request {
		label := fmt.Sprintf("n%d", i)
		return query.Execute("app", base.
			Add("again", read.Where(age.Ne(i)).Select(score.As(label)).GroupBy(score).OrderBy(score.Desc()).Offset(uint64(i))).
			Add("inside", nested.Bind(label, i), options...).
			Add("update", update.Where(age.Ne(i)), options...).
			ReturnOnly("again").
			Limits(query.MaxOffset(uint64(i))))
	}
	const goroutines = 32
	want := make([]string, goroutines)
	for i := range want {
		want[i] = namedText(t, extend(i))
	}
	var group sync.WaitGroup
	for i := range goroutines {
		group.Go(func() {
			for range 20 {
				if text, err := extend(i).Named(); err != nil || string(text) != want[i] {
					t.Errorf("goroutine %d: got %s, %v\nwant %s", i, text, err, want[i])
					return
				}
				if text, err := request.Named(); err != nil || string(text) != before {
					t.Errorf("the base became %s, %v", text, err)
					return
				}
				if _, err := request.Lower(); err != nil {
					t.Error(err)
					return
				}
			}
		})
	}
	group.Wait()
}

// Two values that are made of one do not meet in its slices.
func TestStepsLeaveTheOldValue(t *testing.T) {
	text := func(op query.Operation) string { return namedText(t, in(op)) }
	read := users.Where(age.Eq(1), age.Eq(2)).OrWhere(age.Eq(3)).Where(age.Eq(4)).
		Select(name).Select(age).Select(city).
		GroupBy(name).GroupBy(age).GroupBy(city).
		Having(age.Eq(1)).Having(age.Eq(2)).Having(age.Eq(3)).
		OrderBy(name.Asc()).OrderBy(age.Asc()).OrderBy(city.Asc())
	nested := query.SubBatch(query.NewBatch().Add("x", users)).Bind("a", 1).Bind("b", 2).Bind("c", 3)
	update := query.Update("users", ada).Where(age.Eq(1)).Where(age.Eq(2)).Where(age.Eq(3))
	column := query.Sum(age)
	for name, pair := range map[string]struct {
		base query.Operation
		grow func(field query.FieldPath, label string) query.Operation
	}{
		"where":    {read, func(field query.FieldPath, _ string) query.Operation { return read.Where(field.Exists()) }},
		"select":   {read, func(field query.FieldPath, _ string) query.Operation { return read.Select(field) }},
		"group_by": {read, func(field query.FieldPath, _ string) query.Operation { return read.GroupBy(field) }},
		"having":   {read, func(field query.FieldPath, _ string) query.Operation { return read.Having(field.Exists()) }},
		"order_by": {read, func(field query.FieldPath, _ string) query.Operation { return read.OrderBy(field.Desc()) }},
		"bind":     {nested, func(_ query.FieldPath, label string) query.Operation { return nested.Bind(label, label) }},
		"update":   {update, func(field query.FieldPath, _ string) query.Operation { return update.Where(field.Exists()) }},
		"column":   {users.Select(column), func(_ query.FieldPath, label string) query.Operation { return users.Select(column.As(label)) }},
	} {
		before := text(pair.base)
		left := pair.grow(query.Field("left"), "left")
		leftText := text(left)
		right := pair.grow(query.Field("right"), "right")
		if again := text(left); again != leftText || again == text(right) {
			t.Errorf("%s: the first of two values became %s", name, again)
		}
		if again := text(pair.base); again != before {
			t.Errorf("%s: the old value became %s", name, again)
		}
	}
	base := query.NewBatch().Add("a", users).Add("b", users).Add("c", users)
	before := namedText(t, of(base))
	left := base.Add("left", users)
	leftText := namedText(t, of(left))
	_ = base.Add("right", users)
	if namedText(t, of(left)) != leftText || namedText(t, of(base)) != before {
		t.Error("a batch has changed")
	}
}

// What the caller changes later does not reach the values that were made before.
func TestGivenValuesAreCopied(t *testing.T) {
	record := map[string]any{"list": []any{1}, "map": map[string]any{"x": 1}}
	object := ordered("inner", ordered("x", 1))
	data := []byte{1, 2, 3}
	number := big.NewInt(1)
	names := []string{"address", "city"}
	vector := []float32{1, 2}
	aliases := []string{"a", "b"}
	list := value.List{1, 2}
	filters := []query.Filter{age.Eq(1), age.Eq(2)}
	args := []any{1, []any{2}}
	body := query.NewBatch().
		Add("a", query.Insert("users", record)).
		Add("b", query.Insert("users", object).OnConflictSelect(names...)).
		Add("c", users.Where(
			query.Path(names...).In(data, number, list),
			query.Path("v").VectorSimilarity(vector, 1),
			query.And(filters...),
			age.Computed("f", args...).Eq(query.Fn("f", args...)),
		), query.DependsOn(aliases...)).
		ReturnOnly(aliases...)
	before := namedText(t, of(body))

	record["list"].([]any)[0] = 9
	record["map"].(map[string]any)["x"] = 9
	record["new"] = 9
	object[0].Value.(value.Object)[0].Name = "y"
	object[0].Name = "outer"
	data[0], vector[0], list[0] = 9, 9, 9
	number.SetInt64(9)
	names[0], aliases[0] = "other", "c"
	filters[0] = age.Eq(9)
	args[0] = 9
	args[1].([]any)[0] = 9
	if after := namedText(t, of(body)); after != before {
		t.Errorf("\nbefore %s\nafter  %s", before, after)
	}
}
