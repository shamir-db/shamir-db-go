package shamir

import (
	"encoding/binary"
	"encoding/hex"
	"errors"

	"github.com/shamir-db/shamir-db-go/internal/named/tree"
	"github.com/shamir-db/shamir-db-go/internal/session/crypto"
	"github.com/shamir-db/shamir-db-go/internal/session/fault"
	"github.com/shamir-db/shamir-db-go/value"
)

// The server wants a tag on operations that destroy something or give rights away. It is no
// proof of who asks, which the session is, but of what was meant: a tag covers every member
// of the operation and is made with the identity of the session, so it fits no other one.
// The layout is that of shamir-query-types, src/security/hmac.rs.

const (
	tagKeyDomain = "shamir-db hmac key v1\x00"
	tagDomain    = "shamir-db hmac canonical v2\x00"
)

// tagOf is the tag of canonical bytes in the session of this identity.
func tagOf(identity, canonical []byte) string {
	key := crypto.SHA256([]byte(tagKeyDomain), identity)
	defer clear(key[:])
	mac := crypto.HMAC(key[:], canonical)
	return hex.EncodeToString(mac[:])
}

// tagger makes the tags for the session of an identity, which it asks for only when there is
// something to confirm.
func tagger(identity func() crypto.Secret) func(db string, operation value.Object) (string, error) {
	return func(db string, operation value.Object) (string, error) {
		canonical, err := canonicalOperation(db, operation)
		if err != nil {
			return "", err
		}
		secret := identity()
		defer secret.Wipe()
		if secret.Len() == 0 {
			return "", fault.New(fault.Transport, fault.CodeIO, "confirm", "the connection has ended before the request was sent")
		}
		return tagOf(secret.Bytes(), canonical), nil
	}
}

// canonical writes the members of an operation that a tag covers. The first mistake stays.
type canonical struct {
	operation value.Object
	bytes     []byte
	err       error
}

var errUnconfirmable = errors.New("the operation has no form that a confirmation covers")

// canonicalOperation gives the bytes that a tag covers. db is the database of the batch; a
// request that is no batch has none.
func canonicalOperation(db string, operation value.Object) ([]byte, error) {
	c := canonical{operation: operation, bytes: []byte(tagDomain)}
	write := canonicalForms[c.name()]
	if write.members == nil {
		return nil, errUnconfirmable
	}
	c.bytes = binary.BigEndian.AppendUint16(c.bytes, write.number)
	write.members(&c, db)
	return c.bytes, c.err
}

// name is the operation: a request names itself in `op`, an operation by one of its members.
func (c *canonical) name() string {
	if op, ok := c.get("op").(string); ok {
		return op
	}
	for _, member := range c.operation {
		if _, known := canonicalForms[member.Name]; known {
			return member.Name
		}
	}
	return ""
}

type canonicalForm struct {
	number  uint16
	members func(c *canonical, db string)
}

