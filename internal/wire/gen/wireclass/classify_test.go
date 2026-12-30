package wireclass_test

import (
	"errors"
	"testing"

	"github.com/shamir-db/shamir-db-go/internal/msgpack"
	"github.com/shamir-db/shamir-db-go/internal/wire/gen/wireclass"
)

func TestClassifyErrorMapsIdentifierAndShapeFailures(t *testing.T) {
	body, err := msgpack.Encode(msgpack.Map{{Key: uint64(3), Value: nil}})
	if err != nil {
		t.Fatal(err)
	}
	if got := wireclass.ClassifyError("Example", body, errors.New("wire: unknown Example variant 3")); got != "invalid-identifier" {
		t.Fatalf("identifier class = %q", got)
	}

	body, err = msgpack.Encode(uint64(1))
	if err != nil {
		t.Fatal(err)
	}
	if got := wireclass.ClassifyError("Example", body, errors.New("wire: Example variant 1 requires a payload")); got != "invalid-shape" {
		t.Fatalf("shape class = %q", got)
	}
}

func TestClassifyErrorMapsMultipleEntriesAndDecode(t *testing.T) {
	body, err := msgpack.Encode(msgpack.Map{{Key: uint64(0), Value: nil}, {Key: uint64(1), Value: nil}})
	if err != nil {
		t.Fatal(err)
	}
	if got := wireclass.ClassifyError("Example", body, errors.New("readwire: Example enum must have exactly one entry")); got != "multiple-entries" {
		t.Fatalf("multiple-entry class = %q", got)
	}

	body, err = msgpack.Encode(uint64(0))
	if err != nil {
		t.Fatal(err)
	}
	if got := wireclass.ClassifyError("Example", body, errors.New("readwire: ordinary type mismatch")); got != "decode" {
		t.Fatalf("decode class = %q", got)
	}
}

func TestClassifyErrorLeavesUnhandledAndRecursionUnclassified(t *testing.T) {
	if got := wireclass.ClassifyError("Example", nil, errors.New("wire: no decoder for family/type")); got != "" {
		t.Fatalf("unhandled type classified as %q", got)
	}
	if got := wireclass.ClassifyError("Example", nil, errors.New("wire: nesting limit exceeded")); got != "" {
		t.Fatalf("recursion error classified as %q", got)
	}
	if got := wireclass.ClassifyError("Example", nil, errors.New("msgpack: nesting depth exceeds limit")); got != "" {
		t.Fatalf("MessagePack recursion error classified as %q", got)
	}
	if got := wireclass.ClassifyError("", nil, errors.New("wire: unknown variant")); got != "" {
		t.Fatalf("empty type classified as %q", got)
	}
}
