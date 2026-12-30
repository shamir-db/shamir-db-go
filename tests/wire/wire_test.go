package wire_test

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/shamir-db/shamir-db-go/internal/msgpack"
	"github.com/shamir-db/shamir-db-go/internal/wire"
)

const (
	numericVectorsPath = "../../testdata/contract/crates/query/shamir-query-types/src/wire/tests/wire_dictionary/vectors/numeric_vectors.json"
	futureRepliesPath  = "../../testdata/contract/docs/guide-docs/client-server-protocol-spec/future-replies.txt"
	nodeRequestsPath   = "../../testdata/contract/crates/client/shamir-client-node/src/tests/golden/requests.txt"
	nodeRepliesPath    = "../../testdata/contract/crates/client/shamir-client-node/src/tests/golden/replies.txt"
)

type numericVector struct {
	Name         string `json:"name"`
	Family       string `json:"family"`
	Type         string `json:"type"`
	Kind         string `json:"kind"`
	Hex          string `json:"hex"`
	CanonicalHex string `json:"canonicalHex"`
	Error        string `json:"error"`
	NilForm      bool   `json:"nilForm"`
}

type capturedBody struct {
	Name string
	Hex  string
	Body []byte
}

func readContractFile(t *testing.T, name string) []byte {
	t.Helper()
	body, err := os.ReadFile(filepath.Clean(name))
	if err != nil {
		t.Fatalf("read contract fixture %s: %v", name, err)
	}
	return body
}

func decodeHex(t *testing.T, name, text string) []byte {
	t.Helper()
	body, err := hex.DecodeString(text)
	if err != nil {
		t.Fatalf("%s has invalid hex: %v", name, err)
	}
	return body
}

func loadNumericVectors(t *testing.T) []numericVector {
	t.Helper()
	var vectors []numericVector
	if err := json.Unmarshal(readContractFile(t, numericVectorsPath), &vectors); err != nil {
		t.Fatalf("decode numeric vector JSON: %v", err)
	}
	return vectors
}

func loadCapturedBodies(t *testing.T, path string) []capturedBody {
	t.Helper()
	var bodies []capturedBody
	for lineNumber, line := range strings.Split(string(readContractFile(t, path)), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) != 2 {
			t.Fatalf("%s:%d: expected name and hex body, got %q", path, lineNumber+1, line)
		}
		bodies = append(bodies, capturedBody{
			Name: fields[0],
			Hex:  fields[1],
			Body: decodeHex(t, fields[0], fields[1]),
		})
	}
	if len(bodies) == 0 {
		t.Fatalf("%s has no captured bodies", path)
	}
	return bodies
}

func decodeResponse(body []byte) (any, error) {
	return wire.DecodeFamily("root", "DbResponse", body)
}

func encodeVectorTree(family, typeName string, decoded any) ([]byte, error) {
	if family == "root" && typeName == "DbRequest" {
		return wire.EncodeRequest(decoded)
	}
	return msgpack.Encode(decoded)
}

func TestNumericVectorsByFamily(t *testing.T) {
	vectors := loadNumericVectors(t)
	if len(vectors) == 0 {
		t.Fatal("numeric_vectors.json contains no vectors")
	}
	accepted, refused := 0, 0
	for _, vector := range vectors {
		vector := vector
		t.Run(vector.Family+"/"+vector.Name, func(t *testing.T) {
			body := decodeHex(t, vector.Name, vector.Hex)
			decoded, err := wire.DecodeFamily(vector.Family, vector.Type, body)

			switch vector.Kind {
			case "accept":
				accepted++
				if err != nil {
					if isUnhandledFamilyError(err) {
						t.Fatalf("family=%q row=%q type=%q expected=handled family got=unhandled family: %v", vector.Family, vector.Name, vector.Type, err)
					}
					t.Fatalf("family=%q row=%q type=%q expected=accept got=reject: %v", vector.Family, vector.Name, vector.Type, err)
				}
				encoded, encodeErr := encodeVectorTree(vector.Family, vector.Type, decoded)
				if encodeErr != nil {
					t.Fatalf("family=%q row=%q type=%q expected=encodable tree got=encode error: %v", vector.Family, vector.Name, vector.Type, encodeErr)
				}
				expectedHex := vector.Hex
				if vector.CanonicalHex != "" {
					expectedHex = vector.CanonicalHex
				}
				want := decodeHex(t, vector.Name+" expected canonical", expectedHex)
				if !bytes.Equal(encoded, want) {
					t.Fatalf("family=%q row=%q type=%q expected=%s got=%x", vector.Family, vector.Name, vector.Type, expectedHex, encoded)
				}
			case "reject":
				refused++
				if err == nil {
					t.Fatalf("family=%q row=%q type=%q expected=reject class=%q got=accept", vector.Family, vector.Name, vector.Type, vector.Error)
				}
				gotClass := wire.ClassifyError(vector.Type, body, err)
				if gotClass != vector.Error {
					t.Fatalf("family=%q row=%q type=%q expected=reject class=%q got=%q: %v", vector.Family, vector.Name, vector.Type, vector.Error, gotClass, err)
				}
			default:
				t.Fatalf("family=%q row=%q type=%q expected=accept or reject got=unknown kind %q", vector.Family, vector.Name, vector.Type, vector.Kind)
			}
		})
	}
	if accepted == 0 || refused == 0 {
		t.Fatalf("numeric vector coverage incomplete: accepted=%d refused=%d", accepted, refused)
	}
}

