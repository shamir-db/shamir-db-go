package naming

import (
	"errors"
	"fmt"

	"github.com/shamir-db/shamir-db-go/internal/ids"
	"github.com/shamir-db/shamir-db-go/internal/msgpack"
	"github.com/shamir-db/shamir-db-go/internal/named/tree"
	"github.com/shamir-db/shamir-db-go/internal/schema"
	"github.com/shamir-db/shamir-db-go/value"
)

// extReflected is the extension of a field name that is a value: [repository slot, id].
const extReflected = 2

// data names a value of a record. Its errors have no place: whoever knows the record adds
// it.
func (w *walk) data(v any, repo string) (any, error) {
	switch v := v.(type) {
	case nil, bool, string, []byte, int64, float64:
		return v, nil
	case uint64:
		return integer(v), nil
	case float32:
		return float64(v), nil
	case []any:
		out := make([]any, len(v))
		for i, item := range v {
			inner, err := w.data(item, repo)
			if err != nil {
				return nil, err
			}
			out[i] = inner
		}
		return out, nil
	case msgpack.Map:
		start := w.open()
		if err := w.pushFields(v, repo); err != nil {
			return nil, err
		}
		return w.closeUser(start), nil
	case msgpack.Ext:
		if v.Type == extReflected {
			return w.reflected(v.Data)
		}
		return nil, fmt.Errorf("the extension %d has no place in a reply", v.Type)
	}
	return nil, fmt.Errorf("a %T has no place in a reply", v)
}

func (w *walk) pushFields(entries msgpack.Map, repo string) error {
	for _, entry := range entries {
		key, _ := entry.Key.([]byte)
		id, ok := ids.ParseFieldKey(key)
		if !ok {
			return errors.New("a map of the reply has a key that is no field id")
		}
		name := w.name(repo, id)
		v, err := w.data(entry.Value, repo)
		if err != nil {
			return err
		}
		w.push(name, v)
	}
	return nil
}

func (w *walk) reflected(data []byte) (any, error) {
	decoded, err := msgpack.Decode(data)
	if err != nil {
		return nil, err
	}
	pair, _ := decoded.([]any)
	if len(pair) != 2 {
		return nil, errors.New("a field as a value is a repository and an id")
	}
	slot, _ := pair[0].(uint64)
	id, _ := pair[1].(uint64)
	if slot >= uint64(len(w.plan.repos)) {
		return nil, fmt.Errorf("the reply names the repository %d, which the request has not declared", slot)
	}
	return w.name(w.plan.repos[slot], id), nil
}

// maxPacked is how deep a packed value is nested at most. A text may need two levels for each
// of them, and is no text for a request any more beyond 256.
const maxPacked = 120

// packedValue names the details of an audit record: a MessagePack value of its own inside of
// bytes, whose members have their names. What is not exactly one value of texts, numbers, bytes,
// lists and maps with texts as keys stays bytes: the other records are worth reading.
func (w *walk) packedValue(v any, _ *tree.Place, _ scope) (any, error) {
	data, _ := v.([]byte)
	inner, err := msgpack.DecodeAnyWidth(data)
	if err != nil {
		return data, nil
	}
	start := w.open()
	if named, ok := w.unpacked(inner, 0); ok {
		return named, nil
	}
	clear(w.stack[start:])
	w.stack = w.stack[:start]
	return data, nil
}

func (w *walk) unpacked(v any, depth int) (named any, ok bool) {
	if depth > maxPacked {
		return nil, false
	}
	switch v := v.(type) {
	case nil, bool, string, []byte, int64, float64:
		return v, true
	case uint64:
		return integer(v), true
	case float32:
		return float64(v), true
	case []any:
		out := make([]any, len(v))
		for i, item := range v {
			if out[i], ok = w.unpacked(item, depth+1); !ok {
				return nil, false
			}
		}
		return out, true
	case msgpack.Map:
		start := w.open()
		seen := make(map[string]struct{}, len(v))
		for _, entry := range v {
			name, isText := entry.Key.(string)
			if _, twice := seen[name]; twice || !isText {
				return nil, false
			}
			seen[name] = struct{}{}
			inner, ok := w.unpacked(entry.Value, depth+1)
			if !ok {
				return nil, false
			}
			w.push(name, inner)
		}
		return w.closeUser(start), true
	}
	return nil, false
}

