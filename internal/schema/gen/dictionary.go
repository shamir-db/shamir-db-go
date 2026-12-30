package main

import (
	"cmp"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// source is the part of the dictionary the tables are made of.
type source struct {
	Types map[string]sourceType `json:"types"`
}

type sourceType struct {
	Kind     string          `json:"kind"`
	Impl     string          `json:"impl"`
	Serde    []sourceFact    `json:"serde"`
	Reserved []uint64        `json:"reserved"`
	Fields   []sourceField   `json:"fields"`
	Variants []sourceVariant `json:"variants"`
}

type sourceVariant struct {
	ID     *uint64       `json:"id"`
	Name   string        `json:"name"`
	Wire   string        `json:"wire"`
	Shape  string        `json:"shape"`
	Fields []sourceField `json:"fields"`
}

type sourceField struct {
	ID        *uint64      `json:"id"`
	NumericID *uint64      `json:"numeric_id"`
	Name      string       `json:"name"`
	Wire      string       `json:"wire"`
	Type      string       `json:"type"`
	Serde     []sourceFact `json:"serde"`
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
	if err := json.Unmarshal(data, &dictionary); err != nil {
		return nil, err
	}
	if len(dictionary.Types) == 0 {
		return nil, fmt.Errorf("it has no types")
	}
	types := &typeSet{byName: make(map[string]*typeLine, len(dictionary.Types))}
	for name, entry := range dictionary.Types {
		line, err := lineOf(name, entry)
		if err != nil {
			return nil, err
		}
		types.byName[name] = line
		if entry.Impl != "derived" {
			types.handWritten = append(types.handWritten, name)
		}
	}
	slices.Sort(types.handWritten)
	return types, nil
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
	for _, number := range entry.Reserved {
		if used[number] {
			return nil, fmt.Errorf("%s: variant %d is reserved and used", name, number)
		}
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
	member := memberText{number: uint64(index), name: field.Wire, typ: typeText(field.Type)}
	if member.name == "" {
		member.name = field.Name
	}
	if field.ID != nil {
		member.number = *field.ID
	}
	if field.NumericID != nil {
		if field.ID != nil && *field.ID != *field.NumericID {
			return member, fmt.Errorf("two numbers, %d and %d", *field.ID, *field.NumericID)
		}
		member.number = *field.NumericID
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
