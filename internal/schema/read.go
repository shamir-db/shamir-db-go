package schema

import (
	_ "embed" // the tables are part of the package
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
)

//go:embed data/tables.txt
var tablesText string

// largestNumber bounds the numbers of members and variants: they are indices.
const largestNumber = 1 << 10

// Tables are all types of the wire.
type Tables struct {
	byName map[string]*Type
	list   []*Type
}

// Load gives the tables of the module. They are read once; an error means that the
// generated file contradicts this package.
var Load = sync.OnceValues(func() (*Tables, error) { return parse(tablesText) })

// Type finds a type by its name, or gives nil.
func (tables *Tables) Type(name string) *Type { return tables.byName[name] }

// Ref reads a type expression over these types: `u64`, `Vec<Filter>`, `DbRequest`.
func (tables *Tables) Ref(expression string) (*Ref, error) {
	ref, err := parseRef(expression)
	if err == nil {
		err = ref.resolve(tables.byName)
	}
	if err != nil {
		return nil, fmt.Errorf("schema: %w", err)
	}
	return ref, nil
}

// All are the types, in the order of their names; Type.Index is the position.
func (tables *Tables) All() []*Type { return tables.list }

func parse(text string) (*Tables, error) {
	tables := &Tables{byName: map[string]*Type{}}
	var current *Type
	for index, line := range strings.Split(text, "\n") {
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if err := tables.read(line, &current); err != nil {
			return nil, fmt.Errorf("schema: tables.txt:%d: %w", index+1, err)
		}
	}
	for _, typ := range tables.list {
		if err := typ.resolve(tables.byName); err != nil {
			return nil, fmt.Errorf("schema: type %s: %w", typ.Name, err)
		}
	}
	// A default may be a value of another type, so all types are known before the first.
	for _, typ := range tables.list {
		if err := typ.resolveDefaults(); err != nil {
			return nil, fmt.Errorf("schema: type %s: %w", typ.Name, err)
		}
	}
	return tables, nil
}

func (tables *Tables) read(line string, current **Type) error {
	head, rest, _ := strings.Cut(line, " | ")
	words := strings.Fields(head)
	var members []string
	if rest != "" {
		members = strings.Split(rest, " | ")
	}
	if len(words) < 2 {
		return errors.New("a line has a kind and a name")
	}
	if words[0] == "-" {
		if *current == nil {
			return errors.New("a variant without its enum")
		}
		return (*current).addVariant(words, members)
	}
	typ := &Type{Name: words[1], Index: len(tables.list)}
	*current = nil
	var err error
	switch words[0] {
	case "rule":
		typ.Flags.Rule = true
	case "envelope":
		err = typ.readEnvelope(words, members)
	case "struct", "newtype":
		typ.Kind = KindStruct
		if words[0] == "newtype" {
			typ.Kind = KindNewtype
		}
		if err = readWords(words[2:], &typ.Flags, nil); err == nil {
			typ.Members, err = readMembers(members)
		}
		if err == nil && typ.Kind == KindNewtype && len(typ.Members.list) != 1 {
			err = errors.New("a newtype has one member")
		}
	case "enum":
		typ.Kind = KindEnum
		err = readWords(words[2:], &typ.Flags, &typ.Form)
		*current = typ
	default:
		err = fmt.Errorf("%q is no kind of a type", words[0])
	}
	if err != nil {
		return err
	}
	if tables.byName[typ.Name] != nil {
		return fmt.Errorf("the type %s is given twice", typ.Name)
	}
	tables.byName[typ.Name] = typ
	tables.list = append(tables.list, typ)
	return nil
}

func (typ *Type) readEnvelope(words, items []string) error {
	typ.Kind = KindEnvelope
	if len(words) != 3 {
		return errors.New("an envelope has its role")
	}
	role, err := strconv.ParseUint(words[2], 10, 64)
	if err != nil {
		return err
	}
	typ.Role = role
	for _, text := range items {
		item, err := parseRef(text)
		if err != nil {
			return err
		}
		typ.Items = append(typ.Items, item)
	}
	return nil
}

// readWords reads the form and the flags that follow a name.
func readWords(words []string, flags *Flags, form *Form) error {
	for _, word := range words {
		name, value, _ := strings.Cut(word, "=")
		switch name {
		case "bare":
			flags.Bare = true
		case "strict":
			flags.Strict = true
		case "lenient":
			flags.Lenient = true
		case "check":
			flags.Check = true
		case "rule":
			flags.Rule = true
		default:
			if form == nil || !form.read(name, value) {
				return fmt.Errorf("the word %q is not known", word)
			}
		}
	}
	return nil
}

func (form *Form) read(name, value string) bool {
	switch name {
	case "tag":
		form.Tag = value
	case "content":
		form.Content = value
	case "untagged":
		form.Untagged = true
	case "pair":
		form.Pair = true
	case "inline":
		form.Inline = true
	default:
		return false
	}
	return true
}