func isUnhandledFamilyError(err error) bool {
	return errors.Is(err, wire.ErrNoFamilyRunner)
}

func TestMissingFamilyRunnerFailsBeforeDecode(t *testing.T) {
	_, err := wire.DecodeFamily("no-runner", "UnknownType", []byte{0xc1})
	if !errors.Is(err, wire.ErrNoFamilyRunner) {
		t.Fatalf("expected explicit missing-family-runner error before malformed input decode, got %v", err)
	}
}

func TestFutureErrorReplies(t *testing.T) {
	for lineNumber, line := range strings.Split(string(readContractFile(t, futureRepliesPath)), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Split(line, "\t")
		if len(fields) != 3 {
			t.Fatalf("future-replies.txt:%d: expected three tab-separated fields", lineNumber+1)
		}
		name, replyHex, expectedCode := fields[0], fields[1], fields[2]
		t.Run(name, func(t *testing.T) {
			body := decodeHex(t, name, replyHex)
			decoded, err := decodeResponse(body)
			if err != nil {
				t.Fatalf("future error reply refused: %v", err)
			}
			code, ok := topLevelFaultCode(decoded)
			if !ok {
				t.Fatalf("future error reply has no numeric fault code in its error body: %#v", decoded)
			}
			want, err := expectedFaultCode(expectedCode)
			if err != nil {
				t.Fatal(err)
			}
			if code != want {
				t.Fatalf("fault code = %d, want %d (%s)", code, want, expectedCode)
			}
		})
	}
}

func topLevelFaultCode(value any) (uint64, bool) {
	root, ok := value.(msgpack.Map)
	if !ok {
		return 0, false
	}
	response, ok := mapLookup(root, uint64(14)) // DbResponse::Error
	if !ok {
		return 0, false
	}
	fault, ok := response.(msgpack.Map)
	if !ok {
		return 0, false
	}
	code, ok := mapLookup(fault, uint64(0))
	if !ok {
		return 0, false
	}
	numeric, ok := code.(uint64)
	return numeric, ok
}

func mapLookup(entries msgpack.Map, key uint64) (any, bool) {
	for _, entry := range entries {
		if candidate, ok := entry.Key.(uint64); ok && candidate == key {
			return entry.Value, true
		}
	}
	return nil, false
}

func expectedFaultCode(text string) (uint64, error) {
	known := map[string]uint64{"internal": 10, "validation": 6}
	if code, ok := known[text]; ok {
		return code, nil
	}
	const prefix = "unknown_fault("
	if strings.HasPrefix(text, prefix) && strings.HasSuffix(text, ")") {
		code, err := strconv.ParseUint(strings.TrimSuffix(strings.TrimPrefix(text, prefix), ")"), 10, 64)
		if err == nil {
			return code, nil
		}
	}
	return 0, fmt.Errorf("unrecognized future reply expectation %q", text)
}

