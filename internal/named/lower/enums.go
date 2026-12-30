package lower

import (
	"errors"
	"fmt"
	"math"
	"strings"

	"github.com/shamir-db/shamir-db-go/internal/named/tree"
	"github.com/shamir-db/shamir-db-go/internal/schema"
)

// enum lowers a variant by the form of its type.
func (w *walk) enum(typ *schema.Type, node any, at *tree.Place, in scope) (any, error) {
	if !typ.Form.Untagged && typ.Form.Tag == "" {
		return w.external(typ, node, at, in)
	}
	m, err := membersOf(node, at)
	if err != nil {
		return nil, err
	}
	if typ.Form.Untagged {
		return w.byMember(typ, m, at, in)
	}
	return w.tagged(typ, m, at, in)
}

// flat lowers a type whose members stand beside the name of the operation or request.
func (w *walk) flat(typ *schema.Type, m tree.Members, at *tree.Place, in scope) (any, error) {
	switch {
	case typ != nil && typ.Kind == schema.KindStruct:
		return w.record(typ, m, at, in)
	case typ != nil && typ.Form.Tag != "":
		return w.tagged(typ, m, at, in)
	}
	return nil, internal(errors.New("an operation is neither a struct nor a tagged enum"))
}

// variant finds the variant that a text names.
func variant(typ *schema.Type, name string, at *tree.Place) (*schema.Variant, error) {
	if found := typ.Variant(name); found != nil {
		return found, nil
	}
	return nil, at.Refuse("%s is not one of %s", tree.Quote(name), variantsOf(typ))
}

// external lowers `"name"`, or `{"name": payload}` for a variant with members.
func (w *walk) external(typ *schema.Type, node any, at *tree.Place, in scope) (any, error) {
	if name, ok := node.(string); ok {
		found, err := variant(typ, name, at)
		if err != nil {
			return nil, err
		}
		if found.Shape != schema.ShapeUnit {
			return nil, at.Refuse("%q is written {%q: ...}", name, name)
		}
		return found.Number, nil
	}
	m, _ := tree.MembersOf(node)
	name, inner, ok := m.Single()
	if !ok {
		return nil, at.Refuse("expected one of %s, found %s", variantsOf(typ), tree.KindOf(node))
	}
	here := at.Key(name)
	found, err := variant(typ, name, here)
	if err != nil {
		return nil, err
	}
	var payload any
	switch found.Shape {
	case schema.ShapeUnit:
		return nil, at.Refuse("%q is written as a string", name)
	case schema.ShapeNewtype:
		payload, err = w.value(found.Members.All()[0].Type, inner, here, in)
	default:
		if m, err = membersOf(inner, here); err == nil {
			payload, err = w.members(found.Members.All(), m, here, in)
		}
	}
	if err != nil {
		return nil, err
	}
	return one(found.Number, payload), nil
}

// tagged lowers a variant that is named by one of the members. With a content member
// the payload stands there, else beside the tag.
func (w *walk) tagged(typ *schema.Type, m tree.Members, at *tree.Place, in scope) (any, error) {
	tag := typ.Form.Tag
	node, given := m.Get(tag)
	if !given {
		return nil, at.Key(tag).Refuse("the member is missing; expected one of %s", variantsOf(typ))
	}
	name, ok := node.(string)
	if !ok {
		return nil, at.Key(tag).Refuse("expected one of %s, found %s", variantsOf(typ), tree.KindOf(node))
	}
	found, err := variant(typ, name, at.Key(tag))
	if err != nil {
		return nil, err
	}
	m = m.Without(tag)
	if typ.Form.Content != "" {
		return w.content(typ, found, m, at, in)
	}
	if found.Shape == schema.ShapeUnit {
		if err := unknown(nil, m, at); err != nil {
			return nil, err
		}
		return found.Number, nil
	}
	payload, err := w.members(found.Members.All(), m, at, in)
	if err != nil {
		return nil, err
	}
	return one(found.Number, payload), nil
}

