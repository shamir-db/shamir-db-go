package session_test

import (
	"bytes"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/shamir-db/shamir-db-go/internal/session/credential"
	"github.com/shamir-db/shamir-db-go/internal/session/crypto"
	"github.com/shamir-db/shamir-db-go/internal/session/frame"
	"github.com/shamir-db/shamir-db-go/internal/session/login"
)

// secretForms are the ways a byte string could show up in a text.
func secretForms(b []byte) []string {
	forms := []string{
		string(b), hex.EncodeToString(b), strings.ToUpper(hex.EncodeToString(b)), base64.StdEncoding.EncodeToString(b),
		base64.RawURLEncoding.EncodeToString(b), strings.Trim(fmt.Sprint(b), "[]"),
	}
	// %t does not fit bytes and prints them all the same.
	for _, verb := range "qt" {
		forms = append(forms, strings.Trim(fmt.Sprintf("%"+string(verb), b), `"[]`))
	}
	return forms
}

func mustNotShow(t *testing.T, what string, secrets map[string][]byte, texts ...string) {
	t.Helper()
	for name, b := range secrets {
		if len(b) == 0 {
			t.Fatalf("the test lost the secret %q", name)
		}
		for _, form := range secretForms(b) {
			for _, text := range texts {
				if strings.Contains(text, form) {
					t.Errorf("%s shows the %s", what, name)
				}
			}
		}
	}
}

// printed returns every usual print of a value.
func printed(v any) []string {
	encoded, _ := json.Marshal(v)
	return []string{
		fmt.Sprint(v), fmt.Sprintf("%v", v), fmt.Sprintf("%+v", v), fmt.Sprintf("%#v", v), fmt.Sprintf("%s", v), fmt.Sprintf("%x", v),
		fmt.Sprintf("%d", v), fmt.Sprintf("%q", v), fmt.Sprintf("%t", v), string(encoded),
	}
}

func TestNothingPrintsASecret(t *testing.T) {
	s := newServer(t)
	c := s.passwordConfig()
	h, err := s.passwordLogin(c)
	if err != nil {
		t.Fatal(err)
	}
	session := h.Session()
	state := stateOf(t, session)
	key := loginKey(t, 0x42)
	seed := fill(0x42)
	secrets := map[string][]byte{
		"password": []byte(testPassword), "client key": s.keys.Client.Bytes(), "server key": s.keys.Server.Bytes(), "stored key": s.keys.Stored.Bytes(),
		"session key": s.proveMAC.Bytes(), "handle": s.grant.Handle.Bytes(), "generation nonce": s.grant.GenerationNonce.Bytes(),
		"connection nonce": s.grant.ConnectionNonce.Bytes(), "identity": s.grant.Identity.Bytes(), "login key": seed[:], "exporter": s.binding.Exporter.Bytes(),
	}
	// The values are held as a program would hold them: in fields without an export too.
	type program struct {
		Session *login.Session
		state   *login.ResumeState
		config  login.PasswordConfig
		grant   frame.Grant
		keys    crypto.PasswordKeys
		key     credential.Ed25519
	}
	values := map[string]any{
		"the handshake": h, "the session": session, "the session itself": struct{ *login.Session }{session}, "the resume state": state,
		"the configuration": c, "the resume configuration": s.resumeConfig(state), "the login key": key, "the login key itself": *key, "the grant": s.grant,
		"the keys of the password": *s.keys, "the reconnect request": frame.ReconnectRequest{Handle: s.grant.Handle, Exporter: s.binding.Exporter},
		"the binding": s.binding, "a program": program{session, state, c, s.grant, *s.keys, *key},
		"a pointer to a program": &program{session, state, c, s.grant, *s.keys, *key},
	}
	for what, value := range values {
		mustNotShow(t, what, secrets, printed(value)...)
	}
}

// TestNoErrorShowsASecret collects the errors of failed exchanges.
func TestNoErrorShowsASecret(t *testing.T) {
	secrets := map[string][]byte{"password": []byte(testPassword)}
	keys, err := accountKeys()
	if err != nil {
		t.Fatal(err)
	}
	for name, key := range map[string]crypto.Secret{"client key": keys.Client, "server key": keys.Server, "stored key": keys.Stored} {
		secrets[name] = key.Bytes()
	}
	for name, first := range map[string]byte{"identity": 0x64, "handle": 0x81, "generation nonce": 0x91, "connection nonce": 0xa1, "exporter": 0x5a} {
		b := fill(first)
		secrets[name] = bytes.Clone(b[:])
	}

	var texts []string
	collect := func(err error) {
		t.Helper()
		if err == nil {
			t.Error("an altered frame was accepted")
			return
		}
		texts = append(texts, printed(err)...)
	}
	for step, elements := range map[string]int{"challenge": 8, "auth_ok": 5, "activation": 4, "activation grant": 1} {
		for element := range elements {
			if step == "activation" && element == 1 || step == "activation" && element == 2 {
				// The challenge and its end are not signed: the server would refuse the answer.
				continue
			}
			s := newServer(t)
			s.alter[step] = flip(element)
			_, err := s.passwordLogin(s.passwordConfig())
			collect(err)
		}
	}
	for step, elements := range map[string]int{"key challenge": 7, "key grant": 13} {
		for element := range elements {
			s := newServer(t)
			s.alter[step] = flip(element)
			_, err := s.keyLogin(s.keyConfig())
			collect(err)
		}
	}
	for element := range 8 {
		s, session := loggedIn(t)
		s.alter["reconnect challenge"] = flip(element)
		_, err := s.resume(s.resumeConfig(stateOf(t, session)), nil)
		collect(err)
	}
	mustNotShow(t, "an error", secrets, texts...)
}
