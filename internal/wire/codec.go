// Package wire reads and writes the bodies of the numeric wire.
//
// One walk serves every type: package schema has a table for each of them, with its
// members, numbers and defaults. Where a table is not enough the tables name the type
// as a `rule`, which code reads, or as a `check`, which code compares after the table;
// both kinds of code live here, and a type without one of the three is an error of
// loading, never a value that passes.
//
// A request, a push and everything that is encoded has to be exact. A reply is
// tolerant, because a newer server may add to it: an unknown member of a struct is
// dropped at every depth. Members given twice, missing or retired ones, wrong types and
// unknown variants are refused in replies too. Faults inside of a reply are exact,
// except the one of an error reply, whose code may be new.
package wire

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"sync"

	"github.com/shamir-db/shamir-db-go/internal/msgpack"
	"github.com/shamir-db/shamir-db-go/internal/schema"
)

// ErrNoValidator says that the tables do not have a type. It says nothing about the
// body, so it is never a refusal.
var ErrNoValidator = errors.New("wire: no validator for this type")

// Refusal says where a body breaks a rule of the wire, and which one.
type Refusal struct {
	// Path begins with the name of the type: `DbRequest.execute.batch.queries.0`.
	Path   string
	Reason string
	// Limit: the value is right, but larger or deeper than the server accepts.
	Limit bool
}

func (refusal *Refusal) Error() string { return "wire: " + refusal.Path + ": " + refusal.Reason }

func refuse(format string, args ...any) error {
	return &Refusal{Reason: fmt.Sprintf(format, args...)}
}

// beyond is the refusal of a value that passes a limit.
func beyond(format string, args ...any) error {
	return &Refusal{Reason: fmt.Sprintf(format, args...), Limit: true}
}

// maxShown is the longest part of a text of the body that a refusal shows.
const maxShown = 64

func clip(text string) string {
	shown := 0
	for at := range text {
		if shown == maxShown {
			return text[:at] + "..."
		}
		shown++
	}
	return text
}

// within puts a step in front of the path of a refusal.
func within(err error, step string) error {
	var refusal *Refusal
	if errors.As(err, &refusal) {
		refusal.Path = step + refusal.Path
	}
	return err
}

func inMember(err error, name string) error { return within(err, "."+name) }

func inItem(err error, index int) error { return within(err, "["+strconv.Itoa(index)+"]") }

// codec is what the walk needs beside a value.
type codec struct {
	tables *schema.Tables
	// rules and checks are found by schema.Type.Index.
	rules  []rule
	checks []check
	num    numbers
}

// rule reads a value that no table describes.
type rule func(w walker, value any, depth int) (any, error)

// check compares the members of a value that its table has accepted.
type check func(num *numbers, value any) error

var load = sync.OnceValues(func() (*codec, error) {
	tables, err := schema.Load()
	if err != nil {
		return nil, err
	}
	return newCodec(tables, rulesByName(), checksByName())
})

// newCodec binds the code to the types. Each type that asks for code has to have it,
// and code for any other type is an error too.
func newCodec(tables *schema.Tables, rules map[string]rule, checks map[string]check) (*codec, error) {
	find := schema.NewFinder(tables)
	c := &codec{
		tables: tables,
		rules:  make([]rule, len(tables.All())),
		checks: make([]check, len(tables.All())),
		num:    readNumbers(find),
	}
	if err := find.Err(); err != nil {
		return nil, err
	}
	used := 0
	for _, typ := range tables.All() {
		if typ.Flags.Rule {
			if c.rules[typ.Index] = rules[typ.Name]; c.rules[typ.Index] == nil {
				return nil, fmt.Errorf("wire: the type %s has no rule", typ.Name)
			}
			used++
		}
		if typ.Flags.Check {
			if c.checks[typ.Index] = checks[typ.Name]; c.checks[typ.Index] == nil {
				return nil, fmt.Errorf("wire: the type %s has no check", typ.Name)
			}
			used++
		}
	}
	if used != len(rules)+len(checks) {
		return nil, errors.New("wire: there is code for a type that does not ask for it")
	}
	return c, nil
}

// RequestLimits are those of one request of the server.
func RequestLimits() msgpack.Limits {
	return msgpack.Limits{Bytes: msgpack.MaxBytes, Values: msgpack.MaxRequestValues, Depth: msgpack.MaxDepth}
}

// EncodeRequest writes a DbRequest. The tree is checked and not changed.
func EncodeRequest(tree any) ([]byte, error) { return encode("DbRequest", tree) }