// content lowers an operation of a migration: `{"operation": ..., "payload": {...}}`.
func (w *walk) content(typ *schema.Type, found *schema.Variant, m tree.Members, at *tree.Place, in scope) (any, error) {
	name := typ.Form.Content
	if err := unknown(nil, m.Without(name), at); err != nil {
		return nil, err
	}
	at = at.Key(name)
	node, given := m.Get(name)
	if !given {
		return nil, at.Refuse("the member is missing")
	}
	if found.Shape != schema.ShapeNewtype {
		return nil, internal(fmt.Errorf("the variant %s has no payload", found.Name))
	}
	addressed, _ := tree.MembersOf(node)
	payload, err := w.value(found.Members.All()[0].Type, node, at, in.inRepo(repositoryOf(addressed)))
	if err != nil {
		return nil, err
	}
	return one(found.Number, payload), nil
}

// byMember lowers a variant that is told by the one member it has.
func (w *walk) byMember(typ *schema.Type, m tree.Members, at *tree.Place, in scope) (any, error) {
	var names []string
	name, _, single := m.Single()
	for _, variant := range typ.Variants() {
		members := variant.Members.All()
		if single && isMember(members, name) {
			payload, err := w.members(members, m, at, in)
			if err != nil {
				return nil, err
			}
			return one(variant.Number, payload), nil
		}
		for _, member := range members {
			names = append(names, member.Name)
		}
	}
	if !single {
		return nil, at.Refuse("expected exactly one of %s", strings.Join(names, ", "))
	}
	return nil, at.Key(name).Refuse("there is no member %s; expected one of %s", tree.Quote(name), strings.Join(names, ", "))
}

// plainValue lowers a value to the variant that its kind names: `Null`, `Bool`, `Int`.
func (w *walk) plainValue(typ *schema.Type, node any, at *tree.Place) (any, error) {
	view, err := tree.Look(node, at)
	if err != nil {
		return nil, err
	}
	var names []string
	var payload any
	switch {
	case view.Kind == tree.Null:
		names = []string{"Null"}
	case view.Kind == tree.Bool:
		names, payload = []string{"Bool"}, view.Bool
	case view.Kind == tree.Text:
		names, payload = []string{"String"}, view.Text
	case view.Kind == tree.Int:
		names, payload = []string{"Int"}, integer(view.Int)
	case view.Kind == tree.Float && view.IsFinite():
		names, payload = []string{"Float", "F64"}, view.Float
	case view.Kind == tree.Whole:
		return nil, ambiguous(at)
	default:
		return nil, noLiteral(node, at)
	}
	for _, name := range names {
		found := typ.Variant(name)
		if found == nil {
			continue
		}
		if found.Shape == schema.ShapeUnit {
			return found.Number, nil
		}
		return one(found.Number, payload), nil
	}
	return nil, at.Refuse("expected %s, found %s", variantsOf(typ), tree.KindOf(node))
}

// selectExpr lowers an expression of a selection.
func (w *walk) selectExpr(node any, at *tree.Place, in scope) (any, error) {
	in, err := in.deeper(maxNesting, at)
	if err != nil {
		return nil, err
	}
	return w.enum(w.expressionType, node, at, in)
}

func (w *walk) number(node any, at *tree.Place, _ scope) (any, error) {
	return w.plainValue(w.numberType, node, at)
}

func (w *walk) selectedValue(node any, at *tree.Place, _ scope) (any, error) {
	return w.plainValue(w.selectedType, node, at)
}

func ambiguous(at *tree.Place) error {
	return at.Refuse(`a whole number with a fraction or an exponent is ambiguous: write 5 for the integer, {"$f64": "5"} for the float`)
}

func noLiteral(node any, at *tree.Place) error {
	if _, ok := tree.MembersOf(node); ok {
		return at.Refuse(`an object is no value here: expected a literal, a tag such as {"$i64": "..."} or one expression such as {"$fn": ...}`)
	}
	return at.Refuse("%s is no value here", tree.KindOf(node))
}

// integer is the form of an integer on the wire: unsigned unless it is negative.
func integer(number int64) any {
	if number < 0 {
		return number
	}
	return uint64(number)
}

