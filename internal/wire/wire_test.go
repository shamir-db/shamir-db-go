package wire

import (
	"bytes"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/shamir-db/shamir-db-go/internal/msgpack"
	"github.com/shamir-db/shamir-db-go/internal/schema"
)

// m makes a numeric map of numbers and values in turn.
func m(pairs ...any) msgpack.Map {
	entries := make(msgpack.Map, 0, len(pairs)/2)
	for i := 0; i < len(pairs); i += 2 {
		entries = append(entries, msgpack.Entry{Key: uint64(pairs[i].(int)), Value: pairs[i+1]})
	}
	return entries
}

func list(items ...any) []any { return append([]any{}, items...) }

func u(number int) uint64 { return uint64(number) }

func pack(t testing.TB, tree any) []byte {
	t.Helper()
	body, err := msgpack.Encode(tree)
	if err != nil {
		t.Fatalf("encode %v: %v", tree, err)
	}
	return body
}

func testCodec(t testing.TB) *codec {
	t.Helper()
	c, err := load()
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// Every type is read by its table, by a rule or by a table and a check; none is left to
// a validator that accepts what it does not know.
func TestCodeFitsTheTables(t *testing.T) {
	tables := testCodec(t).tables
	if _, err := newCodec(tables, rulesByName(), checksByName()); err != nil {
		t.Fatal(err)
	}
	for name := range rulesByName() {
		rules := rulesByName()
		delete(rules, name)
		if _, err := newCodec(tables, rules, checksByName()); err == nil || !strings.Contains(err.Error(), name) {
			t.Errorf("%s has no rule: got %v", name, err)
		}
	}
	for name := range checksByName() {
		checks := checksByName()
		delete(checks, name)
		if _, err := newCodec(tables, rulesByName(), checks); err == nil || !strings.Contains(err.Error(), name) {
			t.Errorf("%s has no check: got %v", name, err)
		}
	}
	rules := rulesByName()
	rules["ReadQuery"] = readAnything
	if _, err := newCodec(tables, rules, checksByName()); err == nil {
		t.Error("a rule for a type that has a table was accepted")
	}
}

func TestTypeWithoutValidator(t *testing.T) {
	_, err := DecodeType("NoSuchType", []byte{0xc1})
	if !errors.Is(err, ErrNoValidator) {
		t.Errorf("DecodeType: got %v", err)
	}
	if err := Check("Vec<NoSuchType>", list()); !errors.Is(err, ErrNoValidator) {
		t.Errorf("Check: got %v", err)
	}
	var refusal *Refusal
	if _, err := DecodeType("DbRequest", []byte{0xc1}); err == nil || errors.Is(err, ErrNoValidator) || errors.As(err, &refusal) {
		t.Errorf("a body that is no MessagePack: got %v", err)
	}
}

// samples builds the least value of every type from the tables.
type samples struct {
	tables *schema.Tables
	byName map[string]any
}

// sampleMembers are the members whose least value would not pass the check of the type.
var sampleMembers = map[string]any{
	"InsertConflict.target":              list(list(u(1))),
	"ListIndexesReceipt.target":          u(3),
	"SubscribeGrant.subscription_grant":  true,
	"SubscribeGrant.sub":                 u(1),
	"UnsubscribeGrant.unsubscribe_grant": true,
	"SubscriptionPush.kind":              u(3),
	"TransactionInfo.status":             u(1),
}

func newSamples(t testing.TB) samples {
	s := samples{tables: testCodec(t).tables, byName: map[string]any{
		"DVal": u(7), "LiteralDVal": u(7), "WriteDVal": u(7), "RowDVal": u(7), "RowScalar": u(7),
		"InsertRow": []byte{0x80}, "RowMap": []byte{0x80},
		"CatalogueLeaf": "x", "QueryValue": "x", "QueryResultValue": u(7),
		"TableRef": "x", "FieldTarget": list(u(1)), "IdPath": list(u(1)),
		"RecordIdText": "1111111111111111", "ReplyFault": m(0, u(10)),
	}}
	for before := -1; before != len(s.byName); {
		before = len(s.byName)
		for _, typ := range s.tables.All() {
			if _, known := s.byName[typ.Name]; known || typ.Flags.Rule {
				continue
			}
			if value, ok := s.least(typ); ok {
				s.byName[typ.Name] = value
			}
		}
	}
	return s
}

// least fails while a type inside has no sample yet.
func (s samples) least(typ *schema.Type) (any, bool) {
	switch typ.Kind {
	case schema.KindStruct:
		return s.members(typ.Name, typ.Members, false)
	case schema.KindNewtype:
		return s.value(typ.Members.All()[0].Type)
	case schema.KindEnvelope:
		items := list(typ.Role)
		for _, ref := range typ.Items {
			item, ok := s.value(ref)
			if !ok {
				return nil, false
			}
			items = append(items, item)
		}
		return items, true
	}
	for _, variant := range typ.Variants() {
		if value, ok := s.variant(typ, variant); ok {
			return value, true
		}
	}
	return nil, false
}

func (s samples) members(owner string, members schema.Members, all bool) (msgpack.Map, bool) {
	entries := msgpack.Map{}
	for _, member := range members.All() {
		value, given := sampleMembers[owner+"."+member.Name]
		if !given {
			if member.Optional && !all {
				continue
			}
			ref := member.Type
			if all && ref.Op == schema.OpOption {
				ref = ref.Item()
			}
			var ok bool
			if value, ok = s.value(ref); !ok {
				return nil, false
			}
		}
		entries = append(entries, msgpack.Entry{Key: member.Number, Value: value})
	}
	return entries, true
}

func (s samples) variant(typ *schema.Type, variant *schema.Variant) (any, bool) {
	if typ.Form.Pair || typ.Form.Inline {
		entries, ok := s.members(variant.Name, variant.Members, false)
		return append(m(0, variant.Number), entries...), ok
	}
	var payload any
	ok := true
	switch variant.Shape {
	case schema.ShapeUnit:
		return variant.Number, true
	case schema.ShapeNewtype:
		payload, ok = s.value(variant.Members.All()[0].Type)
	case schema.ShapeStruct:
		payload, ok = s.members(variant.Name, variant.Members, false)
	}
	return msgpack.Map{{Key: variant.Number, Value: payload}}, ok
}

func (s samples) value(ref *schema.Ref) (any, bool) {
	switch ref.Op {
	case schema.OpBool:
		return false, true
	case schema.OpUnsigned:
		return u(1), true
	case schema.OpSigned:
		return int64(-1), true
	case schema.OpFloat32:
		return float32(0.5), true
	case schema.OpFloat64:
		return 0.5, true
	case schema.OpString, schema.OpNonZeroText:
		return "1", true
	case schema.OpBytes, schema.OpByteSeq:
		return []byte{1}, true
	case schema.OpFixedBytes:
		return make([]byte, ref.Len), true
	case schema.OpOption:
		return nil, true
	case schema.OpList:
		return list(), true
	case schema.OpMap:
		return msgpack.Map{}, true
	case schema.OpNamed:
		value, ok := s.byName[ref.Type.Name]
		return value, ok
	}
	items := list()
	for i := range max(ref.Len, len(ref.Args)) {
		item, ok := any(u(1)), true
		switch ref.Op {
		case schema.OpFixed:
			item, ok = s.value(ref.Args[0])
		case schema.OpTuple:
			item, ok = s.value(ref.Args[i])
		}
		if !ok {
			return nil, false
		}
		items = append(items, item)
	}
	return items, true
}

// read reads a copy of the tree the way a tolerant reply is read.
func read(t testing.TB, typ *schema.Type, tree any) (any, error) {
	t.Helper()
	copied, err := msgpack.Decode(pack(t, tree))
	if err != nil {
		t.Fatal(err)
	}
	return walker{codec: testCodec(t), owned: true, tolerant: true}.named(typ, copied, 1)
}

func TestEveryType(t *testing.T) {
	s := newSamples(t)
	for _, typ := range s.tables.All() {
		sample, ok := s.byName[typ.Name]
		if typ.Name == "InsertedRecord" {
			if ok || Check(typ.Name, u(1)) == nil {
				t.Error("a local form of a row was accepted")
			}
			continue
		}
		if !ok {
			t.Errorf("%s has no sample", typ.Name)
			continue
		}
		t.Run(typ.Name, func(t *testing.T) {
			accept(t, typ.Name, sample)
			if typ.Name != "QueryResultValue" {
				reject(t, typ.Name, msgpack.Ext{Type: 7}, "")
			}
			switch {
			case typ.Flags.Rule:
			case typ.Kind == schema.KindStruct:
				testStruct(t, s, typ, sample.(msgpack.Map))
			case typ.Kind == schema.KindEnum:
				testEnum(t, s, typ)
			}
		})
	}
}

// accept checks that a tree is exact, and that reading its bytes gives it again.
func accept(t *testing.T, typeName string, tree any) {
	t.Helper()
	acceptAs(t, typeName, tree, tree)
}

// acceptAs is accept for a tree that is read into another form.
func acceptAs(t *testing.T, typeName string, tree, want any) {
	t.Helper()
	if err := Check(typeName, tree); err != nil {
		t.Errorf("%v: %v", tree, err)
		return
	}
	body := pack(t, tree)
	decoded, err := DecodeType(typeName, body)
	if err != nil {
		t.Errorf("%s %x: %v", typeName, body, err)
	} else if again := pack(t, decoded); !bytes.Equal(again, pack(t, want)) {
		t.Errorf("%s: %x became %x", typeName, body, again)
	}
}

func reject(t *testing.T, typeName string, tree any, words string) {
	t.Helper()
	err := Check(typeName, tree)
	var refusal *Refusal
	if !errors.As(err, &refusal) || !strings.Contains(err.Error(), words) {
		t.Errorf("%s %v: got %v, want a refusal with %q", typeName, tree, err, words)
	}
}

func testStruct(t *testing.T, s samples, typ *schema.Type, sample msgpack.Map) {
	for i, entry := range sample {
		number := entry.Key.(uint64)
		reject(t, typ.Name, append(append(msgpack.Map{}, sample...), entry), "given twice")
		if !typ.Members.At(number).Optional {
			reject(t, typ.Name, append(append(msgpack.Map{}, sample[:i]...), sample[i+1:]...), "is missing")
		}
	}
	extended := append(append(msgpack.Map{}, sample...), msgpack.Entry{Key: u(900), Value: "later"})
	reject(t, typ.Name, extended, "unknown member 900")
	decoded, err := read(t, typ, extended)
	switch {
	case typ.Flags.Strict && err == nil:
		t.Error("an unknown member of a strict type was tolerated")
	case !typ.Flags.Strict && err != nil:
		t.Errorf("an unknown member was not tolerated: %v", err)
	case err == nil && !bytes.Equal(pack(t, decoded), pack(t, sample)):
		t.Errorf("%v became %v", extended, decoded)
	}
	twice := append(append(msgpack.Map{}, extended...), msgpack.Entry{Key: u(900), Value: nil})
	if _, err := read(t, typ, twice); err == nil {
		t.Error("an unknown member was accepted twice")
	}
	for number := range u(64) {
		member := typ.Members.At(number)
		if member == nil || !member.Retired && !member.NonNil {
			continue
		}
		changed := msgpack.Map{{Key: number, Value: nil}}
		for _, entry := range sample {
			if entry.Key != any(number) {
				changed = append(changed, entry)
			}
		}
		reject(t, typ.Name, changed, member.Name)
		if _, err := read(t, typ, changed); err == nil {
			t.Errorf("member %d was accepted in a reply", number)
		}
	}
	if !typ.Flags.Check {
		if full, ok := s.members(typ.Name, typ.Members, true); ok {
			accept(t, typ.Name, full)
		} else {
			t.Error("a member has no sample")
		}
	}
}

func testEnum(t *testing.T, s samples, typ *schema.Type) {
	reject(t, typ.Name, u(999), "")
	reject(t, typ.Name, m(999, nil), "")
	reject(t, typ.Name, msgpack.Map{}, "")
	for _, variant := range typ.Variants() {
		sample, ok := s.variant(typ, variant)
		if !ok {
			t.Errorf("%s has no sample", variant.Name)
			continue
		}
		accept(t, typ.Name, sample)
		if typ.Form.Pair || typ.Form.Inline {
			testKind(t, typ, sample.(msgpack.Map))
			continue
		}
		if variant.Shape != schema.ShapeUnit {
			reject(t, typ.Name, variant.Number, variant.Name)
			reject(t, typ.Name, msgpack.Map{{Key: variant.Number, Value: msgpack.Ext{Type: 7}}}, "")
			continue
		}
		long := msgpack.Map{{Key: variant.Number, Value: nil}}
		reject(t, typ.Name, msgpack.Map{{Key: variant.Number, Value: u(1)}}, variant.Name)
		if typ.Flags.Bare {
			reject(t, typ.Name, long, variant.Name)
			continue
		}
		if typ.Name == "DbResponse" {
			// A reply is read into its short form.
			acceptAs(t, typ.Name, long, variant.Number)
		} else {
			accept(t, typ.Name, long)
		}
		if short, err := read(t, typ, long); err != nil || short != any(variant.Number) {
			t.Errorf("a reply with %v became %v, %v", long, short, err)
		}
	}
}

// testKind: the kind is member 0, and stands before the members it decides about.
func testKind(t *testing.T, typ *schema.Type, sample msgpack.Map) {
	extended := append(append(msgpack.Map{}, sample...), msgpack.Entry{Key: u(900), Value: "later"})
	reject(t, typ.Name, extended, "unknown member 900")
	if decoded, err := read(t, typ, extended); err != nil || !bytes.Equal(pack(t, decoded), pack(t, sample)) {
		t.Errorf("%v became %v, %v", extended, decoded, err)
	}
	reject(t, typ.Name, sample[1:], "")
	reject(t, typ.Name, append(append(msgpack.Map{}, sample...), sample[0]), "given twice")
	if len(sample) > 1 {
		reject(t, typ.Name, append(append(msgpack.Map{}, sample[1:]...), sample[0]), "the kind stands before")
	} else {
		reject(t, typ.Name, append(append(msgpack.Map{}, sample...), msgpack.Entry{Key: u(1), Value: "x"}), "another kind")
	}
	reject(t, typ.Name, append(m(0, "x"), sample[1:]...), "the number of a kind")
}

// deepReply is a reply with an addition at every level, ending in a typed receipt.
func deepReply(additions bool) any {
	add := func(entries msgpack.Map) msgpack.Map {
		if additions {
			entries = append(entries, msgpack.Entry{Key: u(77), Value: list("later")})
		}
		return entries
	}
	scope := add(m(0, "db"))
	receipt := m(12, add(m(0, list(add(m(0, "publication", 1, list(scope)))))))
	repo := m(15, add(m(0, u(1), 1, add(m(0, "repo", 1, true, 2, add(m()))))))
	row := m(24, add(m(0, "value")))
	result := add(m(1, list(receipt, repo, row), 2, add(m(1, u(3), 2, u(1), 3, u(9)))))
	transaction := add(m(0, u(5), 1, u(0), 7, true, 8, m(1, add(m(0, u(6), 1, u(7), 2, u(0))))))
	return m(3, add(m(0, add(m(0, u(1), 1, m(0, result), 2, list(list(u(0))), 4, u(12), 5, transaction)))))
}

func TestRepliesTolerateAdditionsAtEveryDepth(t *testing.T) {
	exact := pack(t, deepReply(false))
	if decoded, err := DecodeResponse(exact); err != nil || !bytes.Equal(pack(t, decoded), exact) {
		t.Fatalf("the reply without additions: %v, %v", decoded, err)
	}
	decoded, err := DecodeResponse(pack(t, deepReply(true)))
	if err != nil {
		t.Fatal(err)
	}
	if got := pack(t, decoded); !bytes.Equal(got, exact) {
		t.Errorf("the additions were not dropped: %x, want %x", got, exact)
	}
}

// A receipt and a row are tolerant wherever they stand, a fault inside of a reply never.
func TestToleranceOfOneType(t *testing.T) {
	later := func(entries msgpack.Map) msgpack.Map {
		return append(append(msgpack.Map{}, entries...), msgpack.Entry{Key: u(77), Value: "later"})
	}
	fault := m(0, u(33))
	aborted := func(fault any) any { return m(17, m(0, m(0, u(1), 1, u(1), 2, fault, 7, true))) }
	timeout := m(0, fault, 1, u(1), 2, u(1), 3, u(1))
	for _, test := range []struct {
		name, typeName  string
		exact, extended any
		tolerant        bool
	}{
		{"row", "QueryRecord", m(24, m(0, "value")), m(24, later(m(0, "value"))), true},
		{"receipt", "TypedReplyDto", m(12, m(0, list())), m(12, later(m(0, list()))), true},
		{"result that is no reply", "QueryResult", m(1, list()), later(m(1, list())), false},
		{"fault inside of a reply", "DbResponse", aborted(fault), aborted(later(fault)), false},
		{"visibility timeout", "DbResponse", m(2, timeout), m(2, later(timeout)), false},
	} {
		exact := pack(t, test.exact)
		for _, tree := range []any{test.exact, test.extended} {
			decoded, err := DecodeType(test.typeName, pack(t, tree))
			refused := !test.tolerant && !bytes.Equal(pack(t, tree), exact)
			switch {
			case refused && err == nil:
				t.Errorf("%s: an unknown member was accepted", test.name)
			case !refused && err != nil:
				t.Errorf("%s: %v", test.name, err)
			case err == nil && !bytes.Equal(pack(t, decoded), exact):
				t.Errorf("%s: became %v", test.name, decoded)
			}
		}
	}
}

func TestTreesOfTheCallerAreNotChanged(t *testing.T) {
	read := m(0, "t", 1, m(0, list(u(0))))
	batch := m(0, u(1), 7, m(0, m(0, m(0, read))), 8, true)
	tree := m(2, m(1, "db", 2, batch))
	before := fmt.Sprint(tree)
	body, err := EncodeRequest(tree)
	if err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(tree) != before {
		t.Errorf("the tree became %v", tree)
	}
	if decoded, err := DecodeRequest(body); err != nil || !bytes.Equal(pack(t, decoded), body) {
		t.Errorf("%x was read as %v, %v", body, decoded, err)
	}
	if _, err := EncodeRequest(m(2, m(1, "db"))); err == nil {
		t.Error("a request without its batch was written")
	}
	if _, err := EncodeBatchRequest(batch); err != nil {
		t.Error(err)
	}
	if _, err := EncodeBatchRequest(append(batch, m(77, nil)...)); err == nil {
		t.Error("a batch with an unknown member was written")
	}
}

// The type of a result depends on its operation, so whoever knows it reads it again. An
// event of a replication is as tolerant as a reply.
func TestTreesInsideOfAReply(t *testing.T) {
	result := m(1, list(m(24, m(0, "value", 77, "later"))), 77, "later")
	reply := m(3, m(0, m(0, u(1), 1, m(0, m(1, list(), 4, m(0, result))), 2, list(), 4, u(1))))
	decoded, err := DecodeResponse(pack(t, reply))
	if err != nil {
		t.Fatal(err)
	}
	value := memberOf(memberOf(memberOf(memberOf(memberOf(decoded, 3), 0), 1), 0), 4)
	read, err := ReadTree("TMap<OpSlot,QueryResult>", value)
	if want := m(0, m(1, list(m(24, m(0, "value"))))); err != nil || !bytes.Equal(pack(t, read), pack(t, want)) {
		t.Errorf("got %v, %v, want %v", read, err, want)
	}
	for _, wrong := range []any{m(0, m(77, nil)), m(0, m(1, list(), 1, list())), m(0, m(1, list()), 0, m(1, list())), u(1)} {
		if read, err := ReadTree("TMap<OpSlot,QueryResult>", wrong); err == nil {
			t.Errorf("%v was read as %v", wrong, read)
		}
	}
	change := m(0, "t", 1, []byte{1}, 2, u(0), 3, nil)
	event := func(change any, rest ...any) any {
		return append(m(0, "main", 1, u(1), 2, u(1), 3, u(0), 4, u(1), 5, list(change), 6, list()), m(rest...)...)
	}
	exact := pack(t, list(event(change)))
	later := pack(t, list(event(append(change, m(9, "later")...), 8, "later")))
	for _, body := range [][]byte{exact, later} {
		if events, err := DecodeType("Vec<ReplicatedEvent>", body); err != nil || !bytes.Equal(pack(t, events), exact) {
			t.Errorf("%x was read as %v, %v", body, events, err)
		}
	}
}

// The server counts the values of a request, so one that it would refuse is not sent.
func TestRequestWithTooManyValues(t *testing.T) {
	request := func(dimensions int) any {
		where := m(25, m(0, list(u(1)), 1, many(dimensions, float32(0)), 2, u(1)))
		return m(2, m(0, u(5), 1, "db", 2, m(0, u(1), 7, m(0, m(0, m(0, m(0, "t", 2, where)))))))
	}
	if _, err := EncodeRequest(request(1000)); err != nil {
		t.Error(err)
	}
	if _, err := EncodeRequest(request(msgpack.MaxRequestValues)); err == nil || !strings.Contains(err.Error(), "more than 2097152 values") {
		t.Errorf("got %v", err)
	}
}

func TestPathOfARefusal(t *testing.T) {
	item := m(1, m(0, list(u(1), u(0)), 1, u(0)))
	read := m(0, "t", 1, m(0, list(item)))
	tree := m(2, m(1, "db", 2, m(0, u(1), 7, m(4, m(0, m(0, read))))))
	err := Check("DbRequest", tree)
	const want = "DbRequest.execute.batch.queries.4.op.from.select.items[0].field.path[1]"
	var refusal *Refusal
	if !errors.As(err, &refusal) || refusal.Path != want {
		t.Errorf("got %v, want the path %s", err, want)
	}
}

// A tree that contains itself ends in a refusal, whatever type reads it.
func TestDepthIsBounded(t *testing.T) {
	array := make([]any, 1)
	array[0] = array
	not := make(msgpack.Map, 1)
	not[0] = msgpack.Entry{Key: testCodec(t).tables.Type("Filter").Variant("not").Number, Value: m(0, not)}
	for typeName, tree := range map[string]any{
		"QueryValue": array, "QueryResultValue": array, "CatalogueLeaf": array, "DVal": array, "Filter": not,
	} {
		var refusal *Refusal
		if err := Check(typeName, tree); !errors.As(err, &refusal) || !refusal.Limit {
			t.Errorf("%s: a tree without an end: got %v", typeName, err)
		}
	}
}
