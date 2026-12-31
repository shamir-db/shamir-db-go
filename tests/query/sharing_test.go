package query_test

import (
	"fmt"
	"math/big"
	"strings"
	"sync"
	"testing"

	"github.com/shamir-db/shamir-db-go/internal/named/form"
	"github.com/shamir-db/shamir-db-go/query"
	"github.com/shamir-db/shamir-db-go/value"
)

// Many goroutines extend one base and write it; `go test -race` watches them.
func TestSharedBase(t *testing.T) {
	// Three single steps leave room behind a slice, which a step that does not copy it
	// would write into.
	read := users.
		Where(age.Gte(18)).Where(age.Lt(65)).Where(name.Exists()).
		Select(name).Select(age).Select(city).
		GroupBy(name).GroupBy(age).GroupBy(city).
		Having(age.Gt(1)).Having(age.Gt(2)).Having(age.Gt(3)).
		OrderBy(name.Asc()).OrderBy(age.Asc()).OrderBy(city.Asc()).
		Limit(10)
	nested := query.SubBatch(query.NewBatch().Add("found", read)).Bind("a", 1).Bind("b", 2).Bind("c", 3)
	insert := query.Insert("users", map[string]any{"seen": query.Fn("datetime/now")})
	options := []query.AddOption{query.DependsOn("read"), query.DependsOn("nested"), query.When(query.Literal(1).Eq(1))}
	base := query.NewBatch().
		Add("read", read).
		Add("nested", nested, query.DependsOn("read")).
		Add("insert", insert, options...).
		Limits(query.MaxQueries(9))
	request := query.ExecuteRequest("app", base)
	before := namedText(t, request)

	extend := func(i int) query.Request {
		label := fmt.Sprintf("n%d", i)
		return query.ExecuteRequest("app", base.
			Add("again", read.
				Where(age.Ne(i)).
				Select(score.As(label)).
				GroupBy(score).
				Having(age.Ne(i)).
				OrderBy(score.Desc()).
				Offset(uint64(i))).
			Add("inside", nested.Bind(label, i), options...).
			Add("last", insert.Returning(query.Field(label)), options...).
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
				if _, err := form.Lower(request); err != nil {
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
	either := users.Where(age.Eq(1)).OrWhere(age.Eq(2)).OrWhere(age.Eq(3))
	source := query.Watch("users").Where(age.Eq(1)).Where(age.Eq(2)).Where(age.Eq(3))
	read := users.
		Where(age.Eq(1)).Where(age.Eq(2)).Where(age.Eq(3)).
		Select(name).Select(age).Select(city).
		GroupBy(name).GroupBy(age).GroupBy(city).
		Having(age.Eq(1)).Having(age.Eq(2)).Having(age.Eq(3)).
		OrderBy(name.Asc()).OrderBy(age.Asc()).OrderBy(city.Asc())
	nested := query.SubBatch(query.NewBatch().Add("x", users)).Bind("a", 1).Bind("b", 2).Bind("c", 3)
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
		"or_where": {either, func(field query.FieldPath, _ string) query.Operation { return either.OrWhere(field.Exists()) }},
		"source": {query.Subscribe(source), func(field query.FieldPath, _ string) query.Operation {
			return query.Subscribe(source.Where(field.Exists()))
		}},
		"column": {users.Select(column), func(_ query.FieldPath, label string) query.Operation { return users.Select(column.As(label)) }},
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
	object := ordered("inner", ordered("x", 1), "texts", []string{"a", "b"})
	data := []byte{1, 2, 3}
	number := big.NewInt(1)
	names := []string{"address", "city"}
	fields := []query.FieldPath{name, age}
	texts := []string{"a", "b"}
	vector := []float32{1, 2}
	aliases := []string{"a", "b"}
	list := value.List{1, 2}
	filters := []query.Filter{age.Eq(1), age.Eq(2)}
	args := []any{1, []any{2}}
	body := query.NewBatch().
		Add("a", query.Insert("users", record)).
		Add("b", query.Insert("users", object).OnConflictSelect(fields...)).
		Add("c", users.Where(
			query.Path(names...).In(data, number, query.Fn("a/f", list, texts)),
			query.Path("v").VectorSimilarity(vector, 1),
			query.And(filters...),
			age.Computed("lower", args...).Eq(query.Fn("a/f", args...)),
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
	names[0], aliases[0], fields[0], texts[0] = "other", "c", score, "c"
	object[1].Value.([]string)[0] = "c"
	filters[0] = age.Eq(9)
	args[0] = 9
	args[1].([]any)[0] = 9
	if after := namedText(t, of(body)); after != before {
		t.Errorf("\nbefore %s\nafter  %s", before, after)
	}
}

// The same for a struct, whose lists and pointers are still those of the caller.
func TestAGivenStructIsCopied(t *testing.T) {
	number := 1
	given := everything{
		Age: &number, Balance: "1", Key: []byte{1}, Levels: []level{"a"}, Others: []*town{{City: "Bonn"}},
		Counts: map[level]int64{"a": 1}, List: value.List{1}, Anything: []any{1}, Hugest: big.NewInt(1),
	}
	records := []everything{given}
	request := of(query.NewBatch().Add("a", query.Insert("users", records)).Add("b", query.UpdateAll("users", &given)))
	before := namedText(t, request)

	number, records[0].Active, given.Active = 9, true, true
	given.Key[0], given.Levels[0], given.Others[0].City = 9, "b", "Rome"
	given.Counts["a"], given.List[0], given.Anything.([]any)[0] = 9, 9, 9
	given.Hugest.SetInt64(9)
	if after := namedText(t, request); after != before {
		t.Errorf("\nbefore %s\nafter  %s", before, after)
	}
}

// Many goroutines meet a type at the same moment, which contains itself; `go test -race` watches
// how its tags are read.
func TestATypeThatManyMeetAtOnce(t *testing.T) {
	type parent struct {
		Name     string            `shamir:"name"`
		Children []*parent         `shamir:"children"`
		ByName   map[string]parent `shamir:"by_name"`
	}
	family := parent{Name: "Ada", Children: []*parent{{Name: "Bo"}}, ByName: map[string]parent{"x": {Name: "Kim"}}}
	const none = `"by_name":null,"children":null`
	want := `{"by_name":{"x":{` + none + `,"name":"Kim"}},"children":[{` + none + `,"name":"Bo"}],"name":"Ada"}`
	begin := make(chan struct{})
	var group sync.WaitGroup
	for range 32 {
		group.Go(func() {
			<-begin
			for _, op := range []query.Operation{query.Insert("users", family), query.UpdateAll("users", map[string]any{"in": &family})} {
				if text, err := in(op).Named(); err != nil || !strings.Contains(string(text), want) {
					t.Errorf("got %s, %v\nwant %s", text, err, want)
				}
			}
		})
	}
	close(begin)
	group.Wait()
}

// Whatever is printed of a builder says what it is and holds no value of the caller.
func TestPrintedBuilders(t *testing.T) {
	const secret = "hunter2"
	record := map[string]any{"password": secret}
	filter := query.Field("password").Eq(secret)
	expression := query.Fn("a/f", secret)
	batch := query.NewBatch().Add("a", query.Insert("users", record))
	for want, made := range map[string]any{
		`query.Request{op: "execute", db: "app"}`:  query.ExecuteRequest("app", batch),
		`query.Request{op: "fetch_next"}`:          query.FetchNextRequest(1, 2),
		`query.Request{op: "get_record", db: "a"}`: query.GetRecordRequest("a", "b", "c", recordID),
		`query.Batch{1 operations}`:                batch,
		`query.Query{"second", "users"}`:           users.Repo("second").Where(filter).After(secret),
		`query.InsertOp{"users"}`:                  query.Insert("users", record),
		`query.UpdateOp{"users"}`:                  query.Update("users", record, filter),
		`query.UpsertOp{"users"}`:                  query.Upsert("users", record, record),
		`query.DeleteOp{"users"}`:                  query.Delete("users", filter),
		`query.CallOp{"f"}`:                        query.Call("f", secret),
		`query.SubBatchOp{1 bindings}`:             query.SubBatch(batch).Bind("x", secret),
		`query.ForEachOp{"x"}`:                     query.ForEach([]any{secret}, "x", batch),
		`query.SubscribeOp{1 sources}`:             query.Subscribe(query.Watch("users").Where(filter)),
		`query.UnsubscribeOp{7}`:                   query.Unsubscribe(7),
		`query.Source{"users"}`:                    query.Watch("users").Where(filter),
		`query.Filter{eq}`:                         filter,
		`query.Choice{eq}`:                         query.Choice{If: filter, Then: secret},
		`query.Expr{$fn}`:                          expression,
		`query.Expr{}`:                             query.Literal(secret),
		`query.Column{"x"}`:                        expression.As("x"),
		`query.Aggregate{percentile}`:              query.AggregateFn("percentile", age, secret),
		`query.ComputedField{"lower"}`:             query.Field("password").Computed("lower", secret),
	} {
		for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%d"} {
			if got := fmt.Sprintf(verb, made); got != want {
				t.Errorf("%s: got %s, want %s", verb, got, want)
			}
		}
	}
	// Package fmt prints a field without a capital letter without asking it for its Format.
	for _, made := range []any{
		query.ExecuteRequest("app", batch), batch, query.SubBatch(batch).Bind("x", secret), query.ForEach([]any{secret}, "x", batch),
		query.Subscribe(query.Watch("users").Where(filter)).DeliverBatch(query.SubBatch(batch)),
	} {
		hidden := struct{ held any }{made}
		for _, verb := range []string{"%v", "%+v", "%#v", "%s"} {
			if got := fmt.Sprintf(verb, hidden); strings.Contains(got, secret) || strings.Contains(got, "password") {
				t.Errorf("%s: %T in a struct is printed as %s", verb, hidden.held, got)
			}
		}
	}
	branch := fmt.Sprintf("%+v", query.Branch{Alias: "a", If: filter, Op: query.Insert("users", record)})
	if branch != `{Alias:a If:query.Filter{eq} Op:query.InsertOp{"users"}}` {
		t.Errorf("a branch is printed as %s", branch)
	}
}
