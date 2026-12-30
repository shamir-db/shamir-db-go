package wire

import (
	"fmt"
	"math"
	"strconv"

	"github.com/shamir-db/shamir-db-go/internal/msgpack"
	"github.com/shamir-db/shamir-db-go/internal/schema"
)

const (
	// maxDepth is how deep arrays and maps may be nested, those of an extension included.
	maxDepth = msgpack.MaxDepth
	// maxNesting is how deep the server follows filters, values and expressions.
	maxNesting = 64
	// maxOperationDepth is how many operations may stand inside of each other.
	maxOperationDepth = 10
	// maxEntries is how many operations, bindings, results or scopes a body has.
	maxEntries = 1000
)

// walker reads a value by the tables.
type walker struct {
	*codec
	// owned: the tree was decoded here, so its arrays and maps are changed in place.
	owned bool
	// tolerant: an unknown member is dropped. Only an owned tree is read so.
	tolerant bool
	// passed, if there is one, hears of each dropped member; owner is the type around it.
	passed *Reader
	owner  string
	// nesting counts the filters, values and expressions around, operations the
	// operations.
	nesting, operations int
}

// value reads one value and gives its canonical form. depth is that of the value: 1 for
// the root, one more inside of each array or map.
func (w walker) value(ref *schema.Ref, value any, depth int) (any, error) {
	switch ref.Op {
	case schema.OpOption:
		if value == nil {
			return nil, nil
		}
		return w.value(ref.Item(), value, depth)
	case schema.OpNamed:
		return w.named(ref.Type, value, depth)
	case schema.OpList, schema.OpFixed, schema.OpTuple:
		return w.items(ref, value, depth)
	case schema.OpMap:
		return w.mapping(ref, value, depth)
	default:
		if !isScalar(ref, value) {
			return nil, refuse("expected %s, found %s", describe(ref), kindOf(value))
		}
		return value, nil
	}
}

func (w walker) named(typ *schema.Type, value any, depth int) (any, error) {
	if depth > maxDepth+1 {
		return nil, beyond("nested deeper than %d levels", maxDepth)
	}
	switch typ {
	case w.num.filter, w.num.operand, w.num.selectExpr:
		if w.nesting >= maxNesting {
			return nil, beyond("nested deeper than %d levels", maxNesting)
		}
		w.nesting++
	case w.num.operation:
		if w.operations >= maxOperationDepth {
			return nil, beyond("operations are nested deeper than %d levels", maxOperationDepth)
		}
		w.operations++
		w.nesting = 0
	}
	if typ.Flags.Rule {
		return w.rules[typ.Index](w, value, depth)
	}
	if typ.Flags.Lenient {
		w.tolerant = w.owned
	}
	w.owner = typ.Name
	var err error
	switch typ.Kind {
	case schema.KindStruct:
		value, err = w.members(typ.Members, typ.Flags.Strict, value, depth)
	case schema.KindNewtype:
		value, err = w.value(typ.Members.All()[0].Type, value, depth)
	case schema.KindEnum:
		value, err = w.variant(typ, value, depth)
	case schema.KindEnvelope:
		value, err = w.envelope(typ, value, depth)
	default:
		return nil, fmt.Errorf("%w: %q", ErrNoValidator, typ.Name)
	}
	if err == nil && typ.Flags.Check {
		err = w.checks[typ.Index](&w.num, value)
	}
	if err != nil {
		return nil, err
	}
	return value, nil
}

// members reads the numeric map of a struct.
func (w walker) members(members schema.Members, strict bool, value any, depth int) (any, error) {
	entries, ok := value.(msgpack.Map)
	if !ok {
		return nil, refuse("expected a map of numbers, found %s", kindOf(value))
	}
	entries, err := w.entries(members, nil, strict, entries, depth)
	if err != nil {
		return nil, err
	}
	return entries, nil
}

// entries reads the members of one map. kinds is the enum whose kind is member 0 of the
// same map, or nil.
func (w walker) entries(members schema.Members, kinds *schema.Type, strict bool, entries msgpack.Map, depth int) (msgpack.Map, error) {
	var seen numberSet
	kept := 0
	for i := range entries {
		number, ok := entries[i].Key.(uint64)
		if !ok {
			return nil, refuse("the number of a member is unsigned, not %s", kindOf(entries[i].Key))
		}
		if !seen.add(number) {
			return nil, refuse("member %d is given twice", number)
		}
		value := entries[i].Value
		member := members.At(number)
		switch {
		case kinds != nil && number == 0:
			// The kind, which has chosen the members.
		case member == nil:
			if kinds != nil && hasMember(kinds, number) {
				return nil, refuse("member %d belongs to another kind", number)
			}
			if !w.tolerant || strict {
				return nil, refuse("unknown member %d", number)
			}
			w.passed.over(w.owner, number)
			continue
		case member.Retired:
			return nil, inMember(refuse("member %d is retired", number), member.Name)
		case value == nil && member.NonNil:
			return nil, inMember(refuse("is left out when it has no value, not nil"), member.Name)
		default:
			read, err := w.value(member.Type, value, depth+1)
			if err != nil {
				return nil, inMember(err, member.Name)
			}
			value = read
		}
		if w.owned {
			entries[kept] = msgpack.Entry{Key: number, Value: value}
		}
		kept++
	}
	for _, member := range members.All() {
		if !member.Optional && !seen.has(member.Number) {
			return nil, refuse("member %d (%s) is missing", member.Number, member.Name)
		}
	}
	return entries[:kept], nil
}