// canonicalForms has the number of each operation and its members in their order. The
// numbers that are missing were used once and never come back.
var canonicalForms = map[string]canonicalForm{
	"drop_db":   {0x01, func(c *canonical, _ string) { c.text("drop_db").flags("cascade", "if_exists") }},
	"drop_repo": {0x02, func(c *canonical, db string) { c.write(db).text("drop_repo").flags("cascade", "if_exists") }},
	"drop_table": {0x03, func(c *canonical, db string) {
		c.write(db).repo().text("drop_table").flags("cascade", "if_exists")
	}},
	"drop_index": {0x04, func(c *canonical, db string) {
		c.write(db).repo().text("table").text("drop_index").flags("if_exists")
	}},
	"drop_user":   {0x05, func(c *canonical, _ string) { c.text("drop_user").flags("if_exists") }},
	"grant_role":  {0x09, func(c *canonical, _ string) { c.text("grant_role").text("user") }},
	"revoke_role": {0x0a, func(c *canonical, _ string) { c.text("revoke_role").text("user") }},
	"chmod":       {0x0b, func(c *canonical, _ string) { c.resource("chmod").short("mode") }},
	"chown":       {0x0c, func(c *canonical, _ string) { c.resource("chown").number("owner") }},
	"chgrp":       {0x0d, func(c *canonical, _ string) { c.resource("chgrp").optionalNumber(c.get("group")) }},
	"create_user": {0x0e, func(c *canonical, _ string) { c.text("create_user").list("roles").optionalText("database") }},
	"set_retention": {0x0f, func(c *canonical, db string) {
		c.write(db).repo().text("set_retention")
		for _, limit := range []string{"max_age_secs", "max_count", "min_count"} {
			given, _ := tree.Get(c.get("retention"), limit)
			c.optionalNumber(given)
		}
	}},
	"purge_history":       {0x10, func(c *canonical, db string) { c.write(db).repo().text("purge_history").scope() }},
	"create_group":        {0x11, func(c *canonical, _ string) { c.text("create_group") }},
	"drop_group":          {0x12, func(c *canonical, _ string) { c.group("drop_group").flags("if_exists") }},
	"rename_group":        {0x13, func(c *canonical, _ string) { c.group("rename_group").text("to") }},
	"add_group_member":    {0x14, func(c *canonical, _ string) { c.group("add_group_member").number("user") }},
	"remove_group_member": {0x15, func(c *canonical, _ string) { c.group("remove_group_member").number("user") }},
	"create_function": {0x16, func(c *canonical, _ string) {
		c.text("create_function").flags("replace").textOr("security", "invoker").optionalText("visibility")
		c.list("secret_grants").list("net_grants").digest("source").digest("wasm")
		language := "rust"
		if c.get("wasm") != nil {
			language = "wasm"
		}
		c.textOr("lang", language).textOr("optimize", "auto")
	}},
	"set_superuser":     {0x17, func(c *canonical, _ string) { c.text("user").flags("on") }},
	"set_replicator":    {0x18, func(c *canonical, _ string) { c.text("user").flags("on") }},
	"create_scram_user": {0x19, func(c *canonical, _ string) { c.text("name").list("roles") }},
	"drop_function":     {0x1a, func(c *canonical, _ string) { c.text("drop_function").flags("if_exists") }},
	"drop_validator":    {0x1b, func(c *canonical, _ string) { c.text("drop_validator").flags("if_exists") }},
	"create_validator": {0x1c, func(c *canonical, _ string) {
		c.text("create_validator").flags("replace").digest("source").digest("wasm")
	}},
	"drop_replication_profile": {0x1d, func(c *canonical, _ string) { c.text("drop_replication_profile") }},
	"drop_publication":         {0x1e, func(c *canonical, _ string) { c.text("drop_publication") }},
	"drop_subscription": {0x1f, func(c *canonical, _ string) {
		c.text("drop_subscription")
		// Written only when it is set: it came later.
		if c.get("confirm_quarantine") == true {
			c.flags("confirm_quarantine")
		}
	}},
	"kick_sessions": {0x24, func(c *canonical, _ string) { c.text("user").optionalNumber(c.get("session")) }},
}

func (c *canonical) get(name string) any {
	node, _ := tree.Get(c.operation, name)
	return node
}

func (c *canonical) fail() {
	if c.err == nil {
		c.err = errUnconfirmable
	}
}

// write puts a text behind its length.
func (c *canonical) write(text string) *canonical {
	c.bytes = append(binary.BigEndian.AppendUint32(c.bytes, uint32(len(text))), text...)
	return c
}

func (c *canonical) text(name string) *canonical {
	text, ok := tree.TextOf(c.get(name))
	if !ok {
		c.fail()
	}
	return c.write(text)
}

func (c *canonical) textOr(name, otherwise string) *canonical {
	if c.get(name) == nil {
		return c.write(otherwise)
	}
	return c.text(name)
}

func (c *canonical) repo() *canonical { return c.textOr("repo", "main") }

