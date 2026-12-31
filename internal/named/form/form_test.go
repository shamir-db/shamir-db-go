package form_test

import (
	"errors"
	"fmt"
	"testing"

	"github.com/shamir-db/shamir-db-go/internal/named/form"
	"github.com/shamir-db/shamir-db-go/internal/named/tree"
	"github.com/shamir-db/shamir-db-go/query"
	"github.com/shamir-db/shamir-db-go/value"
)

// adminRequest is the request of a second public package, beside query.Request.
type adminRequest struct{ body form.Request }

func (r adminRequest) Named() ([]byte, error)         { return r.body.Named(refuse) }
func (r adminRequest) Format(state fmt.State, _ rune) { r.body.Show(state, "admin.Request") }

func refuse(place, reason string) error { return &query.Error{Place: place, Reason: reason} }

func init() {
	form.Register(refuse, func(r adminRequest) form.Request { return r.body })
	form.Speak("kick_sessions", form.Vocabulary{Members: map[string]form.Word{"user": {Step: "user"}, "session": {Step: "session"}}})
	form.Speak("create_index", form.Vocabulary{Call: "CreateIndex", Named: true, Members: map[string]form.Word{
		"table": {Step: "On"}, "fields": {Step: "Field"}, "vector_dim": {Step: "Dimensions", Inside: form.InsideNames},
	}})
	form.Speak("add_schema_rule", form.Vocabulary{Call: "AddSchemaRule", Members: map[string]form.Word{"rule": {Step: "rule", Inside: form.InsideNames}}})
	form.Speak("interner_touch", form.Vocabulary{Call: "Touch"})
}

// operation is one of a second public package.
type operation value.Object

func (op operation) Operation() form.Part { return form.Part{Tree: value.Object(op)} }

func kick(members ...value.Member) adminRequest {
	return adminRequest{form.NewRequest("kick_sessions", func(o *form.Object) {
		for _, member := range members {
			o.Set(member.Name, member.Value)
		}
	})}
}

// Requests of two packages are written, lowered and refused by the same code.
func TestSecondPackage(t *testing.T) {
	right := kick(value.Member{Name: "user", Value: "alice"}, value.Member{Name: "session", Value: nil}, value.Member{Name: "hmac", Value: nil})
	text, err := right.Named()
	if want := `{"op":"kick_sessions","user":"alice","session":null,"hmac":null}`; err != nil || string(text) != want {
		t.Errorf("got %s, %v, want %s", text, err, want)
	}
	for _, request := range []any{right, query.ExecuteRequest("app", query.NewBatch())} {
		if lowered, err := form.Lower(request); err != nil || lowered == nil {
			t.Errorf("%v is not lowered: %v", request, err)
		}
	}
	if got := fmt.Sprintf("%+v", right); got != `admin.Request{op: "kick_sessions"}` {
		t.Errorf("printed as %s", got)
	}
	inDatabase := adminRequest{form.NewRequest("get_ddl_op_status", func(o *form.Object) { o.Database("app") })}
	if got := fmt.Sprint(inDatabase); got != `admin.Request{op: "get_ddl_op_status", db: "app"}` {
		t.Errorf("printed as %s", got)
	}
	for _, wrong := range []any{nil, 5, (*adminRequest)(nil), &right} {
		if lowered, err := form.Lower(wrong); err == nil || lowered != nil {
			t.Errorf("%T is a request: %v", wrong, lowered)
		}
	}
	for name, request := range map[string]adminRequest{"empty": {}, "wrong": kick()} {
		_, err := request.Named()
		_, again := form.Lower(request)
		var mistake *query.Error
		if !errors.As(err, &mistake) || again == nil || again.Error() != err.Error() {
			t.Errorf("%s: got %v and %v", name, err, again)
		}
	}
}

func TestWalkValueSendsSetValueToOthers(t *testing.T) {
	called := false
	walk := form.WalkRecords(func(_ *form.Walk, given any, _ int) (any, bool, error) {
		if _, ok := given.(tree.SetValue); ok {
			called = true
			return []any{"handled by others"}, true, nil
		}
		return nil, false, nil
	})

	got, err := walk.Value(tree.SetValue{int64(1)}, 0)
	if err != nil || !called || fmt.Sprint(got) != "[handled by others]" {
		t.Errorf("Walk.Value(SetValue): got %v, %v; callback called = %v", got, err, called)
	}
}

// A refusal of the form is placed in the words of the operation or the request.
func TestWordsOfAnOperation(t *testing.T) {
	add := func(op operation, options ...query.AddOption) query.Request {
		return query.ExecuteRequest("app", query.NewBatch().Add("a", op, options...))
	}
	index := func(name string, given any) operation {
		op := operation{{Name: "create_index", Value: "by_age"}, {Name: "table", Value: "users"}, {Name: "fields", Value: []any{[]any{"age"}}}}
		for i := range op {
			if op[i].Name == name {
				op[i].Value = given
				return op
			}
		}
		return append(op, value.Member{Name: name, Value: given})
	}
	for _, row := range []struct {
		request interface{ Named() ([]byte, error) }
		place   string
	}{
		{kick(value.Member{Name: "user", Value: int64(5)}, value.Member{Name: "session", Value: nil}), "user"},
		{kick(value.Member{Name: "user", Value: "alice"}), "session"},
		{kick(value.Member{Name: "user", Value: "alice"}, value.Member{Name: "other", Value: true}), "other"},
		{add(index("table", int64(7))), `operation "a": CreateIndex "by_age": On`},
		{add(index("fields", []any{"age"})), `operation "a": CreateIndex "by_age": Field`},
		{add(index("vector_dim", "x")), `operation "a": CreateIndex "by_age": Dimensions`},
		{add(index("surprise", true)), `operation "a": CreateIndex "by_age": surprise`},
		{add(index("table", "users"), query.DependsOn("b")), `operation "a": DependsOn`},
		{add(index("table", "users"), query.When(query.Param("p").Eq(1))), `operation "a": When: Eq: left: Param "p"`},
		{
			add(operation{{Name: "add_schema_rule", Value: "users"}, {Name: "rule", Value: value.Object{
				{Name: "path", Value: []any{"age", int64(1)}}, {Name: "type", Value: "any"},
			}}}),
			`operation "a": AddSchemaRule: rule: path[1]`,
		},
		{add(operation{{Name: "interner_touch", Value: "main"}, {Name: "names", Value: []any{int64(1)}}}), `operation "a": Touch: names[0]`},
		{add(operation{{Name: "drop_table", Value: int64(1)}}), `operation "a": drop_table`},
	} {
		_, err := row.request.Named()
		var mistake *query.Error
		if !errors.As(err, &mistake) || mistake.Place != row.place {
			t.Errorf("got  %v\nwant the place %s", err, row.place)
		}
	}
}
