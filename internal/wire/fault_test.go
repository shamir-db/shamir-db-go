package wire

import (
	"errors"
	"testing"

	"github.com/shamir-db/shamir-db-go/internal/msgpack"
)

func TestValidatorRegistryCoversGeneratedTables(t *testing.T) {
	if validatorRegistryError != nil {
		t.Fatalf("building validator registry: %v", validatorRegistryError)
	}
	for name := range tables {
		if _, ok := validatorRegistry[name]; !ok {
			t.Errorf("generated schema %q has no validator owner", name)
		}
		if validatorOwners[name] == "" {
			t.Errorf("generated schema %q has no recorded owner", name)
		}
	}
	for _, name := range []string{"RequestEnvelope", "ResponseEnvelope", "ErrorEnvelope", "PushEnvelope", "ReplyTypeId", "SubscriptionResultValue"} {
		if _, ok := validatorRegistry[name]; !ok {
			t.Errorf("supplemental validator %q is missing", name)
		}
	}
}

func TestBuildValidatorRegistryRejectsDuplicatesAndAddsMissingGenerated(t *testing.T) {
	validate := func(any, func(string, any) error, int) error { return nil }
	generated := map[string]schema{"GeneratedOnly": {}}
	registry, owners, err := buildValidatorRegistry(generated, []validatorRegistration{{
		name: "Supplemental", owner: "test", validate: validate,
	}})
	if err != nil {
		t.Fatalf("buildValidatorRegistry() error = %v", err)
	}
	if _, ok := registry["GeneratedOnly"]; !ok || owners["GeneratedOnly"] != "generated" {
		t.Fatalf("missing generated schema was not registered: registry=%v owners=%v", registry, owners)
	}
	if _, ok := registry["Supplemental"]; !ok || owners["Supplemental"] != "test" {
		t.Fatalf("supplemental name was not registered: registry=%v owners=%v", registry, owners)
	}

	_, _, err = buildValidatorRegistry(generated, []validatorRegistration{
		{name: "Duplicate", owner: "first", validate: validate},
		{name: "Duplicate", owner: "second", validate: validate},
	})
	if err == nil {
		t.Fatal("buildValidatorRegistry() accepted duplicate validator names")
	}
}

func TestValidateFault(t *testing.T) {
	known := msgpack.Map{{Key: uint64(0), Value: uint64(10)}}
	unknownLeafMember := msgpack.Map{{Key: uint64(0), Value: uint64(6)}, {Key: uint64(11), Value: "later"}}
	unknownLeafCode := msgpack.Map{{Key: uint64(0), Value: uint64(114)}, {Key: uint64(11), Value: "later"}}
	futureRoot := msgpack.Map{{Key: uint64(0), Value: uint64(114)}, {Key: uint64(2), Value: "ignored"}, {Key: uint64(11), Value: "later"}}
	tests := []struct {
		name    string
		payload any
		wantErr bool
	}{
		{"known-code", known, false},
		{"unknown-code-and-member", futureRoot, false},
		{"future-code-skips-malformed-known-members", msgpack.Map{{Key: uint64(0), Value: uint64(114)}, {Key: uint64(10), Value: uint64(1)}}, false},
		{"unknown-leaf-member-is-skipped", msgpack.Map{{Key: uint64(0), Value: uint64(10)}, {Key: uint64(10), Value: []any{unknownLeafMember}}}, false},
		{"unknown-leaf-code-is-skipped", msgpack.Map{{Key: uint64(0), Value: uint64(10)}, {Key: uint64(10), Value: []any{unknownLeafCode}}}, false},
		{"missing-code", msgpack.Map{}, true},
		{"non-map", uint64(10), true},
		{"named-member", msgpack.Map{{Key: "code", Value: uint64(10)}}, true},
		{"signed-member", msgpack.Map{{Key: int64(0), Value: uint64(10)}}, true},
		{"signed-code", msgpack.Map{{Key: uint64(0), Value: int64(10)}}, true},
		{"duplicate-code", msgpack.Map{{Key: uint64(0), Value: uint64(10)}, {Key: uint64(0), Value: uint64(6)}}, true},
		{"reserved-member", msgpack.Map{{Key: uint64(0), Value: uint64(10)}, {Key: uint64(1), Value: nil}}, true},
		{"known-member-wrong-type", msgpack.Map{{Key: uint64(0), Value: uint64(10)}, {Key: uint64(5), Value: "row"}}, true},
		{"path-without-repo", msgpack.Map{{Key: uint64(0), Value: uint64(6)}, {Key: uint64(3), Value: []any{uint64(1)}}}, true},
		{"path-with-nil-repo", msgpack.Map{{Key: uint64(0), Value: uint64(6)}, {Key: uint64(2), Value: nil}, {Key: uint64(3), Value: []any{uint64(1)}}}, true},
		{"valid-path", msgpack.Map{{Key: uint64(0), Value: uint64(6)}, {Key: uint64(2), Value: uint64(7)}, {Key: uint64(3), Value: []any{uint64(1), uint64(2)}}}, false},
		{"empty-path", msgpack.Map{{Key: uint64(0), Value: uint64(6)}, {Key: uint64(2), Value: uint64(7)}, {Key: uint64(3), Value: []any{}}}, true},
		{"path-zero-id", msgpack.Map{{Key: uint64(0), Value: uint64(6)}, {Key: uint64(2), Value: uint64(7)}, {Key: uint64(3), Value: []any{uint64(0)}}}, true},
		{"faults-non-array", msgpack.Map{{Key: uint64(0), Value: uint64(10)}, {Key: uint64(10), Value: uint64(1)}}, true},
		{"faults-empty", msgpack.Map{{Key: uint64(0), Value: uint64(10)}, {Key: uint64(10), Value: []any{}}}, true},
		{"faults-too-many", msgpack.Map{{Key: uint64(0), Value: uint64(10)}, {Key: uint64(10), Value: make([]any, maxLeafFaults+1)}}, true},
		{"nested-faults", msgpack.Map{{Key: uint64(0), Value: uint64(10)}, {Key: uint64(10), Value: []any{msgpack.Map{{Key: uint64(0), Value: uint64(6)}, {Key: uint64(10), Value: []any{known}}}}}}, true},
		{"known-leaf", msgpack.Map{{Key: uint64(0), Value: uint64(10)}, {Key: uint64(10), Value: []any{known}}}, false},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			err := validateFault(test.payload)
			if (err != nil) != test.wantErr {
				t.Fatalf("validateFault() error = %v, wantErr %v", err, test.wantErr)
			}
		})
	}
}

