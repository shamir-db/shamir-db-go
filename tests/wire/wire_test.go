package wire_test

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/shamir-db/shamir-db-go/internal/msgpack"
	"github.com/shamir-db/shamir-db-go/internal/schema"
	"github.com/shamir-db/shamir-db-go/internal/wire"
)

const (
	contract           = "../../testdata/contract/"
	numericVectorsPath = contract + "crates/query/shamir-query-types/src/wire/tests/wire_dictionary/vectors/numeric_vectors.json"
	futureRepliesPath  = contract + "docs/guide-docs/client-server-protocol-spec/future-replies.txt"
	nodeRequestsPath   = contract + "crates/client/shamir-client-node/src/tests/golden/requests.txt"
	nodeRepliesPath    = contract + "crates/client/shamir-client-node/src/tests/golden/replies.txt"
)

type numericVector struct {
	Name         string `json:"name"`
	Family       string `json:"family"`
	Type         string `json:"type"`
	Kind         string `json:"kind"`
	Hex          string `json:"hex"`
	CanonicalHex string `json:"canonicalHex"`
}

// typeName leaves out the module path of the vector file: `serde_bytes::ByteBuf`.
func (vector numericVector) typeName() string {
	return vector.Type[strings.LastIndexByte(vector.Type, ':')+1:]
}

func readFile(t testing.TB, name string) []byte {
	t.Helper()
	body, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	return body
}

func unhex(t testing.TB, text string) []byte {
	t.Helper()
	body, err := hex.DecodeString(text)
	if err != nil {
		t.Fatal(err)
	}
	return body
}

func numericVectors(t testing.TB) []numericVector {
	t.Helper()
	var vectors []numericVector
	if err := json.Unmarshal(readFile(t, numericVectorsPath), &vectors); err != nil {
		t.Fatal(err)
	}
	return vectors
}

// rows are the lines of a file of the contract that are no comments, in columns.
func rows(t testing.TB, path string, columns int) [][]string {
	t.Helper()
	var found [][]string
	for number, line := range strings.Split(string(readFile(t, path)), "\n") {
		if line = strings.TrimSpace(line); line == "" || line[0] == '#' {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) != columns {
			t.Fatalf("%s:%d: %d columns, want %d", path, number+1, len(fields), columns)
		}
		found = append(found, fields)
	}
	if len(found) == 0 {
		t.Fatalf("%s has no rows", path)
	}
	return found
}

// The class of a refusal in the vectors is that of the Rust decoder and no contract: a
// refused row has to be refused, by a validator that exists.
func TestNumericVectors(t *testing.T) {
	accepted, refused := 0, 0
	for _, vector := range numericVectors(t) {
		t.Run(vector.Family+"/"+vector.Name, func(t *testing.T) {
			decoded, err := wire.DecodeType(vector.typeName(), unhex(t, vector.Hex))
			if errors.Is(err, wire.ErrNoValidator) {
				t.Fatal(err)
			}
			switch vector.Kind {
			case "accept":
				accepted++
				if err != nil {
					t.Fatalf("%s is refused: %v", vector.Type, err)
				}
				want := vector.CanonicalHex
				if want == "" {
					want = vector.Hex
				}
				if encoded, err := msgpack.Encode(decoded); err != nil || hex.EncodeToString(encoded) != want {
					t.Fatalf("%s became %x, %v, want %s", vector.Type, encoded, err, want)
				}
			case "reject":
				refused++
				if err == nil {
					t.Fatalf("%s is accepted: %s", vector.Type, vector.Hex)
				}
			default:
				t.Fatalf("a row of the kind %q", vector.Kind)
			}
		})
	}
	if accepted < 300 || refused < 300 {
		t.Errorf("only %d rows were accepted and %d refused", accepted, refused)
	}
}

func TestFutureErrorReplies(t *testing.T) {
	for _, row := range rows(t, futureRepliesPath, 3) {
		t.Run(row[0], func(t *testing.T) {
			decoded, err := wire.DecodeResponse(unhex(t, row[1]))
			if err != nil {
				t.Fatal(err)
			}
			reply, ok := decoded.(msgpack.Map)
			if !ok || len(reply) != 1 {
				t.Fatalf("no error reply: %v", decoded)
			}
			var fault *wire.FaultError
			if err := wire.InterpretFault(reply[0].Value); !errors.As(err, &fault) {
				t.Fatalf("no fault: %v", err)
			}
			if isNew := strings.HasPrefix(row[2], "unknown_fault("); fault.Label != row[2] || fault.Unknown != isNew || isNew && !fault.WriteOutcomeUnknown {
				t.Errorf("got %+v, want %s", fault, row[2])
			}
		})
	}
}

// The bodies that the binding for Node sends and gets.
func TestNodeCapturedRequestsAndReplies(t *testing.T) {
	batches := map[string]bool{"mk": true, "t": true, "dump": true, "touch": true, "w": true, "r": true}
	for _, row := range rows(t, nodeRequestsPath, 2) {
		t.Run("request/"+row[0], func(t *testing.T) {
			typeName, encode := "DbRequest", wire.EncodeRequest
			if batches[row[0]] {
				typeName, encode = "BatchRequest", wire.EncodeBatchRequest
			}
			decoded, err := wire.DecodeType(typeName, unhex(t, row[1]))
			if err != nil {
				t.Fatal(err)
			}
			if encoded, err := encode(decoded); err != nil || hex.EncodeToString(encoded) != row[1] {
				t.Errorf("became %x, %v, want %s", encoded, err, row[1])
			}
		})
	}
	for _, row := range rows(t, nodeRepliesPath, 2) {
		t.Run("reply/"+row[0], func(t *testing.T) {
			decoded, err := wire.DecodeResponse(unhex(t, row[1]))
			if err != nil {
				t.Fatal(err)
			}
			if encoded, err := msgpack.Encode(decoded); err != nil || hex.EncodeToString(encoded) != row[1] {
				t.Errorf("became %x, %v, want %s", encoded, err, row[1])
			}
		})
	}
}

