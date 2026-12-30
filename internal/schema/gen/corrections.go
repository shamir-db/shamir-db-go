package main

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
)

// flagWords are the flags of a type or a variant, in the order they are written.
var flagWords = []string{"bare", "strict", "lenient", "check", "rule"}

var errNoChange = errors.New("the dictionary says the same, the line has to go")

// correction is one run over corrections.txt.
type correction struct {
	types *typeSet
	// touched are the types a line has named.
	touched  map[string]bool
	replaced map[string]*typeLine
	// decided are the types, variants and members that a line has written anew, retired
	// the owners of members that are gone: both answer a `wire_shape` there.
	decided, retired map[string]bool
	// spared are reserved numbers that the codec treats like unknown ones.
	spared   map[string][]uint64
	includes [][2]string
	// current is the enum whose variants follow.
	current *typeLine
	reason  string
}

// correct applies the lines of corrections.txt; see the head of that file.
func (types *typeSet) correct(text string) error {
	run := correction{
		types:    types,
		touched:  map[string]bool{},
		replaced: map[string]*typeLine{},
		decided:  map[string]bool{},
		retired:  map[string]bool{},
		spared:   map[string][]uint64{},
	}
	for index, line := range strings.Split(text, "\n") {
		if err := run.line(strings.TrimSuffix(line, "\r")); err != nil {
			return fmt.Errorf("corrections.txt:%d: %q: %w", index+1, line, err)
		}
	}
	return run.finish()
}

func (run *correction) line(line string) error {
	switch {
	case strings.HasPrefix(line, "#"):
		return nil
	case line == "":
		run.reason, run.current = "", nil
		return nil
	case strings.HasPrefix(line, ": "):
		run.reason = line
		return nil
	case run.reason == "":
		return errors.New("a line without a reason")
	case strings.HasPrefix(line, "- "):
		return run.variantOfCurrent(line)
	}
	run.current = nil
	verb, rest, _ := strings.Cut(line, " ")
	switch verb {
	case "set", "add":
		return run.member(verb, rest)
	case "drop", "retire":
		return run.remove(verb, rest)
	case "spare":
		return run.spare(rest)
	case "flatten":
		return run.flatten(rest)
	case "form":
		return run.form(rest)
	case "variant":
		return run.variant(rest)
	case "include":
		owner, from, _ := strings.Cut(rest, " ")
		if _, err := run.typeNamed(owner); err != nil {
			return err
		}
		run.includes = append(run.includes, [2]string{owner, from})
		return nil
	case "mark":
		return run.mark(rest)
	case "type":
		return run.describe(rest)
	case "rule", "plain", "skip":
		return run.whole(verb, strings.Fields(rest))
	}
	return errors.New("no such line")
}

func (run *correction) typeNamed(name string) (*typeLine, error) {
	line := run.types.byName[name]
	if line == nil {
		return nil, fmt.Errorf("there is no type %s", name)
	}
	run.touched[name] = true
	return line, nil
}

// owner finds the members and the flags of a type or of Enum::variant.
func (run *correction) owner(name string) (*[]memberText, map[string]bool, error) {
	typeName, variantName, isVariant := strings.Cut(name, "::")
	line, err := run.typeNamed(typeName)
	if err != nil {
		return nil, nil, err
	}
	if !isVariant {
		return &line.members, line.flags, nil
	}
	for index := range line.variants {
		if line.variants[index].name == variantName {
			return &line.variants[index].members, line.variants[index].flags, nil
		}
	}
	return nil, nil, fmt.Errorf("there is no variant %s", name)
}

func (run *correction) member(verb, rest string) error {
	name, text, _ := strings.Cut(rest, " ")
	members, _, err := run.owner(name)
	if err != nil {
		return err
	}
	member, err := parseMember(text)
	if err != nil {
		return err
	}
	at := indexOf(*members, member.number)
	switch {
	case verb == "add" && (at >= 0 || slices.ContainsFunc(*members, func(known memberText) bool { return known.name == member.name })):
		return errNoChange
	case verb == "add":
		*members = append(*members, member)
	case at < 0:
		return errors.New("there is no member of this number")
	case (*members)[at] == member:
		return errNoChange
	default:
		(*members)[at] = member
	}
	run.decided[fmt.Sprintf("%s %d", name, member.number)] = true
	slices.SortFunc(*members, byNumber)
	return nil
}

func (run *correction) remove(verb, rest string) error {
	name, text, _ := strings.Cut(rest, " ")
	members, _, err := run.owner(name)
	if err != nil {
		return err
	}
	number, err := strconv.ParseUint(text, 10, 64)
	if err != nil {
		return err
	}
	at := indexOf(*members, number)
	run.retired[name], run.decided[name+" "+text] = true, true
	if verb == "drop" {
		if at < 0 {
			return errNoChange
		}
		*members = slices.Delete(*members, at, at+1)
		return nil
	}
	retired := memberText{number: number, name: "retired", typ: tombstone}
	if at >= 0 {
		retired.name = (*members)[at].name
		*members = slices.Delete(*members, at, at+1)
	}
	*members = append(*members, retired)
	slices.SortFunc(*members, byNumber)
	return nil
}

