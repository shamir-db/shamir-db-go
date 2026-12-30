package main

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// source is the dictionary. What the tables do not need is named by `unused`, so that a
// member which the dictionary gets later stops the generator.
type source struct {
	unused
	Types map[string]sourceType `json:"types"`
}

// unused are the members that say nothing about the bytes.
type unused struct {
	SchemaVersion     ignored `json:"schema_version"`
	Numbering         ignored `json:"numbering"`
	Roots             ignored `json:"roots"`
	Removed           ignored `json:"removed"`
	Crate             ignored `json:"crate"`
	Path              ignored `json:"path"`
	Verdict           ignored `json:"verdict"`
	Reason            ignored `json:"reason"`
	UnreachableReason ignored `json:"unreachable_reason"`
	Requires          ignored `json:"requires"`
	DecodeHelpers     ignored `json:"decode_helpers"`
	Ops               ignored `json:"ops"`
	Note              ignored `json:"note"`
}

type ignored struct{}

func (ignored) UnmarshalJSON([]byte) error { return nil }

type sourceType struct {
	unused
	Kind      string          `json:"kind"`
	Impl      string          `json:"impl"`
	Serde     []sourceFact    `json:"serde"`
	Reserved  []uint64        `json:"reserved"`
	WireShape *wireShape      `json:"wire_shape"`
	Fields    []sourceField   `json:"fields"`
	Variants  []sourceVariant `json:"variants"`
}

type sourceVariant struct {
	unused
	ID     *uint64       `json:"id"`
	Name   string        `json:"name"`
	Wire   string        `json:"wire"`
	Shape  string        `json:"shape"`
	Serde  []sourceFact  `json:"serde"`
	Fields []sourceField `json:"fields"`
}

type sourceField struct {
	unused
	ID           *uint64         `json:"id"`
	NumericID    *uint64         `json:"numeric_id"`
	Name         string          `json:"name"`
	Wire         string          `json:"wire"`
	Type         string          `json:"type"`
	Serde        []sourceFact    `json:"serde"`
	DefaultValue json.RawMessage `json:"default_value"`
	WireShape    *wireShape      `json:"wire_shape"`
}

type sourceFact struct {
	Name  string  `json:"name"`
	Value *string `json:"value"`
}

// typeSet is every type of the tables while they are made.
type typeSet struct {
	byName map[string]*typeLine
	// handWritten are the types whose codec is not derived: each has to be
	// named by a correction.
	handWritten []string
	// reserved are the numbers a type has given up: `retire` or `spare` decides
	// about those of a struct.
	reserved map[string][]uint64
	// shapes are what a `wire_shape` says and the tables do not say by themselves, by the
	// type or the member that has it: `Row`, `Row 3`, `Mode::off 0`.
	shapes map[string]*wireShape
	// onlyIn are the variants that an enum has only at some places, places the names of
	// the members there: `Mode::off 0` is `Mode::Off.why`.
	onlyIn map[string]map[string][]string
	places map[string]string
	// numbers are those of `Row.note` and `Mode::Off`, by their Rust names.
	numbers map[string]uint64
	// described: the dictionary has `wire_shape`s, and then the name of an adapter says
	// nothing about the bytes. In an older one it is all there is.
	described bool
}

// typeLine is one type, as a line of the tables with the lines of its variants.
type typeLine struct {
	kind, name string
	form       string
	flags      map[string]bool
	members    []memberText
	variants   []variantLine
	// role and items belong to an envelope.
	role  string
	items []string
}

type variantLine struct {
	number  uint64
	name    string
	shape   string
	flags   map[string]bool
	members []memberText
}

type memberText struct {
	number           uint64
	name, typ, facts string
}

// adapters are the serde adapters that are known in a dictionary without `wire_shape`s:
// "" writes what the type says, "A>B" writes the type A of the member as B.
var adapters = map[string]string{
	"serde_bytes":                              "",
	"optional_bin":                             "",
	"bytes_as_bin":                             "",
	"opt_bytes_as_bin":                         "",
	"reply_predecessor":                        "",
	"crate::wire::scalars::checksum32":         "",
	"crate::wire::scalars::checksum32::option": "",
	"record_id_wire":                           "RecordId>Bin<16>",
	"pagination_key":                           "DVal>LiteralDVal",
	"nonzero_u64_wire":                         "NonZeroU64>NonZeroText",
	"id_as_base58_string":                      "RecordId>RecordIdText",
	"opt_record_id_base58":                     "RecordId>RecordIdText",
	"crate::wire::record_id_string":            "RecordId>RecordIdText",
	"crate::wire::record_id_string::option":    "RecordId>RecordIdText",
}