// scalar lowers a value whose type is not of the tables.
func scalar(ref *schema.Ref, node any, at *tree.Place) (any, error) {
	switch ref.Op {
	case schema.OpBool:
		if flag, ok := node.(bool); ok {
			return flag, nil
		}
		return nil, at.Refuse("expected true or false, found %s", tree.KindOf(node))
	case schema.OpString:
		return textOf(node, at)
	}
	view, err := tree.Look(node, at)
	if err != nil {
		return nil, err
	}
	switch ref.Op {
	case schema.OpUnsigned:
		return unsigned(view, ref.Max, node, at)
	case schema.OpNonZeroText:
		number, err := unsigned(view, math.MaxUint64, node, at)
		if err == nil && number == uint64(0) {
			err = at.Refuse("expected a positive integer, found 0")
		}
		if err != nil {
			return nil, err
		}
		return fmt.Sprint(number), nil
	case schema.OpSigned:
		switch view.Kind {
		case tree.Int:
			return integer(view.Int), nil
		case tree.Uint:
			return nil, at.Refuse("the integer is beyond the range of i64")
		}
		return nil, at.Refuse("expected an integer, found %s", tree.KindOf(node))
	case schema.OpFloat64:
		return float(view, node, at)
	case schema.OpFloat32:
		number, err := float(view, node, at)
		if err != nil {
			return nil, err
		}
		if short := float32(number); !math.IsInf(float64(short), 0) {
			return short, nil
		}
		return nil, at.Refuse("the number is beyond the range of a 32-bit float")
	case schema.OpBytes:
		return bytesOf(view, node, at)
	case schema.OpFixedBytes:
		return fixedBytes(view, ref.Len, node, at)
	case schema.OpByteArray:
		return byteArray(view, ref.Len, node, at)
	}
	return nil, internal(errors.New("a type without a named form stands in a request"))
}

func unsigned(view tree.View, most uint64, node any, at *tree.Place) (any, error) {
	number, fits := view.Uint, view.Kind == tree.Uint
	switch view.Kind {
	case tree.Int:
		number, fits = uint64(view.Int), view.Int >= 0
	case tree.Uint, tree.Big:
	case tree.Float, tree.Whole:
		return nil, at.Refuse("expected an integer, found a number with a fraction or exponent")
	default:
		return nil, at.Refuse("expected an integer, found %s", tree.KindOf(node))
	}
	if !fits || number > most {
		return nil, at.Refuse("expected an integer from 0 to %d", most)
	}
	return number, nil
}

func float(view tree.View, node any, at *tree.Place) (float64, error) {
	switch view.Kind {
	case tree.Int:
		// A tag for an integer says that it is none of the floats.
		if _, isTag := tree.MembersOf(node); !isTag {
			return float64(view.Int), nil
		}
	case tree.Float, tree.Whole:
		if view.IsFinite() {
			return view.Float, nil
		}
		return 0, at.Refuse("expected a finite number")
	}
	return 0, at.Refuse("expected a number, found %s", tree.KindOf(node))
}

func bytesOf(view tree.View, node any, at *tree.Place) ([]byte, error) {
	if view.Kind != tree.Bytes {
		return nil, at.Refuse(`expected bytes as {"$bin": "..."}, found %s`, tree.KindOf(node))
	}
	return view.Bytes, nil
}

func fixedBytes(view tree.View, length int, node any, at *tree.Place) ([]byte, error) {
	data, err := bytesOf(view, node, at)
	if err == nil && len(data) != length {
		err = at.Refuse("expected %d bytes, found %d", length, len(data))
	}
	return data, err
}

// byteArray lowers bytes that the wire has as an array of numbers.
func byteArray(view tree.View, length int, node any, at *tree.Place) (any, error) {
	numbers := make([]any, 0, length)
	if view.Kind != tree.List {
		data, err := fixedBytes(view, length, node, at)
		if err != nil {
			return nil, err
		}
		for _, char := range data {
			numbers = append(numbers, uint64(char))
		}
		return numbers, nil
	}
	if len(view.Items) != length {
		return nil, at.Refuse("expected %d bytes, found %d", length, len(view.Items))
	}
	for i, item := range view.Items {
		inner := at.Index(i)
		view, err := tree.Look(item, inner)
		if err != nil {
			return nil, err
		}
		number, err := unsigned(view, math.MaxUint8, item, inner)
		if err != nil {
			return nil, err
		}
		numbers = append(numbers, number)
	}
	return numbers, nil
}

// base is the name of an alias: a leading `@` is no part of it.
func base(name string) string { return strings.TrimPrefix(name, "@") }

// alias checks the name that a body gives to an operation or a binding.
func alias(name string, at *tree.Place) (string, error) {
	if name != "" && strings.Trim(name, "0123456789") == "" {
		return "", at.Refuse("%s is a number: it would be taken for a slot, not for a name", tree.Quote(name))
	}
	return base(name), nil
}