// spare decides about reserved numbers of a struct.
func (run *correction) spare(rest string) error {
	words := strings.Fields(rest)
	if len(words) < 2 {
		return errors.New("expected a type and its numbers")
	}
	if _, err := run.typeNamed(words[0]); err != nil {
		return err
	}
	for _, text := range words[1:] {
		number, err := strconv.ParseUint(text, 10, 64)
		if err != nil {
			return err
		}
		if !slices.Contains(run.types.reserved[words[0]], number) {
			return fmt.Errorf("the dictionary does not reserve %d", number)
		}
		run.spared[words[0]] = append(run.spared[words[0]], number)
	}
	return nil
}

func (run *correction) flatten(rest string) error {
	words := strings.Fields(rest)
	if len(words) != 3 {
		return errors.New("expected OWNER FROM NUMBER")
	}
	members, _, err := run.owner(words[0])
	if err != nil {
		return err
	}
	from, _, err := run.owner(words[1])
	if err != nil {
		return err
	}
	first, err := strconv.ParseUint(words[2], 10, 64)
	if err != nil {
		return err
	}
	for _, member := range *from {
		member.number += first
		if indexOf(*members, member.number) >= 0 {
			return fmt.Errorf("member %d is there already", member.number)
		}
		*members = append(*members, member)
	}
	slices.SortFunc(*members, byNumber)
	return nil
}

func (run *correction) form(rest string) error {
	name, form, _ := strings.Cut(rest, " ")
	line, err := run.typeNamed(name)
	if err != nil {
		return err
	}
	if line.form == form {
		return errNoChange
	}
	line.form = form
	return nil
}

func (run *correction) variant(rest string) error {
	name, text, _ := strings.Cut(rest, " ")
	line, err := run.typeNamed(name)
	if err != nil {
		return err
	}
	variant, err := parseVariant(text)
	if err != nil {
		return err
	}
	run.decided[name+"::"+variant.name] = true
	for index, known := range line.variants {
		if known.number != variant.number {
			continue
		}
		if sameVariant(known, variant) {
			return errNoChange
		}
		line.variants[index] = variant
		return nil
	}
	line.variants = append(line.variants, variant)
	line.sort()
	return nil
}

func (run *correction) variantOfCurrent(line string) error {
	if run.current == nil {
		return errors.New("a variant without its enum")
	}
	variant, err := parseVariant(line)
	if err != nil {
		return err
	}
	for _, known := range run.current.variants {
		if known.number == variant.number {
			return errors.New("the number is given twice")
		}
	}
	run.current.variants = append(run.current.variants, variant)
	return nil
}

func (run *correction) mark(rest string) error {
	words := strings.Fields(rest)
	if len(words) < 2 || !slices.Contains(flagWords, words[0]) {
		return errors.New("expected a flag and the types that have it")
	}
	for _, name := range words[1:] {
		_, flags, err := run.owner(name)
		if err != nil {
			return err
		}
		if flags[words[0]] {
			return fmt.Errorf("%s has the flag already", name)
		}
		flags[words[0]] = true
	}
	return nil
}

// describe takes a whole type from its line.
func (run *correction) describe(rest string) error {
	line, err := parseType(rest)
	if err != nil {
		return err
	}
	if run.touched[line.name] {
		return errors.New("an earlier line has named the type")
	}
	run.touched[line.name], run.decided[line.name] = true, true
	if known := run.types.byName[line.name]; known != nil {
		run.replaced[line.name] = known
	}
	run.types.byName[line.name] = line
	if line.kind == "enum" {
		run.current = line
	}
	return nil
}

func (run *correction) whole(verb string, names []string) error {
	for _, name := range names {
		if run.touched[name] {
			return fmt.Errorf("an earlier line has named %s", name)
		}
		run.touched[name] = true
		run.decided[name] = verb != "plain"
		if verb == "rule" {
			run.types.byName[name] = &typeLine{kind: "rule", name: name}
			continue
		}
		if run.types.byName[name] == nil {
			return fmt.Errorf("there is no type %s", name)
		}
		if verb == "skip" {
			delete(run.types.byName, name)
		}
	}
	return nil
}

// finish joins the included variants and looks for types without a decision.
func (run *correction) finish() error {
	for _, include := range run.includes {
		line, from := run.types.byName[include[0]], run.types.byName[include[1]]
		if from == nil {
			return fmt.Errorf("include %s: there is no type %s", include[0], include[1])
		}
		for _, variant := range from.variants {
			for _, known := range line.variants {
				if known.number == variant.number {
					return fmt.Errorf("include %s: variant %d is there already", include[0], variant.number)
				}
			}
			line.variants = append(line.variants, variant)
		}
		line.sort()
	}
	for _, name := range slices.Sorted(maps.Keys(run.replaced)) {
		if sameType(run.replaced[name], run.types.byName[name]) {
			return fmt.Errorf("corrections.txt: type %s: %w", name, errNoChange)
		}
	}
	for _, name := range run.types.handWritten {
		if !run.touched[name] {
			return fmt.Errorf("%s has a hand-written codec: say in corrections.txt what it does", name)
		}
	}
	if err := run.checkReserved(); err != nil {
		return err
	}
	return run.checkShapes()
}