// variant reads a value of an enum: the number of the variant, or a map of the number
// and the payload.
func (w walker) variant(typ *schema.Type, value any, depth int) (any, error) {
	if typ.Form.Pair || typ.Form.Inline {
		return w.kinded(typ, value, depth)
	}
	number, bare := value.(uint64)
	entries, isMap := value.(msgpack.Map)
	if isMap && len(entries) == 1 {
		number, isMap = entries[0].Key.(uint64)
	} else {
		isMap = false
	}
	if !bare && !isMap {
		return nil, refuse("expected the number of a variant or a map of one variant, found %s", kindOf(value))
	}
	variant := typ.VariantAt(number)
	if variant == nil {
		return nil, refuse("unknown variant %d", number)
	}
	if bare {
		if variant.Shape != schema.ShapeUnit {
			return nil, inMember(refuse("the variant needs its members"), variant.Name)
		}
		return value, nil
	}
	payload, err := w.payload(typ, variant, entries[0].Value, depth+1)
	if err != nil {
		return nil, inMember(err, variant.Name)
	}
	if variant.Shape == schema.ShapeUnit && w.tolerant {
		return number, nil
	}
	if w.owned {
		entries[0].Value = payload
	}
	return value, nil
}

func (w walker) payload(typ *schema.Type, variant *schema.Variant, value any, depth int) (any, error) {
	switch variant.Shape {
	case schema.ShapeUnit:
		if typ.Flags.Bare || value != nil {
			return nil, refuse("a variant without members is only its number")
		}
		return nil, nil
	case schema.ShapeNewtype:
		return w.value(variant.Members.All()[0].Type, value, depth)
	default:
		return w.members(variant.Members, variant.Flags.Strict, value, depth)
	}
}

// kinded reads an enum whose variant is member 0 of the map that has its members. The
// kind stands before every member that it decides about.
func (w walker) kinded(typ *schema.Type, value any, depth int) (any, error) {
	entries, ok := value.(msgpack.Map)
	if !ok {
		return nil, refuse("expected a map of numbers, found %s", kindOf(value))
	}
	for _, entry := range entries {
		number, ok := entry.Key.(uint64)
		if !ok {
			return nil, refuse("the number of a member is unsigned, not %s", kindOf(entry.Key))
		}
		if number != 0 {
			if hasMember(typ, number) {
				return nil, refuse("the kind stands before member %d", number)
			}
			continue
		}
		kind, ok := entry.Value.(uint64)
		if !ok {
			return nil, refuse("expected the number of a kind, found %s", kindOf(entry.Value))
		}
		variant := typ.VariantAt(kind)
		if variant == nil {
			return nil, refuse("unknown kind %d", kind)
		}
		entries, err := w.entries(variant.Members, typ, false, entries, depth)
		if err != nil {
			return nil, err
		}
		return entries, nil
	}
	return nil, refuse("member 0 (kind) is missing")
}

func hasMember(typ *schema.Type, number uint64) bool {
	for _, variant := range typ.Variants() {
		if variant.Members.At(number) != nil {
			return true
		}
	}
	return false
}

// envelope reads an array that begins with its role.
func (w walker) envelope(typ *schema.Type, value any, depth int) (any, error) {
	items, ok := value.([]any)
	if !ok || len(items) != len(typ.Items)+1 {
		return nil, refuse("expected an array of %d, found %s", len(typ.Items)+1, kindOf(value))
	}
	if role, ok := items[0].(uint64); !ok || role != typ.Role {
		return nil, inItem(refuse("the role is not %d", typ.Role), 0)
	}
	for i, ref := range typ.Items {
		if err := w.item(ref, items, i+1, depth); err != nil {
			return nil, err
		}
	}
	return value, nil
}

func (w walker) items(ref *schema.Ref, value any, depth int) (any, error) {
	items, ok := value.([]any)
	length := len(items)
	switch ref.Op {
	case schema.OpFixed:
		length = ref.Len
	case schema.OpTuple:
		length = len(ref.Args)
	}
	if !ok || len(items) != length {
		return nil, refuse("expected %s, found %s", describe(ref), kindOf(value))
	}
	for i := range items {
		item := ref.Args[0]
		if ref.Op == schema.OpTuple {
			item = ref.Args[i]
		}
		if err := w.item(item, items, i, depth); err != nil {
			return nil, err
		}
	}
	return value, nil
}

func (w walker) item(ref *schema.Ref, items []any, i, depth int) error {
	read, err := w.value(ref, items[i], depth+1)
	if err != nil {
		return inItem(err, i)
	}
	if w.owned {
		items[i] = read
	}
	return nil
}

