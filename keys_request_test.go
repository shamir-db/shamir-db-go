package shamir

import (
	"bytes"
	"crypto/ed25519"
	"testing"

	"github.com/shamir-db/shamir-db-go/admin"
	"github.com/shamir-db/shamir-db-go/internal/named"
	"github.com/shamir-db/shamir-db-go/tests/wire/vectors"
)

func TestAuthKeyEnrollmentRequestsUseProductionBuilders(t *testing.T) {
	rows, err := vectors.Read("testdata/contract/docs/guide-docs/client-server-protocol-spec/named_vectors.json")
	if err != nil {
		t.Fatal(err)
	}
	public := make([]byte, ed25519.PublicKeySize)
	for i := range public {
		public[i] = byte(i + 1)
	}
	signature := make([]byte, ed25519.SignatureSize)
	for i := range signature {
		signature[i] = byte(i + 1)
	}

	for _, test := range []struct {
		name   string
		option []admin.KeyOption
		user   any
	}{
		{name: "caller"},
		{name: "for_user", option: []admin.KeyOption{admin.ForUser("alice")}, user: "alice"},
	} {
		t.Run(test.name, func(t *testing.T) {
			begin, err := authKeyEnrollmentRequest(public, "laptop", test.option)
			if err != nil {
				t.Fatal(err)
			}
			want := map[string]any{
				"op": "begin_auth_key_enrollment", "for_user": test.user, "algorithm": "ed25519",
				"public_key": public, "label": "laptop",
			}
			for member, expected := range want {
				if got := begin.Get(member); !sameRequestMember(got, expected) {
					t.Errorf("begin %s = %#v, want %#v", member, got, expected)
				}
			}
			if test.name == "for_user" {
				wantRequestVector(t, begin, rows, "begin_auth_key_enrollment")
			}
			add, err := authKeyAddRequest("challenge-7", public, signature, test.option)
			if err != nil {
				t.Fatal(err)
			}
			want = map[string]any{
				"op": "add_auth_key", "for_user": test.user, "challenge_id": "challenge-7",
				"public_key": public, "signature": signature,
			}
			for member, expected := range want {
				if got := add.Get(member); !sameRequestMember(got, expected) {
					t.Errorf("add %s = %#v, want %#v", member, got, expected)
				}
			}
			if test.name == "caller" {
				wantRequestVector(t, add, rows, "add_auth_key")
			}
		})
	}
}

func wantRequestVector(t *testing.T, request *named.Request, rows []vectors.Request, name string) {
	t.Helper()
	var expected []byte
	for _, row := range rows {
		if row.Name == name {
			expected = row.Body
			break
		}
	}
	if expected == nil {
		t.Fatalf("vector row %q was not found", name)
	}
	got, err := request.Encode(named.Names{})
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got.Body, expected) {
		t.Errorf("encoded request = %x, vector %q has %x", got.Body, name, expected)
	}
}

func sameRequestMember(got, want any) bool {
	if wantBytes, ok := want.([]byte); ok {
		gotBytes, isBytes := got.([]byte)
		return isBytes && bytes.Equal(gotBytes, wantBytes)
	}
	return got == want
}