// checkReserved: a number that was given up is not used again, and somebody has said
// whether the codec still knows the member that had it.
func (run *correction) checkReserved() error {
	for _, name := range slices.Sorted(maps.Keys(run.types.reserved)) {
		line := run.types.byName[name]
		if line == nil || line.kind == "rule" {
			continue
		}
		for _, number := range run.types.reserved[name] {
			if slices.ContainsFunc(line.variants, func(variant variantLine) bool { return variant.number == number }) {
				return fmt.Errorf("%s: variant %d is reserved and used", name, number)
			}
			if line.kind == "enum" {
				continue
			}
			at := indexOf(line.members, number)
			switch {
			case at >= 0 && line.members[at].typ != tombstone:
				return fmt.Errorf("%s: member %d is reserved and used", name, number)
			case at < 0 && !slices.Contains(run.spared[name], number):
				return fmt.Errorf("%s: member %d is reserved: say `retire` or `spare` in corrections.txt", name, number)
			}
		}
	}
	return nil
}

// checkShapes: a `wire_shape` changes what is written in a way that only a correction
// can say, until the generator reads these words itself.
func (run *correction) checkShapes() error {
	for _, place := range slices.Sorted(maps.Keys(run.types.shapes)) {
		owner, _, isMember := strings.Cut(place, " ")
		typeName, _, _ := strings.Cut(owner, "::")
		if !run.decided[place] && !run.decided[owner] && !run.decided[typeName] && (isMember || !run.retired[owner]) {
			return fmt.Errorf("%s has the wire shape %s, which no line of corrections.txt decides", place, run.types.shapes[place])
		}
	}
	return nil
}

func parseType(text string) (*typeLine, error) {
	parts := strings.Split(text, " | ")
	head := strings.Fields(parts[0])
	if len(head) < 2 {
		return nil, errors.New("expected a kind and a name")
	}
	line := &typeLine{kind: head[0], name: head[1], flags: map[string]bool{}}
	if line.kind == "envelope" {
		if len(head) != 3 {
			return nil, errors.New("an envelope has its role after the name")
		}
		line.role, line.items = head[2], parts[1:]
		return line, nil
	}
	var form []string
	for _, word := range head[2:] {
		if slices.Contains(flagWords, word) {
			line.flags[word] = true
		} else {
			form = append(form, word)
		}
	}
	line.form = strings.Join(form, " ")
	members, err := parseMembers(parts[1:])
	line.members = members
	return line, err
}

func parseVariant(text string) (variantLine, error) {
	parts := strings.Split(text, " | ")
	head := strings.Fields(parts[0])
	if len(head) < 4 || head[0] != "-" {
		return variantLine{}, errors.New("expected - NUMBER NAME SHAPE")
	}
	number, err := strconv.ParseUint(head[1], 10, 64)
	if err != nil {
		return variantLine{}, err
	}
	variant := variantLine{number: number, name: head[2], shape: head[3], flags: map[string]bool{}}
	for _, flag := range head[4:] {
		variant.flags[flag] = true
	}
	variant.members, err = parseMembers(parts[1:])
	return variant, err
}

func parseMembers(parts []string) ([]memberText, error) {
	var members []memberText
	for _, part := range parts {
		member, err := parseMember(part)
		if err != nil {
			return nil, err
		}
		members = append(members, member)
	}
	return members, nil
}

func parseMember(text string) (memberText, error) {
	words := strings.Split(text, " ")
	if len(words) != 3 && len(words) != 4 {
		return memberText{}, fmt.Errorf("%q is not NUMBER NAME TYPE [FACTS]", text)
	}
	number, err := strconv.ParseUint(words[0], 10, 64)
	if err != nil {
		return memberText{}, err
	}
	member := memberText{number: number, name: words[1], typ: words[2]}
	if len(words) == 4 {
		member.facts = words[3]
	}
	return member, nil
}

func indexOf(members []memberText, number uint64) int {
	return slices.IndexFunc(members, func(member memberText) bool { return member.number == number })
}

func sameVariant(left, right variantLine) bool {
	return left.number == right.number && left.name == right.name && left.shape == right.shape &&
		maps.Equal(left.flags, right.flags) && slices.Equal(left.members, right.members)
}

func sameType(left, right *typeLine) bool {
	return left.kind == right.kind && left.form == right.form && maps.Equal(left.flags, right.flags) &&
		slices.Equal(left.members, right.members) && slices.EqualFunc(left.variants, right.variants, sameVariant)
}