const tombstone = "tombstone"

var (
	modulePath = regexp.MustCompile(`[A-Za-z_0-9]+::`)
	// The dictionary calls the target of an address by the name of a path.
	fieldPath = regexp.MustCompile(`\bFieldPath\b`)
)

func readDictionary(data []byte) (*typeSet, error) {
	var dictionary source
	if err := readStrict(data, &dictionary); err != nil {
		return nil, err
	}
	if len(dictionary.Types) == 0 {
		return nil, fmt.Errorf("it has no types")
	}
	types := &typeSet{
		byName:   make(map[string]*typeLine, len(dictionary.Types)),
		reserved: map[string][]uint64{},
		shapes:   map[string]*wireShape{},
		onlyIn:   map[string]map[string][]string{},
		places:   map[string]string{},
		numbers:  map[string]uint64{},
	}
	for name, entry := range dictionary.Types {
		if entry.WireShape != nil {
			types.onlyIn[name] = entry.WireShape.OnlyIn
		}
		types.described = types.described || entry.isDescribed()
	}
	for name, entry := range dictionary.Types {
		line, err := types.lineOf(name, entry)
		if err != nil {
			return nil, err
		}
		types.byName[name] = line
		if entry.Impl != "derived" {
			types.handWritten = append(types.handWritten, name)
		}
		if len(entry.Reserved) > 0 {
			types.reserved[name] = entry.Reserved
		}
	}
	slices.Sort(types.handWritten)
	return types, nil
}

// readStrict refuses members that the target does not have.
func readStrict(data []byte, target any) error {
	reader := json.NewDecoder(bytes.NewReader(data))
	reader.DisallowUnknownFields()
	return reader.Decode(target)
}

// isDescribed reports whether the type or one of its members has a `wire_shape`.
func (entry sourceType) isDescribed() bool {
	has := func(field sourceField) bool { return field.WireShape != nil }
	return entry.WireShape != nil || slices.ContainsFunc(entry.Fields, has) ||
		slices.ContainsFunc(entry.Variants, func(variant sourceVariant) bool { return slices.ContainsFunc(variant.Fields, has) })
}

// number is that of the field: given, or its place.
func (field sourceField) number(index int) uint64 {
	switch {
	case field.NumericID != nil:
		return *field.NumericID
	case field.ID != nil:
		return *field.ID
	}
	return uint64(index)
}

func (types *typeSet) lineOf(name string, entry sourceType) (*typeLine, error) {
	if shape := entry.WireShape; shape != nil {
		if typ, ok := types.wireType(name, "", shape.As, false); ok && shape.As != "" && !shape.saysMore("as") {
			whole := []memberText{{name: "0", typ: typ}}
			return &typeLine{kind: "newtype", name: name, flags: map[string]bool{}, members: whole}, nil
		}
		if shape.saysMore("only_in") {
			types.shapes[name] = shape
		}
	}
	members, err := types.membersOf(name, name, entry.Fields)
	if err != nil {
		return nil, err
	}
	line := &typeLine{kind: entry.Kind, name: name, flags: map[string]bool{}, members: members}
	if entry.Kind == "enum" {
		line.form = formOf(entry.Serde)
	}
	used := map[uint64]bool{}
	for index, variant := range entry.Variants {
		number := uint64(index)
		if variant.ID != nil {
			number = *variant.ID
		}
		if used[number] {
			return nil, fmt.Errorf("%s: variant %d is given twice", name, number)
		}
		used[number] = true
		types.numbers[name+"::"+variant.Name] = number
		members, err := types.membersOf(name+"::"+variant.Name, name+"::"+variant.Wire, variant.Fields)
		if err != nil {
			return nil, err
		}
		line.variants = append(line.variants, variantLine{
			number: number, name: variant.Wire, shape: variant.Shape, flags: map[string]bool{}, members: members,
		})
	}
	line.sort()
	return line, nil
}

// formOf says how named data tells the variants apart.
func formOf(facts []sourceFact) string {
	var tag, content string
	for _, fact := range facts {
		switch fact.Name {
		case "untagged":
			return "untagged"
		case "tag":
			tag = "tag=" + value(fact)
		case "content":
			content = " content=" + value(fact)
		}
	}
	return tag + content
}