// EncodeBatchRequest writes a BatchRequest that stands alone.
func EncodeBatchRequest(tree any) ([]byte, error) { return encode("BatchRequest", tree) }

func encode(typeName string, tree any) ([]byte, error) {
	if err := Check(typeName, tree); err != nil {
		return nil, err
	}
	return msgpack.EncodeWithin(tree, RequestLimits())
}

// Check says whether a tree is an exact value of the type. The tree is not changed.
func Check(typeName string, tree any) error {
	_, err := walk(typeName, tree, false, false)
	return err
}

// DecodeRequest reads a DbRequest.
func DecodeRequest(body []byte) (any, error) { return DecodeType("DbRequest", body) }

// DecodeResponse reads a DbResponse. What a newer server has added is not in the tree.
func DecodeResponse(body []byte) (any, error) { return DecodeType("DbResponse", body) }

// DecodePush reads the push of a subscription.
func DecodePush(body []byte) (any, error) { return DecodeType("SubscriptionPush", body) }

// DecodeSubscriptionData reads the `data` of a push.
func DecodeSubscriptionData(body []byte) (any, error) { return DecodeType("SubscriptionData", body) }

// DecodeSubscriptionResultValue reads the result of a subscribe or unsubscribe operation.
func DecodeSubscriptionResultValue(body []byte) (any, error) {
	return DecodeType("SubscriptionResultValue", body)
}

// DecodeType reads one value of a type and gives its canonical tree. The type is a name
// of the tables or an expression of such names: `BatchResponse`, `u64`, `Vec<Filter>`.
func DecodeType(typeName string, body []byte) (any, error) {
	if _, _, err := find(typeName); err != nil {
		return nil, err
	}
	tree, err := msgpack.Decode(body)
	if err != nil {
		return nil, err
	}
	return walk(typeName, tree, true, typeName == "DbResponse")
}

// ReadTree reads a value inside of a reply that was decoded before: the `value` of a
// QueryResult, whose type depends on the operation, or the changes of a replication. It
// is tolerant like the reply. The tree is changed in place.
func ReadTree(typeName string, tree any) (any, error) { return walk(typeName, tree, true, true) }

// maxPassed bounds what a Reader remembers.
const maxPassed = 32

// Reader is ReadTree for the trees of one reply that remembers what it passed over. The
// zero Reader is ready.
type Reader struct {
	passed []string
}

// Read reads a tree that was decoded before; it is changed in place. A row that is packed
// as bytes becomes a msgpack.Packed, whose Value is the map of its fields.
func (r *Reader) Read(typeName string, tree any) (any, error) {
	c, ref, err := find(typeName)
	if err != nil {
		return nil, err
	}
	tree, err = walker{codec: c, owned: true, tolerant: true, passed: r}.value(ref, tree, 1)
	if err != nil {
		return nil, within(err, typeName)
	}
	return tree, nil
}

// Passed are the members of a newer server that this module does not know, each once by its
// type and number: `QueryResult 11`. There are 32 at most.
func (r *Reader) Passed() []string { return r.passed }

func (r *Reader) over(owner string, number uint64) {
	if r == nil || len(r.passed) == maxPassed {
		return
	}
	if name := fmt.Sprintf("%s %d", owner, number); !slices.Contains(r.passed, name) {
		r.passed = append(r.passed, name)
	}
}

// DecodeRecord reads a record as it is stored: a change of `changes_since` or of a
// replication, or a whole row. The server passes on the bytes that some client has
// written, so a number may take more bytes than it needs.
func DecodeRecord(body []byte) (any, error) {
	c, err := load()
	if err != nil {
		return nil, err
	}
	record, err := msgpack.DecodeAnyWidth(body)
	if err != nil {
		return nil, err
	}
	if err := (walker{codec: c}).document(document{reflected: true}, record, 1, 0); err != nil {
		return nil, within(err, "record")
	}
	return record, nil
}

func find(typeName string) (*codec, *schema.Ref, error) {
	c, err := load()
	if err != nil {
		return nil, nil, err
	}
	ref, err := c.tables.Ref(typeName)
	if err != nil {
		return nil, nil, fmt.Errorf("%w: %w", ErrNoValidator, err)
	}
	return c, ref, nil
}

func walk(typeName string, tree any, owned, tolerant bool) (any, error) {
	c, ref, err := find(typeName)
	if err != nil {
		return nil, err
	}
	tree, err = walker{codec: c, owned: owned, tolerant: tolerant}.value(ref, tree, 1)
	if err != nil {
		return nil, within(err, typeName)
	}
	return tree, nil
}
