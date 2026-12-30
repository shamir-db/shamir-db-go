package subscription

import (
	"encoding/hex"
	"testing"

	"github.com/shamir-db/shamir-db-go/internal/msgpack"
)

func init() {
	SetKnownFaultCode(func(code uint64) bool { return code == 10 || code == 200 })
}

func decoded(t *testing.T, tree any) any {
	t.Helper()
	data, err := msgpack.Encode(tree)
	if err != nil {
		t.Fatal(err)
	}
	value, err := msgpack.Decode(data)
	if err != nil {
		t.Fatal(err)
	}
	return value
}

func decodedHex(t *testing.T, wireHex string) any {
	t.Helper()
	body, err := hex.DecodeString(wireHex)
	if err != nil {
		t.Fatal(err)
	}
	value, err := msgpack.Decode(body)
	if err != nil {
		t.Fatal(err)
	}
	return value
}

func TestValidateSubscriptionRoots(t *testing.T) {
	tests := []struct {
		name string
		tree any
	}{
		{"SubscriptionPush", msgpack.Map{{Key: uint64(0), Value: uint64(0)}, {Key: uint64(1), Value: uint64(4)}, {Key: uint64(2), Value: uint64(9)}, {Key: uint64(3), Value: []byte{1, 2, 3}}}},
		{"SubscriptionPush", msgpack.Map{{Key: uint64(0), Value: uint64(1)}, {Key: uint64(1), Value: uint64(4)}, {Key: uint64(2), Value: uint64(10)}, {Key: uint64(4), Value: uint64(50)}}},
		{"SubscriptionData", decodedHex(t, "81008600a57573657273010002a16b032a04070500")},
		{"SubscriptionData", decodedHex(t, "81018500a57573657273010102a16b03090400")},
		{"SubscriptionData", decodedHex(t, "8102840007018002900405")},
		{"SubscriptionData", decodedHex(t, "8103810081000a")},
		{"SubscriptionResultValue", msgpack.Map{{Key: uint64(9), Value: msgpack.Map{{Key: uint64(0), Value: true}, {Key: uint64(1), Value: uint64(2)}, {Key: uint64(2), Value: uint64(7)}}}}},
		{"SubscriptionResultValue", msgpack.Map{{Key: uint64(10), Value: msgpack.Map{{Key: uint64(0), Value: true}, {Key: uint64(1), Value: ^uint64(0)}}}}},
		{"SubscriptionRecord", msgpack.Map{{Key: uint64(0), Value: "users"}, {Key: uint64(1), Value: uint64(0)}, {Key: uint64(2), Value: "key"}, {Key: uint64(3), Value: nil}, {Key: uint64(4), Value: uint64(42)}, {Key: uint64(5), Value: uint64(0)}}},
		{"SubscriptionKeyRecord", msgpack.Map{{Key: uint64(0), Value: "users"}, {Key: uint64(1), Value: uint64(1)}, {Key: uint64(2), Value: "key"}, {Key: uint64(3), Value: uint64(42)}, {Key: uint64(4), Value: uint64(0)}}},
		{"ReactiveError", msgpack.Map{{Key: uint64(0), Value: msgpack.Map{{Key: uint64(0), Value: uint64(10)}}}}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if err := Validate(test.name, decoded(t, test.tree)); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestValidateRejectsMalformedSubscriptionDataRustVectors(t *testing.T) {
	tests := []struct {
		name    string
		wireHex string
	}{
		{"unknown-tag", "81098200c30101"},
		{"keys-bad-incarnation", "81018600a57573657273010102a16b0309040500"},
		{"missing-source-ordinal", "81008500a57573657273010002a16b032a0407"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if err := Validate("SubscriptionData", decodedHex(t, test.wireHex)); err == nil {
				t.Fatal("Validate accepted malformed Rust vector")
			}
		})
	}
}

func TestSetKnownFaultCodeOverridesNumericRange(t *testing.T) {
	for _, test := range []struct {
		code    uint64
		wantErr bool
	}{
		{code: 200},
		{code: 111, wantErr: true},
	} {
		tree := msgpack.Map{{
			Key: uint64(3),
			Value: msgpack.Map{{
				Key:   uint64(0),
				Value: msgpack.Map{{Key: uint64(0), Value: test.code}},
			}},
		}}
		err := Validate("SubscriptionData", decoded(t, tree))
		if (err != nil) != test.wantErr {
			t.Errorf("Validate() with fault code %d error = %v, wantErr %v", test.code, err, test.wantErr)
		}
	}
}

func TestValidateRejectsMalformedSubscriptionTrees(t *testing.T) {
	tests := []struct {
		name string
		tree any
	}{
		{"SubscriptionPush", msgpack.Map{{Key: uint64(0), Value: uint64(3)}, {Key: uint64(1), Value: uint64(1)}, {Key: uint64(1), Value: uint64(2)}, {Key: uint64(2), Value: uint64(3)}}},
		{"SubscriptionPush", msgpack.Map{{Key: uint64(0), Value: uint64(0)}, {Key: uint64(1), Value: uint64(1)}, {Key: uint64(2), Value: uint64(2)}, {Key: uint64(3), Value: []any{uint64(1)}}}},
		{"SubscriptionResultValue", msgpack.Map{{Key: uint64(3), Value: msgpack.Map{}}}},
		{"SubscriptionResultValue", msgpack.Map{{Key: uint64(9), Value: msgpack.Map{{Key: uint64(0), Value: false}, {Key: uint64(1), Value: uint64(1)}, {Key: uint64(2), Value: uint64(7)}}}}},
		{"SubscriptionRecord", msgpack.Map{{Key: int64(0), Value: "users"}, {Key: uint64(1), Value: uint64(0)}, {Key: uint64(2), Value: "key"}, {Key: uint64(4), Value: uint64(42)}, {Key: uint64(5), Value: uint64(0)}}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if err := Validate(test.name, test.tree); err == nil {
				t.Fatal("Validate accepted malformed tree")
			}
		})
	}
}

func TestValidateSubscriptionRecordRejectsExtensions(t *testing.T) {
	tree := msgpack.Map{{
		Key: uint64(0),
		Value: msgpack.Map{
			{Key: uint64(0), Value: "users"},
			{Key: uint64(1), Value: uint64(0)},
			{Key: uint64(2), Value: msgpack.Ext{Type: 1, Data: []byte{0}}},
			{Key: uint64(4), Value: uint64(42)},
			{Key: uint64(5), Value: uint64(0)},
		},
	}}
	if err := Validate("SubscriptionData", tree); err == nil {
		t.Fatal("Validate accepted executable DVal extension")
	}
}

func TestValidateSubscriptionRejectsUnknownType(t *testing.T) {
	if err := Validate("SubscriptionGrant", nil); err == nil {
		t.Fatal("Validate accepted an unsupported type")
	}
}
