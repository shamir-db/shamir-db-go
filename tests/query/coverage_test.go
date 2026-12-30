package query_test

import (
	"maps"
	"reflect"
	"slices"
	"testing"

	"github.com/shamir-db/shamir-db-go/internal/msgpack"
	"github.com/shamir-db/shamir-db-go/internal/named/tree"
	"github.com/shamir-db/shamir-db-go/internal/schema"
	"github.com/shamir-db/shamir-db-go/query"
)

// scope are the variants of the two large enums that this package builds; the others are
// those of the administration and of the client.
var scope = map[string][]string{
	"DbRequest": {"execute", "get_record", "create_cursor", "fetch_next", "cancel_cursor"},
	"BatchOp": {
		"from", "insert_into", "update", "set", "delete_from", "call", "batch", "for_each", "subscribe", "unsubscribe",
	},
}

const (
	leftOut  = "it is the default, which the bytes leave out"
	noNamed  = "it has no named form yet: functions that take names of fields (NAMED_FORM.md, section 8)"
	readOnly = "it stands only in such an argument"
	sameAsEq = "it is another name of `eq`"
)

// without are the parts that no request of this package has, and why.
var without = map[string]string{
	"Pagination::None":                   leftOut,
	"Temporal::latest":                   leftOut,
	"Filter::field":                      sameAsEq,
	"Filter::field.field":                sameAsEq,
	"Filter::field.value":                sameAsEq,
	"FilterValue::LiteralKey":            noNamed,
	"FilterValue::LiteralKey.key":        noNamed,
	"FilterValue::Navigation":            noNamed,
	"FilterValue::Navigation.steps":      noNamed,
	"FilterValue::LiteralDocument":       noNamed,
	"FilterValue::LiteralDocument.value": noNamed,
	"DocumentStep::Field":                readOnly,
	"DocumentStep::Index":                readOnly,
}

func loadTables(t testing.TB) *schema.Tables {
	t.Helper()
	tables, err := schema.Load()
	if err != nil {
		t.Fatal(err)
	}
	return tables
}

// Every operation, variant and member of the scope that the tables have stands in a case.
// A member with a default counts only with another value than that.
func TestEveryPartHasACase(t *testing.T) {
	request, err := loadTables(t).Ref("DbRequest")
	if err != nil {
		t.Fatal(err)
	}
	wanted := map[string]bool{}
	list(request, wanted, map[string]bool{})
	used := usage{t: t, labels: map[string]bool{}}
	for _, c := range allCases() {
		decoded, err := msgpack.Decode(encode(t, lower(t, c.request)))
		if err != nil {
			t.Fatal(err)
		}
		used.value(request, decoded)
	}
	for _, label := range slices.Sorted(maps.Keys(wanted)) {
		if reason, excused := without[label]; excused == used.labels[label] {
			if excused {
				t.Errorf("%s has a case and needs no excuse: %s", label, reason)
			} else {
				t.Errorf("no case has %s", label)
			}
		}
	}
	for label := range without {
		if !wanted[label] {
			t.Errorf("the tables have no %s, which is excused", label)
		}
	}
}

func inScope(typ *schema.Type, variant *schema.Variant) bool {
	names, limited := scope[typ.Name]
	return !limited || slices.Contains(names, variant.Name)
}

// list collects the labels of everything that a type reaches: `Filter::eq`,
// `Filter::eq.value`, `Select.items`.
func list(ref *schema.Ref, labels, seen map[string]bool) {
	for _, arg := range ref.Args {
		list(arg, labels, seen)
	}
	if ref.Op != schema.OpNamed || seen[ref.Type.Name] {
		return
	}
	typ := ref.Type
	seen[typ.Name] = true
	members := func(owner string, members []*schema.Member) {
		for _, member := range members {
			labels[owner+"."+member.Name] = true
			list(member.Type, labels, seen)
		}
	}
	switch typ.Kind {
	case schema.KindStruct:
		members(typ.Name, typ.Members.All())
	case schema.KindNewtype:
		list(typ.Members.All()[0].Type, labels, seen)
	case schema.KindEnum:
		for _, variant := range typ.Variants() {
			switch owner := typ.Name + "::" + variant.Name; {
			case !inScope(typ, variant):
			case variant.Shape == schema.ShapeStruct:
				labels[owner] = true
				members(owner, variant.Members.All())
			case variant.Shape == schema.ShapeNewtype:
				labels[owner] = true
				list(variant.Members.All()[0].Type, labels, seen)
			default:
				labels[owner] = true
			}
		}
	}
}

