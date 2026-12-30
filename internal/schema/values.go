package schema

import (
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/shamir-db/shamir-db-go/internal/msgpack"
)

// unresolved is a default that is still the name of a function; "" is the default of
// the type.
type unresolved string

// written is a default that is still the JSON text of `value=`.
type written string

// defaultVariants are the variants an enum stands for when its member is left out. They
// and defaultValues hold where the tables have no `value=`.
var defaultVariants = map[string]string{
	"DeliverMode":      "records",
	"FkAction":         "no_action",
	"OrderDirection":   "asc",
	"Pagination":       "None",
	"ReplDirection":    "pull",
	"ReplMode":         "read_only",
	"Temporal":         "latest",
	"UpdateReturnMode": "changed",
}

// defaultValues are the default functions of the codec that give a plain value.
var defaultValues = map[string]any{
	"default_query_version":           uint64(0),
	"default_repo":                    "main",
	"default_return_all":              true,
	"default_materialized":            true,
	"default_fts_mode":                "and",
	"default_max_queries":             uint64(50),
	"default_max_dependency_depth":    uint64(10),
	"default_max_execution_time_secs": uint64(30),
	"default_max_result_size":         uint64(10 << 20),
	"default_max_nesting_depth":       uint64(4),
	"default_max_iterations":          uint64(1000),
	"default_max_total_queries":       uint64(10_000),
	"default_max_total_work":          uint64(1_000_000),
	"default_max_page_size":           uint64(100_000),
	"default_max_offset":              uint64(1_000_000),
}

// readSkip reads the name of a predicate.
func (member *Member) readSkip(predicate string) error {
	owner, name := "", predicate
	if at := strings.LastIndex(predicate, "::"); at >= 0 {
		owner, name = predicate[:at], predicate[at+2:]
	}
	switch {
	case owner == "Option" && name == "is_none":
		member.skip = skipNil
	case owner == "Vec" && name == "is_empty":
		member.skip = skipEmptyList
	case owner == "TMap" && name == "is_empty":
		member.skip = skipEmptyMap
	case name == "is_false" || name == "not":
		member.skip = skipFalse
	case owner != "":
		// Of an enum, see resolveDefault.
		member.skip = skipDefault
	default:
		return fmt.Errorf("the predicate %q is not known", predicate)
	}
	return nil
}

// resolveDefault finds the value of the default, which may depend on other types.
func (member *Member) resolveDefault(types map[string]*Type) error {
	if member.Default != nil {
		if err := member.Default.resolve(member.Type, types); err != nil {
			return err
		}
	}
	// The predicate of an enum asks for its default, so there has to be one, and a unit.
	if member.skip == skipDefault && (member.Default == nil || !isUnit(member.Type, member.Default.Value)) {
		return errors.New("the predicate of the member is not known")
	}
	return nil
}

func isUnit(ref *Ref, value any) bool {
	number, ok := value.(uint64)
	if !ok || ref.Op != OpNamed {
		return false
	}
	variant := ref.Type.VariantAt(number)
	return variant != nil && variant.Shape == ShapeUnit
}

func (value *Default) resolve(ref *Ref, types map[string]*Type) error {
	var err error
	switch name := value.Value.(type) {
	case written:
		value.Value, err = readValue(ref, string(name))
	case unresolved:
		value.Value = nil
		switch name {
		case "":
			value.Value, err = defaultOf(ref)
		case "BatchLimits::default":
			value.Value, err = allDefaults(types["BatchLimits"], types)
		case "default_select":
			err = value.selectEverything(types)
		default:
			plain, known := defaultValues[string(name)]
			if !known {
				return fmt.Errorf("the default %q is not known", string(name))
			}
			value.Value = plain
		}
	}
	return err
}

// readValue reads a value of the wire that is written as JSON.
func readValue(ref *Ref, text string) (any, error) {
	if !json.Valid([]byte(text)) {
		return nil, fmt.Errorf("the default %q is no JSON", text)
	}
	reader := json.NewDecoder(strings.NewReader(text))
	reader.UseNumber()
	var data any
	if err := reader.Decode(&data); err != nil {
		return nil, err
	}
	return valueOf(ref, data)
}

func valueOf(ref *Ref, data any) (any, error) {
	switch {
	case ref.Op == OpOption && data != nil:
		return valueOf(ref.Item(), data)
	case ref.Op == OpNamed && ref.Type.Kind == KindNewtype:
		return valueOf(ref.Type.Members.list[0].Type, data)
	}
	switch data := data.(type) {
	case nil:
		if ref.Op == OpOption {
			return nil, nil
		}
	case bool:
		if ref.Op == OpBool {
			return data, nil
		}
	case string:
		if ref.Op == OpString {
			return data, nil
		}
	case json.Number:
		number, err := strconv.ParseUint(string(data), 10, 64)
		if err == nil && (ref.Op == OpUnsigned && number <= ref.Max || isUnit(ref, number)) {
			return number, nil
		}
	case []any:
		if ref.Op == OpList {
			for i, item := range data {
				value, err := valueOf(ref.Item(), item)
				if err != nil {
					return nil, err
				}
				data[i] = value
			}
			return data, nil
		}
	case map[string]any:
		if ref.Op == OpNamed && ref.Type.Kind == KindStruct {
			return membersOf(ref.Type, data)
		}
	}
	return nil, fmt.Errorf("the default %v is no value of the type", data)
}

