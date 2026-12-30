// Package wireclass maps local numeric-wire decoder errors to shared contract
// refusal classes.
package wireclass

import (
	"strings"

	"github.com/shamir-db/shamir-db-go/internal/msgpack"
)

// ClassifyError maps a handled numeric-wire decoder error to its shared
// contract class. It returns an empty string for success, unhandled types, and
// recursion/depth-limit failures, which do not represent a refusal class.
func ClassifyError(typeName string, body []byte, err error) string {
	if typeName == "" || err == nil {
		return ""
	}

	message := strings.ToLower(err.Error())
	if isNoFamilyRunnerError(message) {
		return ""
	}
	if isRecursionError(message) {
		return ""
	}

	decoded, decodeErr := msgpack.Decode(body)
	if decodeErr != nil {
		decodeMessage := strings.ToLower(decodeErr.Error())
		if isRecursionError(decodeMessage) {
			return ""
		}
		if isNonCanonicalSignedInteger(decodeMessage) && hasSignedIdentifier(body) {
			return "invalid-identifier"
		}
		return "decode"
	}

	if isInvalidIdentifier(message) {
		return "invalid-identifier"
	}
	if isExternalEnumShapeError(message) {
		if entries, ok := decoded.(msgpack.Map); ok && len(entries) > 1 {
			return "multiple-entries"
		}
		return "invalid-shape"
	}
	if isInvalidShape(message, decoded) {
		return "invalid-shape"
	}
	return "decode"
}

func isNonCanonicalSignedInteger(message string) bool {
	for _, marker := range []string{
		"non-canonical int8",
		"non-canonical int16",
		"non-canonical int32",
		"non-canonical int64",
	} {
		if strings.Contains(message, marker) {
			return true
		}
	}
	return false
}

// hasSignedIdentifier checks the MessagePack grammar, rather than searching raw
// bytes, so signed integers in ordinary values are not treated as identifiers.
// A top-level integer can be an enum unit index; map keys are identifier
// positions, including those in nested values.
type signedIdentifierScan struct {
	badSigned  bool
	identifier bool
	done       bool
}

func hasSignedIdentifier(body []byte) bool {
	position := 0
	scan := signedIdentifierScan{}
	if !scanValue(body, &position, true, &scan, 0) {
		return false
	}
	return scan.done && scan.badSigned && scan.identifier
}

func scanValue(body []byte, position *int, identifier bool, scan *signedIdentifierScan, depth int) bool {
	if scan.done {
		return true
	}
	if depth > 256 || *position >= len(body) {
		return false
	}
	marker := body[*position]
	*position++
	switch {
	case marker <= 0x7f || marker >= 0xe0:
		return true
	case marker >= 0xa0 && marker <= 0xbf:
		return skipBytes(body, position, uint64(marker&0x1f))
	case marker >= 0x90 && marker <= 0x9f:
		return scanArray(body, position, uint64(marker&0x0f), scan, depth)
	case marker >= 0x80 && marker <= 0x8f:
		return scanMap(body, position, uint64(marker&0x0f), scan, depth)
	}

	switch marker {
	case 0xc0, 0xc2, 0xc3:
		return true
	case 0xc4, 0xc5, 0xc6, 0xd9, 0xda, 0xdb:
		width := uint64(1)
		if marker == 0xc5 || marker == 0xda {
			width = 2
		} else if marker == 0xc6 || marker == 0xdb {
			width = 4
		}
		n, ok := readUnsigned(body, position, width)
		return ok && skipBytes(body, position, n)
	case 0xc7, 0xc8, 0xc9:
		width := uint64(1)
		if marker == 0xc8 {
			width = 2
		} else if marker == 0xc9 {
			width = 4
		}
		n, ok := readUnsigned(body, position, width)
		return ok && n < ^uint64(0) && skipBytes(body, position, n+1)
	case 0xca:
		return skipBytes(body, position, 4)
	case 0xcb:
		return skipBytes(body, position, 8)
	case 0xcc, 0xd0:
		return scanIntegerPayload(body, position, 1, marker == 0xd0, identifier, scan)
	case 0xcd, 0xd1:
		return scanIntegerPayload(body, position, 2, marker == 0xd1, identifier, scan)
	case 0xce, 0xd2:
		return scanIntegerPayload(body, position, 4, marker == 0xd2, identifier, scan)
	case 0xcf, 0xd3:
		return scanIntegerPayload(body, position, 8, marker == 0xd3, identifier, scan)
	case 0xdc, 0xdd:
		width := uint64(2)
		if marker == 0xdd {
			width = 4
		}
		n, ok := readUnsigned(body, position, width)
		return ok && scanArray(body, position, n, scan, depth)
	case 0xde, 0xdf:
		width := uint64(2)
		if marker == 0xdf {
			width = 4
		}
		n, ok := readUnsigned(body, position, width)
		return ok && scanMap(body, position, n, scan, depth)
	case 0xd4, 0xd5, 0xd6, 0xd7, 0xd8:
		sizes := [...]uint64{1, 2, 4, 8, 16}
		return skipBytes(body, position, 1+sizes[marker-0xd4])
	default:
		return false
	}
}

