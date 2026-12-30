package fault

import (
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
)

func TestErrorMatchesItsKindAndCode(t *testing.T) {
	err := fmt.Errorf("connect: %w", Wrap(Refused, CodeLoginRefused, "auth_ok", "refused", io.ErrUnexpectedEOF))
	matches := map[error]bool{
		ErrRefused: true, ErrLoginRefused: true, io.ErrUnexpectedEOF: true,
		ErrLocal: false, ErrTransport: false, ErrProtocol: false, ErrIdentity: false, ErrPrimaryLoginRequired: false, ErrPinMismatch: false,
	}
	for target, want := range matches {
		if errors.Is(err, target) != want {
			t.Errorf("errors.Is(%v): got %v", target, !want)
		}
	}
	var f *Error
	if !errors.As(err, &f) || f.Kind != Refused || f.Code != CodeLoginRefused || f.Step != "auth_ok" {
		t.Errorf("errors.As: %+v", f)
	}
	// The same code can be the fault of either side.
	for _, kind := range []Kind{Local, Protocol} {
		if !errors.Is(New(kind, CodeTooLarge, "", ""), ErrTooLarge) || !errors.Is(New(kind, CodeWrongState, "", ""), ErrWrongState) {
			t.Errorf("%v: the code alone does not match", kind)
		}
	}
}

func TestErrorKeepsTheCodeOfTheServer(t *testing.T) {
	err := New(Refused, "session_expired", "request", "the server refused the request")
	if err.Code != "session_expired" || err.Error() != "shamir session: request: refused [session_expired]: the server refused the request" {
		t.Errorf("%v", err)
	}
	hostile := New(Refused, "a\nb\x1b[31m"+strings.Repeat("x", 500), "", "").Error()
	if strings.ContainsAny(hostile, "\n\x1b") || len(hostile) > 200 {
		t.Errorf("a code of the server is printed as it is: %q", hostile)
	}
}

func TestErrorNamesThePresentedPin(t *testing.T) {
	err := New(Identity, CodePinMismatch, "challenge", "another key")
	err.Server = &Server{PresentedPin: [32]byte{0xab, 0xcd}}
	if !strings.Contains(err.Error(), "(presented pin abcd00") {
		t.Errorf("%v", err)
	}
}

func TestKindNames(t *testing.T) {
	seen := map[string]bool{}
	for kind := Kind(0); kind <= Identity; kind++ {
		seen[kind.String()] = true
	}
	if len(seen) != int(Identity)+1 {
		t.Errorf("names repeat: %v", seen)
	}
}
