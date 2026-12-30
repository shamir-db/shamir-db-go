package main

import (
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
)

// builtins are the words of a type expression that are no names of types.
var builtins = strings.Fields("bool u8 u16 u32 u64 usize i64 f32 f64 String Vec Option Box TMap TSet BTreeMap " +
	"Bin ByteSeq NonZeroText " + tombstone)

var word = regexp.MustCompile(`\w+`)

// checkNames refuses a member of a type that the tables do not have.
func (types *typeSet) checkNames() error {
	check := func(owner, expression string) error {
		for _, name := range word.FindAllString(expression, -1) {
			isNumber := strings.Trim(name, "0123456789") == ""
			if !isNumber && !slices.Contains(builtins, name) && types.byName[name] == nil {
				return fmt.Errorf("%s: there is no type %s", owner, name)
			}
		}
		return nil
	}
	for _, name := range types.names() {
		line := types.byName[name]
		members := slices.Clone(line.members)
		for _, variant := range line.variants {
			members = append(members, variant.members...)
		}
		for _, member := range members {
			if err := check(name+"."+member.name, member.typ); err != nil {
				return err
			}
		}
		for _, item := range line.items {
			if err := check(name, item); err != nil {
				return err
			}
		}
	}
	return nil
}

func (types *typeSet) names() []string { return slices.Sorted(maps.Keys(types.byName)) }

func (types *typeSet) render() string {
	var out strings.Builder
	out.WriteString("# Generated from wire-dictionary.json and corrections.txt; DO NOT EDIT.\n")
	for _, name := range types.names() {
		line := types.byName[name]
		out.WriteString(line.kind + " " + name)
		if line.kind == "envelope" {
			out.WriteString(" " + line.role)
			for _, item := range line.items {
				out.WriteString(" | " + item)
			}
			out.WriteString("\n")
			continue
		}
		if line.form != "" {
			out.WriteString(" " + line.form)
		}
		writeRest(&out, line.flags, line.members)
		for _, variant := range line.variants {
			fmt.Fprintf(&out, "- %d %s %s", variant.number, variant.name, variant.shape)
			writeRest(&out, variant.flags, variant.members)
		}
	}
	return out.String()
}

func writeRest(out *strings.Builder, flags map[string]bool, members []memberText) {
	for _, flag := range flagWords {
		if flags[flag] {
			out.WriteString(" " + flag)
		}
	}
	for _, member := range members {
		fmt.Fprintf(out, " | %d %s %s", member.number, member.name, member.typ)
		if member.facts != "" {
			out.WriteString(" " + member.facts)
		}
	}
	out.WriteString("\n")
}