// mapping reads a map of slots.
func (w walker) mapping(ref *schema.Ref, value any, depth int) (any, error) {
	entries, ok := value.(msgpack.Map)
	if !ok {
		return nil, refuse("expected a map, found %s", kindOf(value))
	}
	var seen numberSet
	for i := range entries {
		key, err := w.value(ref.Args[0], entries[i].Key, depth+1)
		if err != nil {
			return nil, err
		}
		number, ok := key.(uint64)
		if !ok {
			return nil, refuse("a key is a number, not %s", kindOf(key))
		}
		if !seen.add(number) {
			return nil, refuse("key %d is given twice", number)
		}
		read, err := w.value(ref.Args[1], entries[i].Value, depth+1)
		if err != nil {
			return nil, inMember(err, strconv.FormatUint(number, 10))
		}
		if w.owned {
			entries[i].Value = read
		}
	}
	return value, nil
}

func isScalar(ref *schema.Ref, value any) bool {
	ok := false
	switch ref.Op {
	case schema.OpBool:
		_, ok = value.(bool)
	case schema.OpUnsigned:
		var number uint64
		number, ok = value.(uint64)
		ok = ok && number <= ref.Max
	case schema.OpSigned:
		ok = isInt64(value)
	case schema.OpFloat32:
		_, ok = value.(float32)
	case schema.OpFloat64:
		_, ok = value.(float64)
	case schema.OpString:
		_, ok = value.(string)
	case schema.OpBytes:
		_, ok = value.([]byte)
	case schema.OpFixedBytes:
		var data []byte
		data, ok = value.([]byte)
		ok = ok && len(data) == ref.Len
	case schema.OpByteArray:
		items, isArray := value.([]any)
		ok = isArray && len(items) == ref.Len && areBytes(items)
	case schema.OpByteSeq:
		items, isArray := value.([]any)
		_, ok = value.([]byte)
		ok = ok || isArray && areBytes(items)
	case schema.OpNonZeroText:
		ok = isNonZero(value)
	}
	return ok
}

func isInt64(value any) bool {
	switch number := value.(type) {
	case int64:
		return number < 0
	case uint64:
		return number <= math.MaxInt64
	}
	return false
}

func areBytes(items []any) bool {
	for _, item := range items {
		if number, ok := item.(uint64); !ok || number > math.MaxUint8 {
			return false
		}
	}
	return true
}

func isNonZero(value any) bool {
	switch number := value.(type) {
	case uint64:
		return number > 0
	case string:
		_, err := strconv.ParseUint(number, 10, 64)
		return err == nil && number[0] != '0'
	}
	return false
}

func describe(ref *schema.Ref) string {
	switch ref.Op {
	case schema.OpBool:
		return "a boolean"
	case schema.OpUnsigned:
		return fmt.Sprintf("an unsigned integer up to %d", ref.Max)
	case schema.OpSigned:
		return "a signed 64-bit integer"
	case schema.OpFloat32:
		return "a float32"
	case schema.OpFloat64:
		return "a float64"
	case schema.OpString:
		return "a text"
	case schema.OpBytes:
		return "bytes"
	case schema.OpFixedBytes:
		return fmt.Sprintf("%d bytes", ref.Len)
	case schema.OpByteArray:
		return fmt.Sprintf("an array of %d bytes", ref.Len)
	case schema.OpByteSeq:
		return "bytes or an array of bytes"
	case schema.OpNonZeroText:
		return "an integer that is not zero, as its decimal text"
	case schema.OpFixed:
		return fmt.Sprintf("an array of %d", ref.Len)
	case schema.OpTuple:
		return fmt.Sprintf("an array of %d", len(ref.Args))
	default:
		return "an array"
	}
}

// kindOf names a value of the wire in a refusal, and never shows it.
func kindOf(value any) string {
	switch value := value.(type) {
	case nil:
		return "nil"
	case bool:
		return "a boolean"
	case uint64:
		return "an unsigned integer"
	case int64:
		return "a negative integer"
	case float32:
		return "a float32"
	case float64:
		return "a float64"
	case string:
		return "a text"
	case []byte:
		return fmt.Sprintf("%d bytes", len(value))
	case []any:
		return fmt.Sprintf("an array of %d", len(value))
	case msgpack.Map:
		return fmt.Sprintf("a map of %d", len(value))
	case msgpack.Ext:
		return fmt.Sprintf("an extension %d", value.Type)
	default:
		return fmt.Sprintf("%T", value)
	}
}

// numberSet remembers the numbers of one map; small ones need no memory.
type numberSet struct {
	small uint64
	large map[uint64]struct{}
}

// add reports whether the number is new.
func (set *numberSet) add(number uint64) bool {
	if set.has(number) {
		return false
	}
	if number < 64 {
		set.small |= 1 << number
		return true
	}
	if set.large == nil {
		set.large = map[uint64]struct{}{}
	}
	set.large[number] = struct{}{}
	return true
}

func (set *numberSet) has(number uint64) bool {
	if number < 64 {
		return set.small&(1<<number) != 0
	}
	_, ok := set.large[number]
	return ok
}