// usage collects the labels of what a decoded request has.
type usage struct {
	t      *testing.T
	labels map[string]bool
}

func (u usage) value(ref *schema.Ref, node any) {
	switch ref.Op {
	case schema.OpOption:
		if node != nil {
			u.value(ref.Item(), node)
		}
	case schema.OpList, schema.OpFixed:
		items, _ := node.([]any)
		for _, item := range items {
			u.value(ref.Args[0], item)
		}
	case schema.OpMap:
		entries, _ := node.(msgpack.Map)
		for _, entry := range entries {
			u.value(ref.Args[1], entry.Value)
		}
	case schema.OpNamed:
		u.named(ref.Type, node)
	}
}

func (u usage) named(typ *schema.Type, node any) {
	switch typ.Name {
	case "InsertRow":
		packed, _ := node.([]byte)
		u.document(u.unpack(packed))
		return
	case "WriteDVal", "LiteralDVal":
		u.document(node)
		return
	case "FieldTarget":
		if _, isPath := node.([]any); isPath {
			return
		}
	}
	switch typ.Kind {
	case schema.KindStruct:
		u.members(typ.Name, typ.Members, node)
	case schema.KindNewtype:
		u.value(typ.Members.All()[0].Type, node)
	case schema.KindEnum:
		number, isUnit := node.(uint64)
		var payload any
		if entries, _ := node.(msgpack.Map); len(entries) == 1 {
			number, isUnit = entries[0].Key.(uint64)
			payload = entries[0].Value
		}
		variant := typ.VariantAt(number)
		if !isUnit || variant == nil {
			u.t.Fatalf("%v is no variant of %s", node, typ.Name)
		}
		owner := typ.Name + "::" + variant.Name
		u.labels[owner] = true
		switch variant.Shape {
		case schema.ShapeNewtype:
			u.value(variant.Members.All()[0].Type, payload)
		case schema.ShapeStruct:
			u.members(owner, variant.Members, payload)
		}
	}
}

func (u usage) members(owner string, members schema.Members, node any) {
	entries, _ := node.(msgpack.Map)
	for _, entry := range entries {
		number, _ := entry.Key.(uint64)
		member := members.At(number)
		if member == nil {
			u.t.Fatalf("%s has no member %v", owner, entry.Key)
		}
		if !isDefault(member, entry.Value) {
			u.labels[owner+"."+member.Name] = true
		}
		u.value(member.Type, entry.Value)
	}
}

func isDefault(member *schema.Member, node any) bool {
	if member.Default == nil {
		return node == nil
	}
	defaults, isMap := member.Default.Value.(msgpack.Map)
	if !isMap {
		return reflect.DeepEqual(member.Default.Value, node)
	}
	entries, _ := node.(msgpack.Map)
	for _, entry := range entries {
		// A member that is not among the defaults is absent by default.
		var want any
		for _, inner := range defaults {
			if inner.Key == entry.Key {
				want = inner.Value
			}
		}
		if !reflect.DeepEqual(want, entry.Value) {
			return false
		}
	}
	return true
}

// document looks for the expressions among the data of a record.
func (u usage) document(node any) {
	switch node := node.(type) {
	case []any:
		for _, item := range node {
			u.document(item)
		}
	case msgpack.Map:
		for _, entry := range node {
			u.document(entry.Value)
		}
	case msgpack.Ext:
		u.named(loadTables(u.t).Type("FilterValue"), u.unpack(node.Data))
	}
}

func (u usage) unpack(packed []byte) any {
	node, err := msgpack.Decode(packed)
	if err != nil {
		u.t.Fatal(err)
	}
	return node
}

// What Limits writes for a limit that nobody has given is what the tables say.
func TestDefaultLimits(t *testing.T) {
	root, err := tree.Parse([]byte(namedText(t, query.ExecuteRequest("app", query.NewBatch().Limits()))))
	if err != nil {
		t.Fatal(err)
	}
	batch, _ := tree.Get(root, "batch")
	given, _ := tree.Get(batch, "limits")
	written, _ := tree.MembersOf(given)
	limits := loadTables(t).Type("BatchLimits").Members
	count := 0
	for name, limit := range written.All() {
		count++
		member := limits.Named(name)
		if member == nil || member.Default == nil {
			t.Errorf("the tables have no default of %s", name)
			continue
		}
		if number, _ := limit.(int64); member.Default.Value != any(uint64(number)) {
			t.Errorf("%s: got %v, want %v", name, limit, member.Default.Value)
		}
	}
	if count != 6 {
		t.Errorf("there are %d limits, not 6", count)
	}
}