// addVariant reads `- NUMBER NAME SHAPE FLAGS`.
func (typ *Type) addVariant(words, members []string) error {
	if len(words) < 4 {
		return errors.New("a variant has a number, a name and a shape")
	}
	number, err := parseNumber(words[1])
	if err != nil {
		return err
	}
	variant := &Variant{Number: number, Name: words[2]}
	switch words[3] {
	case "unit":
		variant.Shape = ShapeUnit
	case "newtype":
		variant.Shape = ShapeNewtype
	case "struct":
		variant.Shape = ShapeStruct
	default:
		return fmt.Errorf("%q is no shape", words[3])
	}
	if err := readWords(words[4:], &variant.Flags, nil); err != nil {
		return err
	}
	if variant.Members, err = readMembers(members); err != nil {
		return err
	}
	if (variant.Shape == ShapeNewtype || typ.Form.Pair) && len(variant.Members.list) != 1 {
		return errors.New("a newtype has one member")
	}
	if typ.VariantAt(number) != nil {
		return fmt.Errorf("variant %d is given twice", number)
	}
	if typ.Form.Pair {
		variant.Members.renumber(variant.Name)
	}
	typ.variants = append(typ.variants, variant)
	typ.byNumber = grow(typ.byNumber, number)
	typ.byNumber[number] = variant
	if typ.byName == nil {
		typ.byName = map[string]*Variant{}
	}
	if typ.byName[variant.Name] != nil {
		return fmt.Errorf("the variant %s is given twice", variant.Name)
	}
	typ.byName[variant.Name] = variant
	return nil
}

func readMembers(texts []string) (Members, error) {
	var members Members
	for _, text := range texts {
		member, err := readMember(text)
		if err != nil {
			return members, fmt.Errorf("member %q: %w", text, err)
		}
		if members.At(member.Number) != nil {
			return members, fmt.Errorf("member %d is given twice", member.Number)
		}
		members.byNumber = grow(members.byNumber, member.Number)
		members.byNumber[member.Number] = member
		if !member.Retired {
			members.list = append(members.list, member)
		}
	}
	return members, nil
}

// renumber makes the one payload of a pair the member 1 of its map.
func (members *Members) renumber(name string) {
	payload := members.list[0]
	payload.Number, payload.Name = 1, name
	members.byNumber = []*Member{nil, payload}
}

// readMember reads `NUMBER NAME TYPE [FACTS]`.
func readMember(text string) (*Member, error) {
	words := strings.Split(text, " ")
	if len(words) != 3 && len(words) != 4 {
		return nil, errors.New("a member has a number, a name and a type")
	}
	number, err := parseNumber(words[0])
	if err != nil {
		return nil, err
	}
	member := &Member{Number: number, Name: words[1]}
	if words[2] == retiredType {
		member.Retired = true
		return member, nil
	}
	if member.Type, err = parseRef(words[2]); err != nil {
		return nil, err
	}
	member.Optional = member.Type.Op == OpOption
	if len(words) == 4 {
		for _, fact := range strings.Split(words[3], ";") {
			if err := member.readFact(fact); err != nil {
				return nil, err
			}
		}
	}
	return member, nil
}

func (member *Member) readFact(fact string) error {
	name, value, hasValue := strings.Cut(fact, "=")
	switch {
	case hasValue && name != "value" && name != "skip":
		return fmt.Errorf("the fact %q is not known", fact)
	case !hasValue && (name == "value" || name == "skip"):
		return fmt.Errorf("the fact %q has no value", fact)
	}
	switch name {
	case "default":
		member.Optional = true
		member.Default = &Default{Value: zero{}}
	case "value":
		member.Optional = true
		member.Default = &Default{Value: written(value)}
	case "skip":
		return member.readSkip(value)
	case "optional":
		member.Optional = true
	case "required":
		member.Optional = false
	case "nonnil":
		member.NonNil = true
	default:
		return fmt.Errorf("the fact %q is not known", fact)
	}
	return nil
}

// members are those of the type and of all its variants.
func (typ *Type) members() []*Member {
	members := slices.Clone(typ.Members.list)
	for _, variant := range typ.variants {
		members = append(members, variant.Members.list...)
	}
	return members
}

func (typ *Type) resolve(types map[string]*Type) error {
	for _, member := range typ.members() {
		if err := member.Type.resolve(types); err != nil {
			return fmt.Errorf("member %s: %w", member.Name, err)
		}
	}
	for _, item := range typ.Items {
		if err := item.resolve(types); err != nil {
			return err
		}
	}
	return nil
}

func (typ *Type) resolveDefaults() error {
	for _, member := range typ.members() {
		if err := member.resolveDefault(); err != nil {
			return fmt.Errorf("member %s: %w", member.Name, err)
		}
	}
	return nil
}

func parseNumber(text string) (uint64, error) {
	number, err := strconv.ParseUint(text, 10, 64)
	if err == nil && number > largestNumber {
		err = fmt.Errorf("the number %d is too large for a table", number)
	}
	return number, err
}

// grow makes room for the index `number`.
func grow[T any](items []*T, number uint64) []*T {
	for uint64(len(items)) <= number {
		items = append(items, nil)
	}
	return items
}
