// Package account brings account names and passwords to the form the server expects.
package account

import (
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"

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
// character by character, then form C.
//
// It refuses the characters the profile forbids and the mapping would turn
// into others: the name would silently become another account. Forbidden
// characters that stay as they are, such as a space, are left to the server,
// which refuses them.
//
// The letters are those of the Unicode version of the Go release: 15 in Go
// 1.26, 17 in Go 1.27. A newer letter is taken as it is given: a capital is
// not lowered and marks are not composed. The server, if it knows the letter,
// signs its own form, and the login then fails like one with a wrong password.
// Give such a name in lower case and in form C.
func Normalize(name string) (string, error) {
	if !utf8.ValidString(name) {
		return "", nameFault("the account name is not UTF-8")
	}
	var b strings.Builder
	ascii := true
	for _, r := range name {
		r = width(r)
		if changesMeaning(r) {
			return "", nameFault("the account name has a character that stands for another one")
		}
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
		mapped = norm.NFC.String(mapped)
	}
	if strings.TrimFunc(mapped, unicode.IsSpace) == "" {
		return "", nameFault("the account name is empty")
	}
	if len(mapped) > MaxNameBytes {
		return "", nameFault("the account name is longer than 255 bytes")
	}
	return mapped, nil
}

// changesMeaning reports a character the profile forbids although a later step
// would hide it: one with a compatibility or a singleton form (RFC 8264, 9.17),
// such as the Kelvin sign, the jamo that compose to Hangul syllables (9.9), and
// a letter in title case, which is no letter of a name but has a lower case.
func changesMeaning(r rune) bool {
	if r < utf8.RuneSelf {
		return false
	}
	switch {
	case r >= 0x1100 && r <= 0x11ff, r >= 0xa960 && r <= 0xa97f, r >= 0xd7b0 && r <= 0xd7ff:
		return true
	}
	return unicode.Is(unicode.Lt, r) || norm.NFKC.String(string(r)) != string(r)
}

// width maps full-width ASCII, the ideographic space and half-width katakana.
// The other width forms are forbidden in a name; changesMeaning refuses them.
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
