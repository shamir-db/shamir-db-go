package schema

import (
	"fmt"
	"math"
	"strconv"
	"strings"
)

// Op is the outermost constructor of a type expression.
type Op uint8

// The constructors of a type expression.
const (
	OpBool Op = iota
	// OpUnsigned is an unsigned integer up to Ref.Max.
	OpUnsigned
	OpSigned
	OpFloat32
	OpFloat64
	OpString
	// OpBytes is a BIN, OpFixedBytes one of Ref.Len bytes.
	OpBytes
	OpFixedBytes
	// OpByteArray is an array of Ref.Len numbers that are bytes.
	OpByteArray
	// OpByteSeq is a BIN or an array of bytes.
	OpByteSeq
	// OpNonZeroText is an integer that is not zero, written as its decimal text.
	OpNonZeroText
	OpOption
	OpList
	// OpFixed is a list of exactly Ref.Len items.
	OpFixed
	OpTuple
	// OpMap is a map without equal keys: Args are the key and the value.
	OpMap
	// OpNamed is a type of the tables, Ref.Type.
	OpNamed
)

// Ref is a type expression: the type of a member.
type Ref struct {
	Op   Op
	Max  uint64
	Len  int
	Args []*Ref
	Type *Type
	// name is resolved to Type when all types are read.
	name string
}

// Is reports whether the expression is the named type.
func (ref *Ref) Is(name string) bool { return ref.Op == OpNamed && ref.Type.Name == name }

// Item is the one argument of an option or a list.
func (ref *Ref) Item() *Ref { return ref.Args[0] }

const retiredType = "tombstone"

// parseRef reads a type expression without spaces.
func parseRef(text string) (*Ref, error) {
	switch text {
	case "bool":
		return &Ref{Op: OpBool}, nil
	case "u8":
		return &Ref{Op: OpUnsigned, Max: math.MaxUint8}, nil
	case "u16":
		return &Ref{Op: OpUnsigned, Max: math.MaxUint16}, nil
	case "u32":
		return &Ref{Op: OpUnsigned, Max: math.MaxUint32}, nil
	case "u64", "usize":
		return &Ref{Op: OpUnsigned, Max: math.MaxUint64}, nil
	case "i64":
		return &Ref{Op: OpSigned}, nil
	case "f32":
		return &Ref{Op: OpFloat32}, nil
	case "f64":
		return &Ref{Op: OpFloat64}, nil
	case "String":
		return &Ref{Op: OpString}, nil
	case "Bin", "Vec<u8>":
		return &Ref{Op: OpBytes}, nil
	case "ByteSeq":
		return &Ref{Op: OpByteSeq}, nil
	case "NonZeroText":
		return &Ref{Op: OpNonZeroText}, nil
	case "", retiredType:
		return nil, fmt.Errorf("%q is no type", text)
	}
	switch text[0] {
	case '[':
		return parseArray(text)
	case '(':
		args, err := parseArgs(strings.TrimSuffix(text[1:], ")"))
		return &Ref{Op: OpTuple, Args: args}, err
	}
	name, rest, generic := strings.Cut(text, "<")
	if !generic {
		return &Ref{Op: OpNamed, name: name}, nil
	}
	inner, closed := strings.CutSuffix(rest, ">")
	if !closed {
		return nil, fmt.Errorf("%q is no type", text)
	}
	if name == "Bin" {
		length, err := strconv.Atoi(inner)
		return &Ref{Op: OpFixedBytes, Len: length}, err
	}
	args, err := parseArgs(inner)
	if err != nil {
		return nil, err
	}
	switch {
	case name == "Box" && len(args) == 1:
		return args[0], nil
	case name == "Option" && len(args) == 1:
		return &Ref{Op: OpOption, Args: args}, nil
	case (name == "Vec" || name == "TSet") && len(args) == 1:
		return &Ref{Op: OpList, Args: args}, nil
	case (name == "TMap" || name == "BTreeMap") && len(args) == 2:
		return &Ref{Op: OpMap, Args: args}, nil
	}
	return nil, fmt.Errorf("%q is no type", text)
}

// parseArray reads `[TYPE;LENGTH]`.
func parseArray(text string) (*Ref, error) {
	inner, closed := strings.CutSuffix(text[1:], "]")
	at := strings.LastIndexByte(inner, ';')
	if !closed || at < 0 {
		return nil, fmt.Errorf("%q is no type", text)
	}
	length, err := strconv.Atoi(inner[at+1:])
	if err != nil {
		return nil, err
	}
	if inner[:at] == "u8" {
		return &Ref{Op: OpByteArray, Len: length}, nil
	}
	item, err := parseRef(inner[:at])
	return &Ref{Op: OpFixed, Len: length, Args: []*Ref{item}}, err
}

// parseArgs reads expressions that commas separate.
func parseArgs(text string) ([]*Ref, error) {
	var args []*Ref
	start, depth := 0, 0
	for at := 0; at <= len(text); at++ {
		if at < len(text) {
			switch text[at] {
			case '<', '(', '[':
				depth++
			case '>', ')', ']':
				depth--
			}
			if text[at] != ',' || depth != 0 {
				continue
			}
		}
		arg, err := parseRef(text[start:at])
		if err != nil {
			return nil, err
		}
		args = append(args, arg)
		start = at + 1
	}
	return args, nil
}

// resolve finds the types an expression names.
func (ref *Ref) resolve(types map[string]*Type) error {
	if ref.Op == OpNamed {
		if ref.Type = types[ref.name]; ref.Type == nil {
			return fmt.Errorf("there is no type %q", ref.name)
		}
	}
	for _, arg := range ref.Args {
		if err := arg.resolve(types); err != nil {
			return err
		}
	}
	return nil
}
