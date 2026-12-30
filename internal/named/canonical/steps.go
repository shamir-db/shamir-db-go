package canonical

import (
	"fmt"

	"github.com/shamir-db/shamir-db-go/value"
)

const stepPrefix = "shamir-db schema migration op v1\x00"

// The numbers of the steps that have a form of their own. Those between them have the form
// that a tag is checked against.
const (
	stepCreateTable      = 1
	stepRenameTable      = 3
	stepCreateIndex      = 4
	stepRenameIndex      = 6
	stepSetTableSchema   = 7
	stepAddSchemaRule    = 8
	stepRemoveSchemaRule = 9
	stepRenameFunction   = 12
	stepCheckFunction    = 13
	stepAlterFunction    = 14
	stepRenameValidator  = 17
	stepBindValidator    = 18
	stepUnbindValidator  = 19
)

// writeKinds are the numbers of the writes that a validator sees.
var writeKinds = map[string]byte{"insert": 0, "update": 1, "upsert": 2, "delete": 3}

// step gives the bytes of one operation of a migration.
func step(op value.Object, form Form) ([]byte, error) {
	var err error
	r := open(op, &err)
	e := encoder{bytes: []byte(stepPrefix)}
	switch r.of {
	case "drop_table", "drop_index", "drop_function", "drop_validator":
		return tagged("", op)
	case "create_function", "create_validator":
		// The hashes are followed by what they are of.
		e.bytes, err = tagged("", op)
		e.optionalText(r.optionalText("source"))
		e.optionalText(r.optionalText("wasm"))
		return e.bytes, err
	case "create_table":
		e.uint16(stepCreateTable)
		e.text(r.text("create_table"))
		e.text(r.repo())
		e.flag(r.flag("if_not_exists"))
		retention, given := r.object("retention")
		e.flag(given)
		if given {
			for _, limit := range []string{"max_age_secs", "max_count", "min_count"} {
				e.optionalNumber(retention.optionalNumber(limit))
			}
		}
		_, given = r.get("schema")
		e.flag(given)
		if given {
			e.rules(r, form)
		}
	case "rename_table":
		e.uint16(stepRenameTable)
		e.text(r.text("rename_table"))
		e.text(r.text("to"))
		e.text(r.repo())
	case "create_index":
		e.uint16(stepCreateIndex)
		e.createIndex(r)
	case "rename_index":
		e.uint16(stepRenameIndex)
		e.text(r.text("rename_index"))
		e.text(r.text("to"))
		e.text(r.text("table"))
		e.text(r.repo())
		e.flag(r.flag("if_exists"))
	case "set_table_schema":
		e.uint16(stepSetTableSchema)
		e.text(r.text("set_table_schema"))
		e.text(r.repo())
		e.rules(r, form)
		e.optionalNumber(r.optionalNumber("expected_version"))
	case "add_schema_rule":
		e.uint16(stepAddSchemaRule)
		e.text(r.text("add_schema_rule"))
		e.text(r.repo())
		if rule, given := r.object("rule"); given {
			e.rule(rule, form)
		} else {
			r.fail("rule")
		}
	case "remove_schema_rule":
		e.uint16(stepRemoveSchemaRule)
		e.text(r.text("remove_schema_rule"))
		e.text(r.repo())
		e.texts(r.texts("path"))
	case "rename_function":
		e.uint16(stepRenameFunction)
		e.text(r.text("rename_function"))
		e.text(r.text("to"))
	case "check_function":
		e.uint16(stepCheckFunction)
		code, given := r.object("check_function")
		if !given {
			r.fail("check_function")
			break
		}
		e.text(code.textOr("lang", code.defaultLanguage()))
		e.optionalText(code.optionalText("wasm"))
		e.optionalText(code.optionalText("source"))
		e.text(code.textOr("optimize", "auto"))
	case "alter_function":
		e.uint16(stepAlterFunction)
		e.text(r.text("alter_function"))
		e.text(r.text("optimize"))
	case "rename_validator":
		e.uint16(stepRenameValidator)
		e.text(r.text("rename_validator"))
		e.text(r.text("to"))
	case "bind_validator":
		e.uint16(stepBindValidator)
		e.text(r.text("bind_validator"))
		e.bindingOf(r)
		writes := r.texts("ops")
		e.count(len(writes))
		for _, write := range writes {
			number, known := writeKinds[write]
			if !known {
				r.fail("ops")
			}
			e.byte(number)
		}
		priority, _ := r.optionalNumber("priority")
		if priority > 0xffff {
			r.fail("priority")
		}
		e.uint16(uint16(priority))
	case "unbind_validator":
		e.uint16(stepUnbindValidator)
		e.text(r.text("unbind_validator"))
		e.bindingOf(r)
	default:
		err = fmt.Errorf("the operation %q is no step of a migration", r.of)
	}
	return e.bytes, err
}

// bindingOf writes the table that a validator is bound to.
func (e *encoder) bindingOf(r reader) {
	e.text(r.text("db"))
	e.text(r.repo())
	e.text(r.text("table"))
}

func (e *encoder) createIndex(r reader) {
	e.text(r.text("create_index"))
	e.text(r.text("table"))
	e.paths(r, "fields")
	e.flag(r.flag("unique"))
	e.flag(r.flag("sorted"))
	e.text(r.repo())
	for _, name := range []string{"index_type", "fts_tokenizer", "fts_language", "functional_op"} {
		e.optionalText(r.optionalText(name))
	}
	if _, given := r.get("functional_args"); given && *r.err == nil {
		*r.err = fmt.Errorf("a migration takes no arguments for the function of an index")
	}
	e.byte(0)
	dimensions, given := r.optionalNumber("vector_dim")
	e.flag(given)
	if given {
		if dimensions > 0xffff_ffff {
			r.fail("vector_dim")
		}
		e.uint32(uint32(dimensions))
	}
	e.optionalText(r.optionalText("vector_metric"))
	e.optionalText(r.optionalText("vector_quantization"))
	e.paths(r, "include")
	e.flag(r.flag("if_not_exists"))
}

func (e *encoder) paths(r reader, name string) {
	paths := r.items(name)
	e.count(len(paths))
	for _, node := range paths {
		names, isPath := node.([]any)
		if !isPath {
			r.fail(name)
		}
		e.texts(r.textsOf(name, names))
	}
}
