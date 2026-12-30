// Package account brings account names and passwords to the form the server expects.
package account

import (
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/shamir-db/shamir-db-go/internal/session/fault"
)

// MaxNameBytes is the longest account name after normalisation.
const MaxNameBytes = 255

// halfKatakana are the wide forms of U+FF61 to U+FF9F.
const halfKatakana = "。「」、・ヲァィゥェォャュョッー" +
	"アイウエオカキクケコサシスセソタチツテトナニヌネノ" +
	"ハヒフヘホマミムメモヤユヨラリルレロワン\u3099\u309a"

var wideKatakana = []rune(halfKatakana)

// Normalize returns the name as the server stores and signs it (RFC 8265,
// UsernameCaseMapped): full-width and half-width forms mapped, lower case
// character by character, then form C. It does not look for characters the
// profile forbids; the server refuses those.
func Normalize(name string) (string, error) {
	if !utf8.ValidString(name) {
		return "", nameFault("the account name is not UTF-8")
	}
	var b strings.Builder
	ascii := true
	for _, r := range name {
		r = width(r)
		if r == 'İ' {
			// The only character whose lower case is two characters.
			b.WriteString("i\u0307")
			ascii = false
			continue
		}
		r = unicode.ToLower(r)
		ascii = ascii && r < utf8.RuneSelf
		b.WriteRune(r)
	}
	mapped := b.String()
	if !ascii {
		tables, err := loadNFC()
		if err != nil {
			return "", fault.Wrap(fault.Local, fault.CodeEnvironment, "", "the normalisation data is damaged", err)
		}
		mapped = tables.nfc(mapped)
	}
	if strings.TrimFunc(mapped, unicode.IsSpace) == "" {
		return "", nameFault("the account name is empty")
	}
	if len(mapped) > MaxNameBytes {
		return "", nameFault("the account name is longer than 255 bytes")
	}
	return mapped, nil
}

// width maps full-width ASCII, the ideographic space and half-width katakana.
// The other width forms are forbidden in a name either way.
func width(r rune) rune {
	switch {
	case r == 0x3000:
		return ' '
	case r >= 0xff01 && r <= 0xff5e:
		return r - 0xff01 + '!'
	case r >= 0xff61 && r <= 0xff9f:
		return wideKatakana[r-0xff61]
	default:
		return r
	}
}

func nameFault(detail string) error {
	return fault.New(fault.Local, fault.CodeAccount, "", detail)
}
