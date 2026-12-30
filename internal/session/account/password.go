package account

import (
	"unicode"
	"unicode/utf8"

	"github.com/shamir-db/shamir-db-go/internal/session/fault"
)

// Length of a new password in characters.
const (
	MinPasswordChars = 12
	MaxPasswordChars = 1024
)

// CheckNewPassword applies the password policy to a password being set. The
// server never sees the password, so only the client can check it. The error
// says which rule failed and nothing about the password.
func CheckNewPassword(password []byte) error {
	if !utf8.Valid(password) {
		return passwordFault("the new password is not UTF-8")
	}
	switch n := utf8.RuneCount(password); {
	case n < MinPasswordChars:
		return passwordFault("the new password is shorter than 12 characters")
	case n > MaxPasswordChars:
		return passwordFault("the new password is longer than 1024 characters")
	}
	first, _ := utf8.DecodeRune(password)
	spaces, same := true, true
	for rest := password; len(rest) > 0; {
		r, size := utf8.DecodeRune(rest)
		spaces = spaces && unicode.IsSpace(r)
		same = same && r == first
		rest = rest[size:]
	}
	if spaces {
		return passwordFault("the new password has only white space")
	}
	if same {
		return passwordFault("the new password repeats one character")
	}
	return nil
}

func passwordFault(detail string) error {
	return fault.New(fault.Local, fault.CodePassword, "", detail)
}