func scanIntegerPayload(body []byte, position *int, width uint64, signed, identifier bool, scan *signedIdentifierScan) bool {
	value, ok := readUnsigned(body, position, width)
	if !ok || !signed {
		return ok
	}
	var nonCanonical bool
	switch width {
	case 1:
		nonCanonical = int64(int8(value)) >= -32
	case 2:
		nonCanonical = int64(int16(value)) >= -128
	case 4:
		nonCanonical = int64(int32(value)) >= -32768
	case 8:
		nonCanonical = int64(value) >= -2147483648
	}
	if nonCanonical {
		scan.badSigned = true
		scan.identifier = identifier
		scan.done = true
	}
	return true
}

func scanArray(body []byte, position *int, count uint64, scan *signedIdentifierScan, depth int) bool {
	for i := uint64(0); i < count; i++ {
		if !scanValue(body, position, false, scan, depth+1) {
			return false
		}
		if scan.done {
			return true
		}
	}
	return true
}

func scanMap(body []byte, position *int, count uint64, scan *signedIdentifierScan, depth int) bool {
	for i := uint64(0); i < count; i++ {
		if !scanValue(body, position, true, scan, depth+1) {
			return false
		}
		if scan.done {
			return true
		}
		if !scanValue(body, position, false, scan, depth+1) {
			return false
		}
		if scan.done {
			return true
		}
	}
	return true
}

func readUnsigned(body []byte, position *int, width uint64) (uint64, bool) {
	if uint64(len(body)-*position) < width {
		return 0, false
	}
	var value uint64
	for i := uint64(0); i < width; i++ {
		value = value<<8 | uint64(body[*position])
		*position++
	}
	return value, true
}

func skipBytes(body []byte, position *int, count uint64) bool {
	if uint64(len(body)-*position) < count {
		return false
	}
	*position += int(count)
	return true
}

func isNoFamilyRunnerError(message string) bool {
	return strings.Contains(message, "no decoder for family/type")
}

func isRecursionError(message string) bool {
	return strings.Contains(message, "nesting limit") ||
		strings.Contains(message, "nesting depth exceeds") ||
		strings.Contains(message, "recursion limit") ||
		strings.Contains(message, "recursive depth")
}

func isInvalidIdentifier(message string) bool {
	for _, marker := range []string{
		"identifier",
		"variant id must be unsigned",
		"variant id must be an unsigned",
		"member key must be unsigned",
		"member key must be an unsigned",
		"member key must be uint64",
		"member id must be unsigned",
		"member id must be an unsigned",
		"field key must be unsigned",
		"field key must be an unsigned",
		"tag must be unsigned",
		"tag must be an unsigned",
		"nonzero unsigned integer",
	} {
		if strings.Contains(message, marker) {
			return true
		}
	}
	if (strings.Contains(message, "unknown") || strings.Contains(message, "reserved")) &&
		strings.Contains(message, "variant") {
		if strings.Contains(message, "variant id") {
			return true
		}
		for _, marker := range []string{"unknown ", "reserved "} {
			if start := strings.Index(message, marker); start >= 0 {
				variant := strings.Index(message[start+len(marker):], " variant")
				if variant > 0 {
					return true
				}
			}
		}
	}
	return false
}

func isExternalEnumShapeError(message string) bool {
	return strings.Contains(message, "enum must be one entry") ||
		strings.Contains(message, "enum must have exactly one entry") ||
		strings.Contains(message, "must have one entry") ||
		strings.Contains(message, "must have one member") ||
		strings.Contains(message, "one-entry numeric map") ||
		strings.Contains(message, "one-entry map") ||
		strings.Contains(message, "bare unit id")
}

func isInvalidShape(message string, decoded any) bool {
	for _, marker := range []string{
		"must be a table string or",
		"must be a tuple array",
		"must be an array",
		"must be a nonzero unsigned integer",
		"must be a 16-byte",
		"must be nil or",
		"must use the bare",
		"must use bare",
		"requires payload",
		"requires a payload",
	} {
		if strings.Contains(message, marker) {
			return true
		}
	}
	if strings.Contains(message, "must be a map") ||
		strings.Contains(message, "must be a numeric map") ||
		strings.Contains(message, "must be a numeric-keyed map") {
		_, isMap := decoded.(msgpack.Map)
		return !isMap
	}
	return false
}
