package main

import (
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
)

// wireShape is what the dictionary says about bytes that its ordinary rules do not
// describe, see WIRE_BODY_CODEC.md. Variants and members have their Rust names there.
type wireShape struct {
	// As is the wire type that is written instead of the declared one.
	As string `json:"as"`
	// Never are the variants and members that are not on the wire.
	Never []string `json:"never"`
	// OnlyIn are the places where a variant is taken, for those that are not taken
	// everywhere: `Type.member`, `Enum::Variant.member`.
	OnlyIn map[string][]string `json:"only_in"`
	// The other words describe forms that a person writes down in corrections.txt.
	OneOf   ignored `json:"one_of"`
	Flatten ignored `json:"flatten"`
	Tagged  ignored `json:"tagged"`
	Bare    ignored `json:"bare"`
	Shared  ignored `json:"shared"`
	Split   ignored `json:"split"`

	// words are the names of what the shape has, text is the shape itself.
	words map[string]ignored
	text  string
}

func (shape *wireShape) UnmarshalJSON(data []byte) error {
	type members wireShape
	if err := readStrict(data, (*members)(shape)); err != nil {
		return err
	}
	shape.text = string(data)
	return json.Unmarshal(data, &shape.words)
}

// saysMore reports whether the shape has other words than these.
func (shape *wireShape) saysMore(known ...string) bool {
	for word := range shape.words {
		if !slices.Contains(known, word) {
			return true
		}
	}
	return false
}

var (
	// documentVariants are what a DVal is only at some places.
	documentVariants = []string{"Executable", "Map", "ReflectiveKey"}
	// documents are the rules of code by what a place takes of them, for the value and for
	// one packed in a BIN.
	documents = map[string]struct{ plain, packed string }{
		"Executable Map ":    {"WriteDVal", "InsertRow"},
		"Map ReflectiveKey ": {"RowDVal", "RowMap"},
		"Map ":               {plain: "LiteralDVal"},
		"ReflectiveKey ":     {plain: "RowScalar"},
	}
	document = regexp.MustCompile(`\bDVal\b`)
)

// documentAt names the rule for this place instead of a DVal.
func (types *typeSet) documentAt(place, typ string) string {
	taken := ""
	for _, variant := range documentVariants {
		places, restricted := types.onlyIn["DVal"][variant]
		if !restricted || slices.Contains(places, place) {
			taken += variant + " "
		}
	}
	rule, known := documents[taken]
	if !known {
		return typ
	}
	if rule.packed != "" {
		typ = strings.ReplaceAll(typ, "bin<DVal>", rule.packed)
	}
	return document.ReplaceAllString(typ, rule.plain)
}

var (
	// wireWords are types of the wire that the tables call by another name.
	wireWords = strings.NewReplacer(
		"text<RecordId>", "RecordIdText", "text<NonZeroU64>", "NonZeroText", "bin16", "Bin<16>")
	bin = regexp.MustCompile(`\bbin($|[^<\w])`)
	// foreignWord is one that the tables have no name for.
	foreignWord = regexp.MustCompile(`\b(bin|ext1|ext2|text|nil|never|field_key)\b`)
	fixedBytes  = regexp.MustCompile(`\[u8;(\d+)\]`)
)

// wireType is the type of a place as the tables write it: the `as` of its shape, else the
// declared one. Not ok: the tables cannot write it.
func (types *typeSet) wireType(place, declared, as string, isBin bool) (typ string, ok bool) {
	switch {
	case as != "":
		typ = typeText(as)
	case isBin:
		return fixedBytes.ReplaceAllString(typeText(declared), "Bin<${1}>"), true
	default:
		typ = typeText(declared)
	}
	// Without the adapter of a BIN these are arrays of numbers.
	typ = strings.ReplaceAll(typ, "Vec<u8>", "ByteSeq")
	typ = wireWords.Replace(types.documentAt(place, typ))
	typ = bin.ReplaceAllString(typ, "Vec<u8>${1}")
	return typ, !foreignWord.MatchString(typ)
}

// checkShapes: what a `wire_shape` says beyond the type of a value changes the bytes in
// a way that only a line can say.
func (run *correction) checkShapes() error {
	for _, place := range slices.Sorted(maps.Keys(run.types.shapes)) {
		shape := run.types.shapes[place]
		switch {
		case run.isDecided(place):
		case shape.saysMore("never", "only_in"):
			return fmt.Errorf("%s has the wire shape %s, which no line of corrections.txt decides", place, shape.text)
		default:
			// It is enough that all of these are gone.
			for _, name := range shape.Never {
				if run.isLive(place, name) {
					return fmt.Errorf("%s has the wire shape %s, but %s is still in the tables", place, shape.text, name)
				}
			}
		}
	}
	return nil
}

// isDecided reports whether a line has written a type, a variant or a member anew:
// `Row`, `Mode::off`, `Row 3`, `Mode::off 0`. Whoever writes a whole says it for its parts.
func (run *correction) isDecided(place string) bool {
	owner, _, _ := strings.Cut(place, " ")
	typeName, _, _ := strings.Cut(owner, "::")
	return run.decided[place] || run.decided[owner] || run.decided[typeName]
}

// isLive reports whether a type still has the member or the variant of this Rust name.
func (run *correction) isLive(typeName, name string) bool {
	line := run.types.byName[typeName]
	is := func(path string, number uint64, inTables string) bool {
		known, ok := run.types.numbers[path]
		return ok && number == known || !ok && inTables == name
	}
	return slices.ContainsFunc(line.members, func(member memberText) bool {
		return member.typ != tombstone && is(typeName+"."+name, member.number, member.name)
	}) || slices.ContainsFunc(line.variants, func(variant variantLine) bool {
		return is(typeName+"::"+name, variant.number, variant.name)
	})
}

// checkPlaces: where a member has an enum of which this place does not take every
// variant, a line has to say what it takes.
func (run *correction) checkPlaces() error {
	for _, typeName := range run.types.names() {
		line := run.types.byName[typeName]
		if err := run.checkMembers(typeName, line.members); err != nil {
			return err
		}
		for _, variant := range line.variants {
			if err := run.checkMembers(typeName+"::"+variant.name, variant.members); err != nil {
				return err
			}
		}
	}
	return nil
}

func (run *correction) checkMembers(owner string, members []memberText) error {
	for _, member := range members {
		name := fmt.Sprintf("%s %d", owner, member.number)
		place, known := run.types.places[name]
		if !known || run.isDecided(name) {
			continue
		}
		for _, enum := range word.FindAllString(member.typ, -1) {
			for _, variant := range slices.Sorted(maps.Keys(run.types.onlyIn[enum])) {
				if run.isRead(enum, variant) && !slices.Contains(run.types.onlyIn[enum][variant], place) {
					return fmt.Errorf("%s has the type %s, but %s takes no %s: say in corrections.txt what stands there", name, member.typ, place, variant)
				}
			}
		}
	}
	return nil
}

// isRead reports whether the tables read this variant of an enum; code reads all of them.
func (run *correction) isRead(enum, variant string) bool {
	line := run.types.byName[enum]
	if line == nil || line.kind == "rule" {
		return true
	}
	number, known := run.types.numbers[enum+"::"+variant]
	return known && slices.ContainsFunc(line.variants, func(read variantLine) bool { return read.number == number })
}