// membersOf reads the members of a type or a variant, whose Rust name is the path and
// whose name in the tables is the owner.
func (types *typeSet) membersOf(path, owner string, fields []sourceField) ([]memberText, error) {
	var members []memberText
	used := map[uint64]bool{}
	for index, field := range fields {
		place := path + "." + field.Name
		number := field.number(index)
		member, err := types.memberOf(place, fmt.Sprintf("%s %d", owner, number), number, field)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", place, err)
		}
		if used[number] {
			return nil, fmt.Errorf("%s: member %d is given twice", path, number)
		}
		used[number] = true
		members = append(members, member)
	}
	slices.SortFunc(members, byNumber)
	return members, nil
}

// memberOf reads a member; name is what a line of corrections.txt calls it: `Row 3`.
func (types *typeSet) memberOf(place, name string, number uint64, field sourceField) (memberText, error) {
	member := memberText{number: number, name: field.Wire, typ: typeText(field.Type)}
	if member.name == "" {
		member.name = field.Name
	}
	if field.ID != nil && field.NumericID != nil && *field.ID != *field.NumericID {
		return member, fmt.Errorf("two numbers, %d and %d", *field.ID, *field.NumericID)
	}
	types.places[name], types.numbers[place] = place, number
	var facts []string
	adapted, defaulted, isBin := false, false, false
	for _, fact := range field.Serde {
		switch fact.Name {
		case "default":
			defaulted = true
			text, err := types.defaultOf(field, fact)
			if err != nil {
				return member, err
			}
			facts = append(facts, text)
		case "skip_serializing_if":
			facts = append(facts, "skip="+value(fact))
		case "deserialize_with":
			adapted = true
		case "with":
			adapted = true
			isBin = value(fact) == "serde_bytes"
			if !types.described {
				if err := member.adapt(value(fact)); err != nil {
					return member, err
				}
			}
		}
	}
	if len(field.DefaultValue) > 0 && !defaulted {
		return member, errors.New("a `default_value` without a `default`")
	}
	if types.described {
		shape := field.WireShape
		if shape == nil {
			shape = &wireShape{}
		}
		if shape.saysMore("as", "flatten") {
			return member, fmt.Errorf("a member has no wire shape %s", shape.text)
		}
		typ, ok := types.wireType(place, field.Type, shape.As, isBin)
		if !ok || shape.saysMore("as") {
			types.shapes[name] = shape
		} else {
			member.typ = typ
		}
	}
	// Serde takes a missing option for none only where it reads it itself.
	if strings.HasPrefix(member.typ, "Option<") && adapted && !defaulted {
		facts = append(facts, "required")
	}
	member.facts = strings.Join(facts, ";")
	return member, nil
}

// adapt writes the type as an adapter of `adapters` does.
func (member *memberText) adapt(adapter string) error {
	change, known := adapters[adapter]
	if !known {
		return fmt.Errorf("the adapter %q is not known here", adapter)
	}
	if from, to, replaced := strings.Cut(change, ">"); replaced {
		if !strings.Contains(member.typ, from) {
			return fmt.Errorf("the adapter %q without a %s", adapter, from)
		}
		member.typ = strings.ReplaceAll(member.typ, from, to)
	}
	return nil
}

// defaultOf is the fact of a default: its value, else the zero of the type, or in an older
// dictionary the function that gives it.
func (types *typeSet) defaultOf(field sourceField, fact sourceFact) (string, error) {
	switch {
	case len(field.DefaultValue) > 0:
		var text bytes.Buffer
		if err := json.Compact(&text, field.DefaultValue); err != nil {
			return "", err
		}
		if strings.ContainsAny(text.String(), " ;|") {
			return "", fmt.Errorf("the tables cannot write the default %s", text.String())
		}
		return "value=" + text.String(), nil
	case types.described || fact.Value == nil:
		return "default", nil
	}
	return "default=" + *fact.Value, nil
}

func typeText(text string) string {
	if strings.HasPrefix(text, tombstone) {
		return tombstone
	}
	text = modulePath.ReplaceAllString(strings.ReplaceAll(text, " ", ""), "")
	return fieldPath.ReplaceAllString(text, "FieldTarget")
}

func value(fact sourceFact) string {
	if fact.Value == nil {
		return ""
	}
	return *fact.Value
}

func byNumber(left, right memberText) int { return cmp.Compare(left.number, right.number) }

func (line *typeLine) sort() {
	slices.SortFunc(line.variants, func(left, right variantLine) int {
		return cmp.Compare(left.number, right.number)
	})
}
