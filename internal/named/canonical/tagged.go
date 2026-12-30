package canonical

import (
	"crypto/sha256"
	"fmt"

	"github.com/shamir-db/shamir-db-go/value"
)

// The operations of these numbers have a form that the server checks the tag of a
// confirmation against. A migration has the same bytes for them. The other numbers of the
// server repository (security/hmac.rs) belong to operations that no migration has: they
// come with the client that makes the tags.
const (
	tagDropTable       = 3
	tagDropIndex       = 4
	tagCreateFunction  = 22
	tagDropFunction    = 26
	tagDropValidator   = 27
	tagCreateValidator = 28
)

const taggedPrefix = "shamir-db hmac canonical v2\x00"

// tagged gives the bytes of an operation of the database db, without its tag.
func tagged(db string, op value.Object) ([]byte, error) {
	var err error
	r := open(op, &err)
	e := encoder{bytes: []byte(taggedPrefix)}
	switch r.of {
	case "drop_table":
		e.uint16(tagDropTable)
		e.text(db)
		e.text(r.repo())
		e.text(r.text("drop_table"))
		e.flag(r.flag("cascade"))
		e.flag(r.flag("if_exists"))
	case "drop_index":
		e.uint16(tagDropIndex)
		e.text(db)
		e.text(r.repo())
		e.text(r.text("table"))
		e.text(r.text("drop_index"))
		e.flag(r.flag("if_exists"))
	case "create_function":
		e.uint16(tagCreateFunction)
		e.text(r.text("create_function"))
		e.flag(r.flag("replace"))
		e.text(r.textOr("security", "invoker"))
		e.optionalText(r.optionalText("visibility"))
		e.texts(r.texts("secret_grants"))
		e.texts(r.texts("net_grants"))
		e.code(r)
		e.text(r.textOr("lang", r.defaultLanguage()))
		e.text(r.textOr("optimize", "auto"))
	case "drop_function":
		e.uint16(tagDropFunction)
		e.text(r.text("drop_function"))
		e.flag(r.flag("if_exists"))
	case "drop_validator":
		e.uint16(tagDropValidator)
		e.text(r.text("drop_validator"))
		e.flag(r.flag("if_exists"))
	case "create_validator":
		// The language is left out: a source has only one.
		e.uint16(tagCreateValidator)
		e.text(r.text("create_validator"))
		e.flag(r.flag("replace"))
		e.code(r)
	default:
		err = fmt.Errorf("canonical: the operation %q has no such form", r.of)
	}
	return e.bytes, err
}

// code writes the hashes of the source and of the module.
func (e *encoder) code(r reader) {
	for _, name := range []string{"source", "wasm"} {
		text, given := r.optionalText(name)
		e.flag(given)
		if given {
			hash := sha256.Sum256([]byte(text))
			e.bytes = append(e.bytes, hash[:]...)
		}
	}
}

// defaultLanguage is what the server takes for a function without a language.
func (r reader) defaultLanguage() string {
	if _, isModule := r.optionalText("wasm"); isModule {
		return "wasm"
	}
	return "rust"
}