func TestSubscriptionBodies(t *testing.T) {
	for name, test := range map[string]struct {
		decode func([]byte) (any, error)
		body   string
		wrong  string
	}{
		"push":   {wire.DecodePush, "83000301010201", "830003010102a0"},
		"data":   {wire.DecodeSubscriptionData, "81008500a174010002a16b04010501", "81008600a174010102a16b03c004010501"},
		"result": {wire.DecodeSubscriptionResultValue, "810a8200c30101", "810a8200c20101"},
	} {
		body := unhex(t, test.body)
		decoded, err := test.decode(body)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if encoded, err := msgpack.Encode(decoded); err != nil || !bytes.Equal(encoded, body) {
			t.Errorf("%s: %x became %x, %v", name, body, encoded, err)
		}
		if _, err := test.decode(unhex(t, test.wrong)); err == nil {
			t.Errorf("%s: a wrong body was accepted", name)
		}
	}
}

// A Reader remembers the members of a newer server, each once and not without end, and
// leaves a stored row decoded.
func TestReaderOfAReply(t *testing.T) {
	entry := func(number int, value any) msgpack.Entry { return msgpack.Entry{Key: uint64(number), Value: value} }
	row := msgpack.Map{entry(22, msgpack.Map{entry(0, []byte{0x81, 0xc4, 1, 1, 5}), entry(9, true)})}
	result := msgpack.Map{entry(1, []any{row, row}), entry(77, true)}
	var reader wire.Reader
	read, err := reader.Read("QueryResult", result)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := reader.Passed(), []string{"QueryRecord 9", "QueryResult 77"}; !slices.Equal(got, want) {
		t.Errorf("passed over %q, want %q", got, want)
	}
	stored := msgpack.Packed{Value: msgpack.Map{{Key: []byte{1}, Value: uint64(5)}}}
	record := msgpack.Map{entry(22, msgpack.Map{entry(0, stored)})}
	if want := (msgpack.Map{entry(1, []any{record, record})}); !reflect.DeepEqual(read, want) {
		t.Errorf("got %v, want %v", read, want)
	}
	// Whoever asks for the names once more gets the same.
	if again, err := reader.Read("QueryResult", read); err != nil || !reflect.DeepEqual(again, read) {
		t.Errorf("a second time: %v, %v", again, err)
	}
	newer := msgpack.Map{entry(1, []any{})}
	for number := range 100 {
		newer = append(newer, entry(100+number, true))
	}
	if _, err := reader.Read("QueryResult", newer); err != nil || len(reader.Passed()) != 32 {
		t.Errorf("%d members were remembered, %v", len(reader.Passed()), err)
	}
	if _, err := reader.Read("QueryResult", msgpack.Map{}); err == nil {
		t.Error("a result without its records was accepted")
	}
}

// The operations of a migration have the numbers of the canonical tags, from 1 on.
func TestKindsOfMigrationOperations(t *testing.T) {
	tables, err := schema.Load()
	if err != nil {
		t.Fatal(err)
	}
	kinds := tables.Type("SchemaMigrationOperationKind")
	for number, want := range map[uint64]string{1: "create_table", 2: "drop_table", 13: "check_function", 19: "unbind_validator"} {
		if kind := kinds.VariantAt(number); kind == nil || kind.Name != want {
			t.Errorf("the kind %d is %+v, want %s", number, kind, want)
		}
		if _, err := wire.ReadTree("SchemaMigrationOperationKind", number); err != nil {
			t.Error(err)
		}
	}
	for _, number := range []uint64{0, 20} {
		if _, err := wire.ReadTree("SchemaMigrationOperationKind", number); err == nil {
			t.Errorf("the kind %d was accepted", number)
		}
	}
}

func FuzzReply(f *testing.F) {
	for _, vector := range numericVectors(f) {
		if vector.Type == "DbResponse" {
			f.Add(unhex(f, vector.Hex))
		}
	}
	for _, row := range rows(f, futureRepliesPath, 3) {
		f.Add(unhex(f, row[1]))
	}
	for _, row := range rows(f, nodeRepliesPath, 2) {
		f.Add(unhex(f, row[1]))
	}
	for _, seed := range []string{"80", "8163c0", "00ff", "8100c0", "810e82000a0b01", "810e8200060a928100708200060b01"} {
		f.Add(unhex(f, seed))
	}
	f.Fuzz(func(t *testing.T, body []byte) {
		decoded, err := wire.DecodeResponse(body)
		if err != nil {
			return
		}
		encoded, err := msgpack.Encode(decoded)
		if err != nil {
			t.Fatalf("an accepted reply cannot be written: %v", err)
		}
		again, err := wire.DecodeResponse(encoded)
		if err != nil {
			t.Fatalf("%x is refused after a round trip: %v", encoded, err)
		}
		if second, err := msgpack.Encode(again); err != nil || !bytes.Equal(second, encoded) {
			t.Fatalf("%x became %x, %v", encoded, second, err)
		}
	})
}