// flags writes a byte for each; one that is left out is false.
func (c *canonical) flags(names ...string) *canonical {
	for _, name := range names {
		c.bit(c.get(name) == true)
	}
	return c
}

func (c *canonical) bit(set bool) *canonical {
	if set {
		c.bytes = append(c.bytes, 1)
	} else {
		c.bytes = append(c.bytes, 0)
	}
	return c
}

func (c *canonical) unsigned(node any) uint64 {
	view, err := tree.Look(node, nil)
	switch {
	case err == nil && view.Kind == tree.Int && view.Int >= 0:
		return uint64(view.Int)
	case err == nil && view.Kind == tree.Uint:
		return view.Uint
	}
	c.fail()
	return 0
}

func (c *canonical) number(name string) *canonical {
	c.bytes = binary.BigEndian.AppendUint64(c.bytes, c.unsigned(c.get(name)))
	return c
}

func (c *canonical) short(name string) *canonical {
	number := c.unsigned(c.get(name))
	if number > 0xffff {
		c.fail()
	}
	c.bytes = binary.BigEndian.AppendUint16(c.bytes, uint16(number))
	return c
}

func (c *canonical) optionalNumber(node any) *canonical {
	if c.bit(node != nil); node != nil {
		c.bytes = binary.BigEndian.AppendUint64(c.bytes, c.unsigned(node))
	}
	return c
}

func (c *canonical) optionalText(name string) *canonical {
	given := c.get(name) != nil
	if c.bit(given); given {
		c.text(name)
	}
	return c
}

// digest covers a large text by its hash.
func (c *canonical) digest(name string) *canonical {
	node := c.get(name)
	if c.bit(node != nil); node != nil {
		text, ok := tree.TextOf(node)
		if !ok {
			c.fail()
		}
		sum := crypto.SHA256([]byte(text))
		c.bytes = append(c.bytes, sum[:]...)
	}
	return c
}

func (c *canonical) list(name string) *canonical { return c.texts(c.get(name)) }

func (c *canonical) texts(node any) *canonical {
	items, ok := tree.ItemsOf(node)
	if !ok && node != nil {
		c.fail()
	}
	c.bytes = binary.BigEndian.AppendUint32(c.bytes, uint32(len(items)))
	return c.each(items)
}

func (c *canonical) each(items []any) *canonical {
	for _, item := range items {
		text, ok := tree.TextOf(item)
		if !ok {
			c.fail()
		}
		c.write(text)
	}
	return c
}

// resourceKinds are the members that tell what a right is about, by their numbers.
var resourceKinds = []string{"database", "store", "table", "function", "function_folder", "function_namespace", "compiler"}

func (c *canonical) resource(name string) *canonical {
	kind, inner := c.variant(name, resourceKinds)
	switch kind {
	case "database", "function":
		return c.each([]any{inner})
	case "store", "table":
		items, _ := tree.ItemsOf(inner)
		return c.each(items)
	case "function_folder":
		return c.texts(inner)
	}
	return c
}

func (c *canonical) group(name string) *canonical {
	if kind, inner := c.variant(name, []string{"name", "id"}); kind == "name" {
		c.each([]any{inner})
	} else {
		c.bytes = binary.BigEndian.AppendUint64(c.bytes, c.unsigned(inner))
	}
	return c
}

func (c *canonical) scope() *canonical {
	kind, inner := c.variant("scope", []string{"older_than", "older_than_age"})
	member := "timestamp"
	if kind == "older_than_age" {
		member = "age_secs"
	}
	number, _ := tree.Get(inner, member)
	c.bytes = binary.BigEndian.AppendUint64(c.bytes, c.unsigned(number))
	return c
}

// variant writes the number of the one member that an object has.
func (c *canonical) variant(name string, kinds []string) (kind string, inner any) {
	for number, kind := range kinds {
		if inner, given := tree.Get(c.get(name), kind); given {
			c.bytes = append(c.bytes, byte(number))
			return kind, inner
		}
	}
	c.fail()
	return "", nil
}