func TestValidateStrictFault(t *testing.T) {
	tests := []struct {
		name    string
		payload any
		wantErr bool
	}{
		{"known-code", msgpack.Map{{Key: uint64(0), Value: uint64(10)}}, false},
		{"known-leaf", msgpack.Map{{Key: uint64(0), Value: uint64(10)}, {Key: uint64(10), Value: []any{msgpack.Map{{Key: uint64(0), Value: uint64(6)}}}}}, false},
		{"unknown-code", msgpack.Map{{Key: uint64(0), Value: uint64(114)}}, true},
		{"unknown-member", msgpack.Map{{Key: uint64(0), Value: uint64(10)}, {Key: uint64(11), Value: "later"}}, true},
		{"unknown-leaf-member", msgpack.Map{{Key: uint64(0), Value: uint64(10)}, {Key: uint64(10), Value: []any{msgpack.Map{{Key: uint64(0), Value: uint64(6)}, {Key: uint64(11), Value: nil}}}}}, true},
		{"unknown-leaf-code", msgpack.Map{{Key: uint64(0), Value: uint64(10)}, {Key: uint64(10), Value: []any{msgpack.Map{{Key: uint64(0), Value: uint64(114)}}}}}, true},
		{"nested-leaf-faults", msgpack.Map{{Key: uint64(0), Value: uint64(10)}, {Key: uint64(10), Value: []any{msgpack.Map{{Key: uint64(0), Value: uint64(6)}, {Key: uint64(10), Value: []any{msgpack.Map{{Key: uint64(0), Value: uint64(6)}}}}}}}}, true},
		{"too-many-leaves", msgpack.Map{{Key: uint64(0), Value: uint64(10)}, {Key: uint64(10), Value: make([]any, maxLeafFaults+1)}}, true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			err := validateStrictFault(test.payload)
			if (err != nil) != test.wantErr {
				t.Fatalf("validateStrictFault() error = %v, wantErr %v", err, test.wantErr)
			}
		})
	}
}

func TestInterpretUnknownFault(t *testing.T) {
	payload := msgpack.Map{
		{Key: uint64(0), Value: uint64(114)},
		{Key: uint64(11), Value: "later"},
	}
	err := InterpretFault(payload)
	var fault *FaultError
	if !errors.As(err, &fault) {
		t.Fatalf("InterpretFault() = %T %v; errors.As did not find *FaultError", err, err)
	}
	if fault.Code != 114 || !fault.Unknown {
		t.Fatalf("fault identity = code %d, unknown %v; want code 114, unknown", fault.Code, fault.Unknown)
	}
	if fault.Retryable {
		t.Fatal("unknown fault must not be retryable")
	}
	if !fault.WriteOutcomeUnknown {
		t.Fatal("unknown fault must report write outcome unknown")
	}
	if got := fault.Error(); got != "unknown_fault(114)" {
		t.Fatalf("fault error string = %q, want %q", got, "unknown_fault(114)")
	}
}

func TestInterpretKnownFault(t *testing.T) {
	err := InterpretFault(msgpack.Map{{Key: uint64(0), Value: uint64(10)}})
	var fault *FaultError
	if !errors.As(err, &fault) {
		t.Fatalf("InterpretFault() = %T %v; errors.As did not find *FaultError", err, err)
	}
	if fault.Code != 10 || fault.Unknown || fault.Retryable || fault.WriteOutcomeUnknown {
		t.Fatalf("known fault interpretation = %#v", fault)
	}
}

func TestInterpretFaultRejectsInvalidPayload(t *testing.T) {
	if err := InterpretFault(msgpack.Map{{Key: uint64(0), Value: "internal"}}); err == nil {
		t.Fatal("InterpretFault accepted a nonnumeric fault code")
	}
}
