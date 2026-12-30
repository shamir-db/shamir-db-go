package main

import (
	"bytes"
	"cmp"
	"encoding/json"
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
	WireShape json.RawMessage `json:"wire_shape"`
	Fields    []sourceField   `json:"fields"`
	Variants  []sourceVariant `json:"variants"`
}

type sourceVariant struct {
	unused
	ID        *uint64         `json:"id"`
	Name      string          `json:"name"`
	Wire      string          `json:"wire"`
	Shape     string          `json:"shape"`
	Serde     []sourceFact    `json:"serde"`
	WireShape json.RawMessage `json:"wire_shape"`
	Fields    []sourceField   `json:"fields"`
}

type sourceField struct {
	unused
	ID        *uint64         `json:"id"`
	NumericID *uint64         `json:"numeric_id"`
	Name      string          `json:"name"`
	Wire      string          `json:"wire"`
	Type      string          `json:"type"`
	Serde     []sourceFact    `json:"serde"`
	WireShape json.RawMessage `json:"wire_shape"`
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
	// shapes are the forms the dictionary describes in words that this generator does
	// not read, by the type or the member that has them: `Row`, `Row 3`,
	// `Mode::off 0`. A correction has to say what is written there.
	shapes map[string]string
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

// adapters are the serde adapters that are known: "" writes what the type says,
// "A>B" writes the type A of the member as B.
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
	reader := json.NewDecoder(bytes.NewReader(data))
	reader.DisallowUnknownFields()
	if err := reader.Decode(&dictionary); err != nil {
		return nil, err
	}
	if len(dictionary.Types) == 0 {
		return nil, fmt.Errorf("it has no types")
	}
	types := &typeSet{
		byName:   make(map[string]*typeLine, len(dictionary.Types)),
		reserved: map[string][]uint64{},
		shapes:   map[string]string{},
	}
	for name, entry := range dictionary.Types {
		line, err := lineOf(name, entry)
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
		types.noteShapes(name, entry)
	}
	slices.Sort(types.handWritten)
	return types, nil
}

// noteShapes remembers what the dictionary says in a `wire_shape`.
func (types *typeSet) noteShapes(name string, entry sourceType) {
	note := func(place string, shape json.RawMessage) {
		if len(shape) > 0 {
			types.shapes[place] = string(shape)
		}
	}
	ofFields := func(owner string, fields []sourceField) {
		for index, field := range fields {
			note(fmt.Sprintf("%s %d", owner, field.number(index)), field.WireShape)
		}
	}
	note(name, entry.WireShape)
	ofFields(name, entry.Fields)
	for _, variant := range entry.Variants {
		owner := name + "::" + variant.Wire
		note(owner, variant.WireShape)
		ofFields(owner, variant.Fields)
	}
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

func lineOf(name string, entry sourceType) (*typeLine, error) {
	members, err := membersOf(name, entry.Fields)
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
		members, err := membersOf(name+"::"+variant.Name, variant.Fields)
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

func membersOf(owner string, fields []sourceField) ([]memberText, error) {
	var members []memberText
	used := map[uint64]bool{}
	for index, field := range fields {
		member, err := memberOf(index, field)
		if err != nil {
			return nil, fmt.Errorf("%s.%s: %w", owner, field.Name, err)
		}
		if used[member.number] {
			return nil, fmt.Errorf("%s: member %d is given twice", owner, member.number)
		}
		used[member.number] = true
		members = append(members, member)
	}
	slices.SortFunc(members, byNumber)
	return members, nil
}

func memberOf(index int, field sourceField) (memberText, error) {
	member := memberText{number: field.number(index), name: field.Wire, typ: typeText(field.Type)}
	if member.name == "" {
		member.name = field.Name
	}
	if field.ID != nil && field.NumericID != nil && *field.ID != *field.NumericID {
		return member, fmt.Errorf("two numbers, %d and %d", *field.ID, *field.NumericID)
	}
	var facts []string
	adapted, defaulted := false, false
	for _, fact := range field.Serde {
		switch fact.Name {
		case "default":
			defaulted = true
			if fact.Value != nil {
				facts = append(facts, "default="+*fact.Value)
			} else {
				facts = append(facts, "default")
			}
		case "skip_serializing_if":
			facts = append(facts, "skip="+value(fact))
		case "deserialize_with":
			adapted = true
		case "with":
			adapted = true
			change, known := adapters[value(fact)]
			if !known {
				return member, fmt.Errorf("the adapter %q is not known here", value(fact))
			}
			if from, to, replaced := strings.Cut(change, ">"); replaced {
				if !strings.Contains(member.typ, from) {
					return member, fmt.Errorf("the adapter %q without a %s", value(fact), from)
				}
				member.typ = strings.ReplaceAll(member.typ, from, to)
			}
		}
	}
	// Serde takes a missing option for none only where it reads it itself.
	if strings.HasPrefix(member.typ, "Option<") && adapted && !defaulted {
		facts = append(facts, "required")
	}
	member.facts = strings.Join(facts, ";")
	return member, nil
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
