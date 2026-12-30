package form

import (
	"errors"
	"strings"

	"github.com/shamir-db/shamir-db-go/internal/named"
)

// Lower gives the client what it sends for a query.Request, without a way through text.
// Package query sets it: a method would show the caller what only this module can use.
var Lower func(request any) (*named.Request, error)

// Explain says where a mistake is and what is wrong. A refusal of package named is
// placed in the words that a builder has for the same place of the request.
func Explain(request any, err error) (place, reason string) {
	var mistake *Mistake
	var refused *named.Error
	switch {
	case errors.As(err, &mistake):
		return strings.Join(mistake.Steps, ": "), mistake.Reason
	case errors.As(err, &refused):
		return strings.Join(words(request, refused.Path), ": "), refused.Message
	}
	return "", err.Error()
}
