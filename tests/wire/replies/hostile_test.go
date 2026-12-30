package replies_test

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/shamir-db/shamir-db-go/internal/ids/naming"
	named "github.com/shamir-db/shamir-db-go/internal/named/tree"
)

// tried is the text of a reply, or its refusal, wherever it is refused.
func tried(plan *naming.Plan, names names, body []byte) (string, error) {
	opened, err := plan.Open(body)
	if err != nil {
		return "", err
	}
	return textOf(opened, names)
}

// A reply that is cut off is refused at every byte, and so is one with a byte more. After
// one wrong byte it is refused, or what comes out is still sound.
func TestDamagedReplies(t *testing.T) {
	vectors := readCorpus(t)
	for _, r := range vectors.replies() {
		plan, names, body, err := vectors.plan(r)
		if err != nil {
			t.Fatalf("%s: %v", r.Name, err)
		}
		for end := range body {
			if text, err := tried(plan, names, body[:end:end]); err == nil {
				t.Errorf("%s with %d bytes: %s", r.Name, end, text)
			}
		}
		if text, err := tried(plan, names, append(body[:len(body):len(body)], 0xc0)); err == nil {
			t.Errorf("%s with a byte more: %s", r.Name, text)
		}
		for at, right := range body {
			// Another value, another type, a map of a declared length, nil.
			for _, other := range []byte{right ^ 1, right ^ 0x80, 0xdf, 0xc0} {
				body[at] = other
				text, err := tried(plan, names, body)
				if err != nil {
					continue
				}
				if _, err := named.Parse([]byte(text)); err != nil {
					t.Errorf("%s with byte %d as %#x: %v\n%s", r.Name, at, other, err, text)
				}
			}
			body[at] = right
		}
	}
}

// What the codec refuses is refused here, too.
func TestRefusedRepliesOfTheNumericVectors(t *testing.T) {
	content, err := os.ReadFile(contract + "crates/query/shamir-query-types/src/wire/tests/wire_dictionary/vectors/numeric_vectors.json")
	if err != nil {
		t.Fatal(err)
	}
	var vectors []struct{ Name, Type, Kind, Hex string }
	if err := json.Unmarshal(content, &vectors); err != nil {
		t.Fatal(err)
	}
	refused := 0
	reads := plan(t, one(people))
	for _, vector := range vectors {
		if vector.Kind != "reject" || vector.Type != "DbResponse" {
			continue
		}
		refused++
		if text, err := tried(reads, known, unhex(t, vector.Hex)); err == nil {
			t.Errorf("%s is accepted: %s", vector.Name, text)
		}
	}
	if refused < 20 {
		t.Errorf("only %d replies were refused", refused)
	}
}

// Nothing is taken for what the bytes only declare, and the depth ends a value, not the
// stack.
func TestDeclaredSizes(t *testing.T) {
	reads := plan(t, one(people))
	for _, records := range []string{
		"ddffffffff", "dcffff", "dfffffffff",
		// {24: {0: ...}}, {22: {0: ...}} and {21: {0: ...}}.
		"9181188100dbffffffff", "9181188100c6ffffffff", "9181188100c9ffffffff02", "9181188100ddffffffff",
		"9181168100c6ffffffff", "9181168100c405dfffffffff", "9181158100ddffffffff",
		"9181188100" + strings.Repeat("91", 1_000_000) + "c0",
	} {
		if text, err := tried(reads, known, unhex(t, "810381008400010181008101"+records)); err == nil {
			t.Errorf("%.40s is accepted: %s", records, text)
		}
	}
}

func TestReplyToAnotherRequest(t *testing.T) {
	two := encode(t, recordsOf(stored("", field(2), nil)))
	for _, request := range []string{ping, commit, `{"op": "tx_rollback", "db": "app", "tx_handle": 9}`} {
		if text, err := tried(plan(t, request), known, two); err == nil {
			t.Errorf("%s has the results %s", request, text)
		}
	}
	// A slot that the request does not have.
	other := m(3, m(0, m(0, 1, 1, m(1, m(1, list())), 2, list(), 4, 5)))
	text, err := tried(plan(t, one(people)), known, encode(t, other))
	const why = "speaks of the operation number 1, counted from 0, and the request has only 1"
	if err == nil || !strings.Contains(err.Error(), why) {
		t.Errorf("a second operation gives %s, %v", text, err)
	}
	for _, reply := range []any{
		// Columns, and the request names none.
		recordsOf(projected("", 0, 1)),
		// The names of a dictionary, which nobody has asked for.
		recordsOf(m(21, m(0, 60, 1, make([]byte, 16), 2, 1, 3, list()))),
		// A value whose key is no field id.
		batchWith(1, list(), 4, m([]byte{0}, 1)),
	} {
		if text, err := tried(plan(t, one(people)), known, encode(t, reply)); err == nil {
			t.Errorf("accepted: %s", text)
		}
	}
	const counted = `{"from": "users", "select": {"items": [{"type": "count_all"}]}}`
	if text, err := tried(plan(t, one(counted)), known, encode(t, recordsOf(projected("", 1, 3)))); err == nil {
		t.Errorf("a second column is accepted: %s", text)
	}
}

func TestSizeOfTheText(t *testing.T) {
	opened := open(t, one(people), recordsOf(stored(recordID, field(2), "\"\x01\"", field(4), make([]byte, 40), field(9), m(field(5), nil))))
	reply, err := opened.Named(known, naming.Tree, true)
	if err != nil {
		t.Fatal(err)
	}
	whole, err := reply.Text(1 << 20)
	if err != nil {
		t.Fatal(err)
	}
	for limit := range whole {
		if text, err := reply.Text(limit); err == nil {
			t.Fatalf("%d bytes became %d", limit, len(text))
		}
	}
	if text, err := reply.Text(len(whole)); err != nil || string(text) != string(whole) {
		t.Errorf("the exact limit: %v", err)
	}
}
