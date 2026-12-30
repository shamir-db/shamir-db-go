package lower

import (
	"testing"

	"github.com/shamir-db/shamir-db-go/internal/schema"
)

// Every type that a request reaches has a form here: by the tables alone, or by a
// function that is bound to it.
func TestEveryTypeOfARequestHasAForm(t *testing.T) {
	p, err := load()
	if err != nil {
		t.Fatal(err)
	}
	c := closure{t: t, plan: p, seen: map[string]bool{}}
	// Those below the first are reached through a function, not through a table.
	for _, typ := range []*schema.Type{p.root, p.body, p.queryEntry, p.operations, p.filterExpr, p.cond, p.events} {
		c.visit(typ, "a request")
	}
	c.members(p.filters.Name, nil, p.filters.Variants())
	for name := range valueFuncs() {
		if !c.seen[name] {
			t.Errorf("no request reaches %s, which has a function", name)
		}
	}
	for name := range recordFuncs() {
		if !c.seen[name] {
			t.Errorf("no request reaches %s, which has a function", name)
		}
	}
}

type closure struct {
	t    *testing.T
	plan *plan
	seen map[string]bool
}

func (c closure) visit(typ *schema.Type, from string) {
	if c.seen[typ.Name] {
		return
	}
	c.seen[typ.Name] = true
	switch typ.Name {
	case "OutputSlot", "OutputSlots", "Scopes":
		// Made by the walk, see member.
		return
	case "SubBatchOp", "ForEachOp":
		// Their functions read every member.
		return
	}
	if c.plan.values[typ.Index] != nil {
		return
	}
	switch {
	case typ.Kind == schema.KindRule, typ.Kind == schema.KindEnvelope, typ.Flags.Rule, typ.Form.Pair, typ.Form.Inline:
		c.t.Errorf("%s has no named form, and %s needs one", typ.Name, from)
	}
	c.members(typ.Name, typ.Members.All(), typ.Variants())
}

func (c closure) members(owner string, members []*schema.Member, variants []*schema.Variant) {
	for _, member := range members {
		c.ref(member.Type, owner+"."+member.Name)
	}
	for _, variant := range variants {
		c.members(owner+"::"+variant.Name, variant.Members.All(), nil)
	}
}

func (c closure) ref(ref *schema.Ref, from string) {
	switch ref.Op {
	case schema.OpNamed:
		c.visit(ref.Type, from)
	case schema.OpMap, schema.OpTuple, schema.OpByteSeq:
		c.t.Errorf("%s has a type without a named form", from)
	}
	for _, arg := range ref.Args {
		c.ref(arg, from)
	}
}

func TestPlanNeedsItsTypes(t *testing.T) {
	if _, err := newPlan(&schema.Tables{}); err == nil {
		t.Error("a plan was made of no tables")
	}
}

func TestStepsOfAPath(t *testing.T) {
	for path, want := range map[string]struct {
		step
		rest string
	}{
		"[]":                     {step{isAll: true}, ""},
		"[].a":                   {step{isAll: true}, ".a"},
		"[12][3]":                {step{index: 12, isIndex: true}, "[3]"},
		"[18446744073709551615]": {step{index: 1<<64 - 1, isIndex: true}, ""},
		".a.b":                   {step{name: "a"}, ".b"},
		"a b[0]":                 {step{name: "a b"}, "[0]"},
	} {
		if next, rest, ok := nextStep(path); !ok || next != want.step || rest != want.rest {
			t.Errorf("%q: got %+v, %q, %v", path, next, rest, ok)
		}
	}
	for _, path := range []string{"[", "[0", "[x]", "[-1]", "[+1]", "[18446744073709551616]", ".", "..a", "]", ".[0]"} {
		if next, _, ok := nextStep(path); ok {
			t.Errorf("%q: got %+v", path, next)
		}
	}
}