// document is data as a value of the tables.
func (w *walk) document(v any, at *tree.Place, in scope) (any, error) {
	named, err := w.data(v, in.repo)
	if err != nil {
		return nil, at.Refuse("%v", err)
	}
	return named, nil
}

// path names a field path: ["a", "b"].
func (w *walk) path(v any, _ *tree.Place, in scope) (any, error) {
	items, _ := v.([]any)
	names := make([]any, len(items))
	for i, item := range items {
		id, _ := item.(uint64)
		names[i] = w.name(in.repo, id)
	}
	return names, nil
}

// fieldName is a path of one field, which is written as its name.
func (w *walk) fieldName(v any, at *tree.Place, in scope) (any, error) {
	names, err := w.path(v, at, in)
	if list, _ := names.([]any); err == nil && len(list) == 1 {
		return list[0], nil
	}
	return names, err
}

// fieldTarget is a path, or the record id as {"identity": true}.
func (w *walk) fieldTarget(v any, at *tree.Place, in scope) (any, error) {
	if number, _ := variantOf(v); number == w.num.identityTarget {
		return w.object("identity", true), nil
	}
	if _, isPath := v.([]any); !isPath {
		return nil, at.Refuse("a rule of a schema has no output columns")
	}
	return w.path(v, at, in)
}

// object is an object of one member.
func (w *walk) object(name string, v any) any {
	start := w.open()
	w.push(name, v)
	return w.close(start)
}

// operand names the default of a schema rule: a literal, or an expression in the form that a
// request writes. Some expressions have none, because they name things of a request; their
// mark is refused in a request, and the rest of the reply is still told.
func (w *walk) operand(v any, at *tree.Place, in scope) (any, error) {
	number, payload := variantOf(v)
	variant := w.operands.VariantAt(number)
	if variant == nil {
		return nil, at.Refuse("the reply has the unknown expression %d", number)
	}
	var body *schema.Ref
	if members := variant.Members.All(); variant.Shape == schema.ShapeStruct && len(members) > 0 {
		body, payload = members[0].Type, memberOf(payload, members[0].Number)
	}
	key := ""
	switch variant.Name {
	case "Null":
		return nil, nil
	case "Bool", "Int", "Float", "Binary", "String":
		return w.plain(payload, at, in)
	case "Array":
		items, _ := payload.([]any)
		out := make([]any, len(items))
		for i, item := range items {
			inner, err := w.operand(item, at.Index(i), in)
			if err != nil {
				return nil, err
			}
			out[i] = inner
		}
		return out, nil
	case "LiteralDocument":
		return w.literal(payload, at, in)
	case "FieldRef":
		key = "$ref"
	case "FnCall":
		key = "$fn"
	case "Expr":
		key = "$expr"
	case "Cond":
		key = "$cond"
	default:
		what, known := unnamedOperands[variant.Name]
		if !known {
			what = "expression"
		}
		return w.object("$unnamed", what), nil
	}
	inner, err := w.value(body, payload, at.Key(key), in)
	if err != nil {
		return nil, err
	}
	return w.object(key, inner), nil
}

var unnamedOperands = map[string]string{
	"QueryRef": "query", "Param": "param", "LiteralKey": "key", "Navigation": "path", "Reactive": "event",
}

// literal is a document in the place of an expression. In a text a map always has its mark
// there, or it would be read as one.
func (w *walk) literal(v any, at *tree.Place, in scope) (any, error) {
	entries, isMap := v.(msgpack.Map)
	if !isMap || !w.text {
		return w.document(v, at, in)
	}
	start := w.open()
	if err := w.pushFields(entries, in.repo); err != nil {
		return nil, at.Refuse("%v", err)
	}
	return value.Object{{Name: "$map", Value: w.close(start)}}, nil
}