func FuzzReply(f *testing.F) {
	var vectors []numericVector
	contents, err := os.ReadFile(filepath.Clean(numericVectorsPath))
	if err != nil {
		f.Fatalf("read numeric vector fuzz seeds: %v", err)
	}
	if err := json.Unmarshal(contents, &vectors); err != nil {
		f.Fatalf("decode numeric vector JSON seeds: %v", err)
	}
	for _, vector := range vectors {
		if vector.Type != "DbResponse" || vector.Family != "root" {
			continue
		}
		seed, err := hex.DecodeString(vector.Hex)
		if err != nil {
			f.Fatalf("decode reply seed %s: %v", vector.Name, err)
		}
		f.Add(seed)
	}
	for _, line := range strings.Split(string(mustReadForFuzz(f, futureRepliesPath)), "\n") {
		fields := strings.Split(line, "\t")
		if len(fields) == 3 {
			seed, err := hex.DecodeString(fields[1])
			if err != nil {
				f.Fatalf("decode future reply seed %s: %v", fields[0], err)
			}
			f.Add(seed)
		}
	}
	for _, seed := range [][]byte{
		{0x81, 0x0e, 0x82, 0x00, 0x72, 0x0b, 0xa5, 'l', 'a', 't', 'e', 'r'},
		{0x81, 0x0e, 0x82, 0x00, 0x0a, 0x0b, 0x01},
		{0x81, 0x0e, 0x82, 0x00, 0x06, 0x0a, 0x92, 0x81, 0x00, 0x70, 0x82, 0x00, 0x06, 0x0b, 0x01},
		{0x80}, {0x81, 0x63, 0xc0}, {0x00, 0xff},
	} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, body []byte) {
		decoded, err := decodeResponse(body)
		if err != nil {
			return
		}
		encoded, err := msgpack.Encode(decoded)
		if err != nil {
			t.Fatalf("encode accepted reply tree: %v", err)
		}
		decodedAgain, err := decodeResponse(encoded)
		if err != nil {
			t.Fatalf("decode canonical reply encoding: %v", err)
		}
		encodedAgain, err := msgpack.Encode(decodedAgain)
		if err != nil {
			t.Fatalf("encode round-tripped reply tree: %v", err)
		}
		if !bytes.Equal(encodedAgain, encoded) {
			t.Fatalf("reply encoding is not stable: first=%x second=%x", encoded, encodedAgain)
		}
	})
}

func mustReadForFuzz(f *testing.F, name string) []byte {
	f.Helper()
	body, err := os.ReadFile(filepath.Clean(name))
	if err != nil {
		f.Fatalf("read fuzz seed fixture %s: %v", name, err)
	}
	return body
}

func nodeRequestCodec(name string) (family, typeName string, ok bool) {
	switch name {
	case "mk", "t", "dump", "touch", "w", "r":
		return "batch", "BatchRequest", true
	case "tx_begin", "tx_execute", "create_cursor", "get_record":
		return "root", "DbRequest", true
	default:
		return "", "", false
	}
}

func TestNodeCapturedRequestsAndReplies(t *testing.T) {
	requests := loadCapturedBodies(t, nodeRequestsPath)
	replies := loadCapturedBodies(t, nodeRepliesPath)

	for _, captured := range requests {
		captured := captured
		t.Run("request/"+captured.Name, func(t *testing.T) {
			family, typeName, ok := nodeRequestCodec(captured.Name)
			if !ok {
				t.Fatalf("Node request case=%q has no declared family/type expectation", captured.Name)
			}
			decoded, err := wire.DecodeFamily(family, typeName, captured.Body)
			if err != nil {
				t.Fatalf("family=%q case=%q type=%q expected=accept got=reject: %v", family, captured.Name, typeName, err)
			}
			var encoded []byte
			if typeName == "DbRequest" {
				encoded, err = wire.EncodeRequest(decoded)
			} else {
				encoded, err = msgpack.Encode(decoded)
			}
			if err != nil {
				t.Fatalf("family=%q case=%q type=%q expected=re-encodable got=encode error: %v", family, captured.Name, typeName, err)
			}
			if !bytes.Equal(encoded, captured.Body) {
				t.Fatalf("family=%q case=%q type=%q expected=%s got=%x", family, captured.Name, typeName, captured.Hex, encoded)
			}
		})
	}
	for _, captured := range replies {
		captured := captured
		t.Run("reply/"+captured.Name, func(t *testing.T) {
			decoded, err := wire.DecodeFamily("root", "DbResponse", captured.Body)
			if err != nil {
				t.Fatalf("family=%q case=%q type=%q expected=accept got=reject: %v", "root", captured.Name, "DbResponse", err)
			}
			encoded, err := msgpack.Encode(decoded)
			if err != nil {
				t.Fatalf("family=%q case=%q type=%q expected=re-encodable got=encode error: %v", "root", captured.Name, "DbResponse", err)
			}
			if !bytes.Equal(encoded, captured.Body) {
				t.Fatalf("family=%q case=%q type=%q expected=%s got=%x", "root", captured.Name, "DbResponse", captured.Hex, encoded)
			}
		})
	}
}
