package schema

import (
	"errors"
	"fmt"
	"strings"

	"github.com/shamir-db/shamir-db-go/internal/msgpack"
)

// unresolved is a default that is still the name of a function; "" is the default of
// the type.
type unresolved string

// defaultVariants are the variants an enum stands for when its member is left out.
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
	case defaultVariants[owner] != "":
		// The predicates of an enum ask for its default: `Pagination::is_none`.
		member.skip = skipUnit
	default:
		return fmt.Errorf("the predicate %q is not known", predicate)
	}
	return nil
}

// resolveValues finds the values that depend on other types.
func (member *Member) resolveValues(types map[string]*Type) error {
	if member.skip == skipUnit {
		number, err := defaultUnit(member.Type)
		if err != nil {
			return err
		}
		member.unit = number
	}
	if member.Default == nil {
		return nil
	}
	name, ok := member.Default.Value.(unresolved)
	if !ok {
		return nil
	}
	member.Default.Value = nil
	switch name {
	case "":
		value, err := defaultOf(member.Type)
		member.Default.Value = value
		return err
	case "BatchLimits::default":
		member.Default.Struct = types["BatchLimits"]
		return nil
	case "default_select":
		return member.Default.selectEverything(types)
	}
	value, known := defaultValues[string(name)]
	if !known {
		return fmt.Errorf("the default %q is not known", string(name))
	}
	member.Default.Value = value
	return nil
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
		return defaultUnitValue(ref)
	default:
		return nil, errors.New("a member of this type has no default")
	}
}

func defaultUnitValue(ref *Ref) (any, error) {
	number, err := defaultUnit(ref)
	if err != nil {
		return nil, err
	}
	return number, nil
}

func defaultUnit(ref *Ref) (uint64, error) {
	if ref.Op == OpNamed {
		if variant := ref.Type.Variant(defaultVariants[ref.Type.Name]); variant != nil {
			return variant.Number, nil
		}
	}
	return 0, errors.New("the default variant of this type is not known")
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