// membersOf reads a struct, whose members have their numbers as names.
func membersOf(typ *Type, data map[string]any) (any, error) {
	members := msgpack.Map{}
	for _, member := range typ.Members.list {
		name := strconv.FormatUint(member.Number, 10)
		if item, given := data[name]; given {
			value, err := valueOf(member.Type, item)
			if err != nil {
				return nil, err
			}
			members = append(members, msgpack.Entry{Key: member.Number, Value: value})
		} else if !member.Optional {
			return nil, fmt.Errorf("the default has no member %s", member.Name)
		}
	}
	if len(members) != len(data) {
		return nil, fmt.Errorf("the default has a member that %s has not", typ.Name)
	}
	return members, nil
}

// allDefaults is a struct whose members are all left out.
func allDefaults(typ *Type, types map[string]*Type) (any, error) {
	if typ == nil {
		return nil, errors.New("the type of the default is not there")
	}
	members := msgpack.Map{}
	for _, member := range typ.Members.list {
		if err := member.resolveDefault(types); err != nil {
			return nil, err
		}
		if member.Default == nil {
			return nil, fmt.Errorf("%s.%s has no default", typ.Name, member.Name)
		}
		members = append(members, msgpack.Entry{Key: member.Number, Value: member.Default.Value})
	}
	return members, nil
}

// selectEverything is `SELECT *`: the one item `all`, not distinct.
func (value *Default) selectEverything(types map[string]*Type) error {
	find := NewFinder(&Tables{byName: types})
	value.Value = msgpack.Map{
		{Key: find.Member("Select", "items"), Value: []any{find.Variant("SelectItem", "all")}},
		{Key: find.Member("Select", "distinct"), Value: false},
	}
	return find.Err()
}

// defaultOf is the value of a bare `default` of a type.
func defaultOf(ref *Ref) (any, error) {
	switch ref.Op {
	case OpBool:
		return false, nil
	case OpUnsigned:
		return uint64(0), nil
	case OpString:
		return "", nil
	case OpOption:
		return nil, nil
	case OpList:
		return []any{}, nil
	case OpMap:
		return msgpack.Map{}, nil
	case OpNamed:
		if variant := ref.Type.Variant(defaultVariants[ref.Type.Name]); variant != nil {
			return variant.Number, nil
		}
		return nil, errors.New("the default variant of this type is not known")
	default:
		return nil, errors.New("a member of this type has no default")
	}
}

// Finder looks up types and numbers by name and remembers what it did not find, so that code
// which needs many of them asks once whether all are there.
type Finder struct {
	tables  *Tables
	missing []string
}

// NewFinder gives a finder in these tables.
func NewFinder(tables *Tables) *Finder { return &Finder{tables: tables} }

// Type finds a type; what is missing is an empty one.
func (find *Finder) Type(name string) *Type {
	if typ := find.tables.byName[name]; typ != nil {
		return typ
	}
	find.missing = append(find.missing, name)
	return &Type{Name: name}
}

// Member is the number of a member of a struct.
func (find *Finder) Member(typeName, name string) uint64 {
	if typ := find.tables.byName[typeName]; typ != nil {
		if member := typ.Members.Named(name); member != nil {
			return member.Number
		}
	}
	find.missing = append(find.missing, typeName+"."+name)
	return 0
}

// Variant is the number of a variant.
func (find *Finder) Variant(typeName, name string) uint64 {
	if typ := find.tables.byName[typeName]; typ != nil {
		if variant := typ.Variant(name); variant != nil {
			return variant.Number
		}
	}
	find.missing = append(find.missing, typeName+"::"+name)
	return 0
}

// VariantMember is the number of a member of a variant.
func (find *Finder) VariantMember(typeName, variantName, name string) uint64 {
	if typ := find.tables.byName[typeName]; typ != nil {
		if variant := typ.Variant(variantName); variant != nil {
			if member := variant.Members.Named(name); member != nil {
				return member.Number
			}
		}
	}
	find.missing = append(find.missing, typeName+"::"+variantName+"."+name)
	return 0
}

// Err names what was looked for and is not there.
func (find *Finder) Err() error {
	if len(find.missing) == 0 {
		return nil
	}
	return fmt.Errorf("schema: the tables have no %s", strings.Join(find.missing, ", "))
}
