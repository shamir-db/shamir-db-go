package frame

import (
	"bytes"
	"encoding/hex"
	"errors"
	"io"
	"runtime"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/shamir-db/shamir-db-go/internal/msgpack"
	"github.com/shamir-db/shamir-db-go/internal/session/fault"
)

func unhex(t testing.TB, text string) []byte {
	t.Helper()
	b, err := hex.DecodeString(text)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func encode(t testing.TB, v any) []byte {
	t.Helper()
	b, err := msgpack.Encode(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestReadAndAppend(t *testing.T) {
	for _, size := range []int{1, 4095, 4096, 4097, 100_000} {
		payload := bytes.Repeat([]byte{0x5a}, size)
		wire, err := Append([]byte{0xee}, payload, MaxAfterLogin)
		if err != nil || len(wire) != 1+4+size || wire[0] != 0xee {
			t.Fatalf("%d bytes: %d on the wire, %v", size, len(wire), err)
		}
		// A byte at a time, as a slow connection gives them.
		got, err := Read(iotest.OneByteReader(bytes.NewReader(wire[1:])), MaxAfterLogin)
		if err != nil || !bytes.Equal(got, payload) {
			t.Fatalf("%d bytes: got %d, %v", size, len(got), err)
		}
		message, err := Message(wire[1:], MaxAfterLogin)
		if err != nil || !bytes.Equal(message, payload) {
			t.Fatalf("%d bytes in a message: got %d, %v", size, len(message), err)
		}
	}
	if _, err := Append(nil, nil, MaxAfterLogin); !errors.Is(err, fault.ErrLocal) {
		t.Errorf("an empty payload: %v", err)
	}
	if _, err := Append(nil, make([]byte, 11), 10); !errors.Is(err, fault.ErrTooLarge) || !errors.Is(err, fault.ErrLocal) {
		t.Errorf("a payload above the limit: %v", err)
	}
}

func TestReadRefusals(t *testing.T) {
	broken := errors.New("reset")
	cases := []struct {
		name string
		in   io.Reader
		want error
	}{
		{"end between frames", bytes.NewReader(nil), fault.ErrEnded},
		{"close frame", bytes.NewReader([]byte{0, 0, 0, 0}), fault.ErrClosed},
		{"end in the prefix", bytes.NewReader([]byte{0, 0, 0}), io.ErrUnexpectedEOF},
		{"end after the prefix", bytes.NewReader([]byte{0, 0, 0, 2}), io.ErrUnexpectedEOF},
		{"end in the payload", bytes.NewReader([]byte{0, 0, 0, 2, 1}), io.ErrUnexpectedEOF},
		{"one byte too large", bytes.NewReader([]byte{0, 0, 0x10, 0x01}), fault.ErrTooLarge},
		{"largest prefix", bytes.NewReader([]byte{0xff, 0xff, 0xff, 0xff}), fault.ErrTooLarge},
		{"broken connection", iotest.ErrReader(broken), broken},
	}
	for _, c := range cases {
		got, err := Read(c.in, MaxBeforeLogin)
		if !errors.Is(err, c.want) || got != nil {
			t.Errorf("%s: %d bytes, %v", c.name, len(got), err)
		}
		for _, end := range []error{fault.ErrClosed, fault.ErrEnded} {
			if errors.Is(err, end) != (c.want == end) {
				t.Errorf("%s: another kind of end: %v", c.name, err)
			}
		}
	}
	for name, message := range map[string][]byte{
		"empty": nil, "short prefix": {0, 0, 0}, "less than it says": {0, 0, 0, 2, 1}, "more than it says": {0, 0, 0, 1, 1, 2},
	} {
		if _, err := Message(message, MaxBeforeLogin); !errors.Is(err, fault.ErrProtocol) {
			t.Errorf("message, %s: %v", name, err)
		}
	}
	if _, err := Message([]byte{0, 0, 0, 0}, MaxBeforeLogin); !errors.Is(err, fault.ErrClosed) {
		t.Errorf("a close message: %v", err)
	}
	if _, err := Message([]byte{0, 1, 0, 0, 1}, MaxBeforeLogin); !errors.Is(err, fault.ErrTooLarge) {
		t.Errorf("a large message: %v", err)
	}
}

// countingReader remembers the largest buffer it was asked to fill.
type countingReader struct {
	left    []byte
	largest int
}

func (r *countingReader) Read(p []byte) (int, error) {
	r.largest = max(r.largest, len(p))
	if len(r.left) == 0 {
		return 0, io.EOF
	}
	n := copy(p, r.left)
	r.left = r.left[n:]
	return n, nil
}

func TestReadTakesMemoryAsBytesArrive(t *testing.T) {
	r := &countingReader{left: []byte{0x01, 0, 0, 0, 1, 2, 3}}
	if _, err := Read(r, MaxAfterLogin); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatal(err)
	}
	if r.largest > 2*firstRead {
		t.Errorf("a promise of 16 MiB took a buffer of %d bytes at once", r.largest)
	}
}

func TestReadReply(t *testing.T) {
	accepted := map[string]string{
		"response":               "930107c402aabb",
		"response without an id": "9301c0c400",
		"largest id":             "9301ceffffffffc400",
		"wide markers":           "dc0003cc01ce00000007c50002aabb",
		"error":                  "9302c0af696e76616c69645f72657175657374",
		"event":                  "92038400000101020203c403010203",
		"gap":                    "9203840001010102640432",
		"gap without a place":    "920383000101010264",
		"slow consumer":          "920383000201010202",
		"ready":                  "920383000301010202",
		"closed":                 "920383000401010202",
		"members out of order":   "920383020201010003",
	}
	for name, text := range accepted {
		reply, err := ReadReply(unhex(t, text))
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		set := 0
		for _, present := range []bool{reply.Response != nil, reply.Refusal != nil, reply.Push != nil} {
			if present {
				set++
			}
		}
		if set != 1 {
			t.Errorf("%s: %+v", name, reply)
		}
	}
	event, err := ReadReply(unhex(t, accepted["event"]))
	if err != nil || event.Push.Kind != PushEvent || event.Push.Subscription != 1 || event.Push.Sequence != 2 || !bytes.Equal(event.Push.Data, []byte{1, 2, 3}) {
		t.Errorf("event: %+v, %v", event.Push, err)
	}
	gap, err := ReadReply(unhex(t, accepted["gap"]))
	if err != nil || gap.Push.Kind != PushGap || !gap.Push.HasGapAt || gap.Push.GapAt != 0x32 {
		t.Errorf("gap: %+v, %v", gap.Push, err)
	}

	refused := map[string]string{
		"nothing":                      "",
		"no array":                     "8101c0",
		"empty array":                  "90",
		"old request":                  "9400c0c0c400",
		"signed request":               "9304c400c400",
		"unknown role":                 "9305c0c400",
		"negative role":                "93ffc0c400",
		"response of two elements":     "9201c0",
		"response of four elements":    "9401c0c400c0",
		"id above 32 bits":             "9301cf0000000100000000c400",
		"negative id":                  "9301ffc400",
		"text for a body":              "9301c0a161",
		"binary for an error":          "9302c0c400",
		"error that is not UTF-8":      "9302c0a1ff",
		"byte after the frame":         "930107c402aabb00",
		"push of three elements":       "930383000301010202c0",
		"push that is no map":          "920393030102",
		"unknown push kind":            "920383000501010202",
		"repeated member":              "920383000301010102",
		"unknown member":               "9203840003010102020500",
		"missing sequence":             "92038200030101",
		"text for a member":            "920383a1300301010202",
		"signed member":                "920383d0000301010202",
		"signed value":                 "9203830003010102d002",
		"event without data":           "920383000001010202",
		"event with an array":          "92038400000101020293010203",
		"event with a gap":             "92038500000101020203c4030102030432",
		"gap with data":                "92038400010101026403c400",
		"gap at nil":                   "92038400010101026404c0",
		"closed with data":             "92038400040101020203c403010203",
		"ready with a gap":             "9203840003010102020432",
		"count that promises too much": "9203df7fffffff",
	}
	for name, text := range refused {
		if reply, err := ReadReply(unhex(t, text)); !errors.Is(err, fault.ErrLayout) {
			t.Errorf("%s: %+v, %v", name, reply, err)
		}
	}
	for name, text := range accepted {
		whole := unhex(t, text)
		for cut := range len(whole) {
			if _, err := ReadReply(whole[:cut]); !errors.Is(err, fault.ErrLayout) {
				t.Errorf("%s cut at %d: %v", name, cut, err)
			}
		}
	}
}

func TestReadReplyCopiesTheBody(t *testing.T) {
	in := unhex(t, "930107c402aabb")
	reply, err := ReadReply(in)
	if err != nil {
		t.Fatal(err)
	}
	clear(in)
	if !bytes.Equal(reply.Response.Body, []byte{0xaa, 0xbb}) {
		t.Error("the body shares the memory of the frame")
	}
}

func TestRefusalIsTheServersCode(t *testing.T) {
	err := Refusal{Code: "session_expired"}.Err()
	var f *fault.Error
	if !errors.As(err, &f) || f.Code != "session_expired" || !errors.Is(err, fault.ErrRefused) {
		t.Errorf("%v", err)
	}
}

func TestCodeOfTheServerIsPrintable(t *testing.T) {
	cases := map[string]string{
		"session_expired":             "session_expired",
		"A-z.0_9":                     "A-z.0_9",
		"a\nb \x1b[31m\u00e9":         "a?b???31m?",
		strings.Repeat("\u00e9", 100): strings.Repeat("?", 64),
		"":                            "",
	}
	for text, want := range cases {
		reply, err := ReadReply(encode(t, []any{uint64(2), nil, text}))
		if err != nil || reply.Refusal.Code != want {
			t.Errorf("%q: %+v, %v", text, reply.Refusal, err)
		}
	}
}

func TestRequestWithoutAnID(t *testing.T) {
	envelope, err := RequestEnvelope(RequestHeader{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	// The secrets of an empty header are empty binaries.
	want := "97c420" + hex.EncodeToString(make([]byte, 32)) + "00c400c40000c0c400"
	if hex.EncodeToString(envelope) != want {
		t.Errorf("got %x, want %s", envelope, want)
	}
}

type entry = msgpack.Entry

func dictionary(changes ...entry) msgpack.Map {
	m := msgpack.Map{
		{Key: uint64(0), Value: "db"}, {Key: uint64(1), Value: "main"}, {Key: uint64(2), Value: make([]byte, 16)},
		{Key: uint64(3), Value: uint64(9)}, {Key: uint64(4), Value: true},
		{Key: uint64(5), Value: []any{[]any{uint64(1), "id"}, []any{uint64(7), "name"}}},
	}
	for _, change := range changes {
		for i := range m {
			if m[i].Key == change.Key {
				m[i].Value = change.Value
			}
		}
	}
	return m
}

func grantFrame(t testing.TB, dictionaries any) []byte {
	return grantWith(t, []any{uint64(2), uint64(5)}, dictionaries)
}

func grantWith(t testing.TB, versions, dictionaries any) []byte {
	return encode(t, []any{
		uint64(tagActivationGrant), make([]byte, 32), make([]byte, 32), uint64(1), make([]byte, 32), make([]byte, 32),
		uint64(5), versions, dictionaries,
	})
}

func TestReadQueryVersions(t *testing.T) {
	accepted := map[QueryVersions]any{
		{Min: 2, Max: 5, Announced: true}: []any{uint64(2), uint64(5)},
		{Min: 5, Max: 5, Announced: true}: []any{uint64(5), uint64(5)},
		{Max: 5}:                          uint64(5),
		{}:                                nil,
	}
	for want, slot := range accepted {
		if grant, err := ReadActivationGrant(grantWith(t, slot, []any{})); err != nil || grant.QueryVersions != want {
			t.Errorf("%v: %+v, %v", slot, grant.QueryVersions, err)
		}
	}
	for _, slot := range []any{
		[]any{}, []any{uint64(5)}, []any{uint64(2), uint64(5), uint64(7)}, []any{uint64(300), uint64(5)}, []any{uint64(2), uint64(300)},
		[]any{nil, uint64(5)}, uint64(300), "5", int64(-5),
	} {
		if _, err := ReadActivationGrant(grantWith(t, slot, []any{})); !errors.Is(err, fault.ErrLayout) {
			t.Errorf("%v: %v", slot, err)
		}
	}
}

func TestReadDictionaries(t *testing.T) {
	incomplete := dictionary(entry{Key: uint64(4), Value: false}, entry{Key: uint64(5), Value: []any{}})
	grant, err := ReadActivationGrant(grantFrame(t, []any{dictionary(), incomplete, dictionary()[:5]}))
	if err != nil {
		t.Fatal(err)
	}
	if len(grant.Dictionaries) != 3 || len(grant.Dictionaries[0].Entries) != 2 || grant.Dictionaries[0].Entries[1] != (DictionaryEntry{ID: 7, Name: "name"}) ||
		grant.Dictionaries[1].Complete || !grant.Dictionaries[2].Complete {
		t.Errorf("%+v", grant.Dictionaries)
	}

	entries := func(pairs ...any) msgpack.Map { return dictionary(entry{Key: uint64(5), Value: pairs}) }
	long := string(bytes.Repeat([]byte{'n'}, maxFieldNameBytes+1))
	refused := map[string]any{
		"no list":                   uint64(0),
		"no map":                    []any{uint64(0)},
		"no members":                []any{msgpack.Map{}},
		"no completeness":           []any{dictionary()[:4]},
		"unknown member":            []any{append(dictionary(), entry{Key: uint64(6), Value: nil})},
		"repeated member":           []any{append(dictionary()[:5], entry{Key: uint64(0), Value: "db"})},
		"named member":              []any{msgpack.Map{{Key: "database", Value: "db"}}},
		"short incarnation":         []any{dictionary(entry{Key: uint64(2), Value: make([]byte, 15)})},
		"incomplete with entries":   []any{dictionary(entry{Key: uint64(4), Value: false})},
		"entry zero":                []any{entries([]any{uint64(0), "a"})},
		"entries out of order":      []any{entries([]any{uint64(2), "a"}, []any{uint64(1), "b"})},
		"repeated number":           []any{entries([]any{uint64(2), "a"}, []any{uint64(2), "b"})},
		"repeated name":             []any{entries([]any{uint64(1), "a"}, []any{uint64(2), "a"})},
		"empty name":                []any{entries([]any{uint64(1), ""})},
		"name of 257 bytes":         []any{entries([]any{uint64(1), long})},
		"entry of three elements":   []any{entries([]any{uint64(1), "a", nil})},
		"entry that is not a pair":  []any{entries("a")},
		"entries that are not list": []any{dictionary(entry{Key: uint64(5), Value: "a"})},
	}
	for name, dictionaries := range refused {
		if _, err := ReadActivationGrant(grantFrame(t, dictionaries)); !errors.Is(err, fault.ErrLayout) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestExtentAgreesWithTheDecoder(t *testing.T) {
	values := []any{
		nil, true, uint64(1 << 40), int64(-1), int64(-1 << 40), float32(1), float64(1), "text", make([]byte, 300), make([]byte, 70_000),
		msgpack.Ext{Type: 1, Data: []byte{1}}, msgpack.Ext{Type: 1, Data: make([]byte, 16)}, msgpack.Ext{Type: 1, Data: make([]byte, 17)},
		msgpack.Ext{Type: 1, Data: make([]byte, 300)}, make([]any, 20), msgpack.Map{{Key: "k", Value: []any{nil, "v"}}},
	}
	for _, v := range values {
		b := encode(t, v)
		if got := extent(append(b, 0xc0)); got != len(b) {
			t.Errorf("%T: extent %d, want %d", v, got, len(b))
		}
		if len(b) < 400 {
			for cut := range len(b) {
				if got := extent(b[:cut]); got != -1 {
					t.Errorf("%T cut at %d: extent %d", v, cut, got)
				}
			}
		}
	}
	if extent([]byte{0xc1}) != -1 {
		t.Error("the unused marker is accepted")
	}
	// Deep nesting costs no stack.
	if deep := bytes.Repeat([]byte{0x91}, 1<<20); extent(append(deep, 0xc0)) != 1<<20+1 {
		t.Error("deep nesting is not measured")
	}
}

// allReaders are the readers of what a server sends, each with its limit.
var allReaders = map[string]struct {
	limit int
	read  func([]byte) error
}{
	"challenge":            {MaxBeforeLogin, func(b []byte) error { _, err := ReadChallenge(b); return err }},
	"rotation":             {MaxBeforeLogin, func(b []byte) error { _, err := ReadRotation(b); return err }},
	"auth_ok":              {MaxBeforeLogin, func(b []byte) error { _, err := ReadAuthOK(b); return err }},
	"activation challenge": {MaxBeforeLogin, func(b []byte) error { _, err := ReadActivationChallenge(b); return err }},
	"key challenge":        {MaxBeforeLogin, func(b []byte) error { _, err := ReadKeyChallenge(b); return err }},
	"reconnect challenge":  {MaxBeforeLogin, func(b []byte) error { _, err := ReadReconnectChallenge(b); return err }},
	"activation grant":     {MaxAfterLogin, func(b []byte) error { _, err := ReadActivationGrant(b); return err }},
	"key grant":            {MaxAfterLogin, func(b []byte) error { _, err := ReadKeyGrant(b); return err }},
	"reconnect grant":      {MaxAfterLogin, func(b []byte) error { _, err := ReadReconnectGrant(b); return err }},
	"reply":                {MaxAfterLogin, func(b []byte) error { _, err := ReadReply(b); return err }},
}

func TestEveryReaderHasTheLimitOfItsStage(t *testing.T) {
	for name, reader := range allReaders {
		frame := make([]byte, reader.limit+1)
		if err := reader.read(frame); !errors.Is(err, fault.ErrTooLarge) || !errors.Is(err, fault.ErrProtocol) {
			t.Errorf("%s, one byte above the limit: %v", name, err)
		}
		if err := reader.read(frame[:reader.limit]); !errors.Is(err, fault.ErrLayout) {
			t.Errorf("%s at the limit: %v", name, err)
		}
	}
}

// TestPromisesTakeNoMemory gives the readers of lists a flat list as long as a
// frame allows, whose first element already is a wrong one. The frame is well
// formed, so only a reader that trusts the count takes memory for it.
func TestPromisesTakeNoMemory(t *testing.T) {
	// list replaces the nil at the end of head by a container of count elements.
	list := func(head []byte, marker byte, count, elementBytes int) []byte {
		b := make([]byte, 0, len(head)+4+count*elementBytes)
		b = append(b, head[:len(head)-1]...)
		b = append(b, marker, byte(count>>24), byte(count>>16), byte(count>>8), byte(count))
		return append(b, bytes.Repeat([]byte{0xc0}, count*elementBytes)...)
	}
	grant := grantFrame(t, nil)
	names := grantFrame(t, []any{dictionary(entry{Key: uint64(5), Value: nil})})
	push := []byte{0x92, rolePush, 0xc0}
	cases := map[string]struct {
		body   []byte
		read   func([]byte) error
		reason string
	}{
		"dictionaries": {list(grant, 0xdd, MaxAfterLogin-len(grant)-4, 1), allReaders["activation grant"].read, "not a map"},
		"entries":      {list(names, 0xdd, maxDictionaryEntries, 1), allReaders["activation grant"].read, "not an array"},
		"too many":     {list(names, 0xdd, maxDictionaryEntries+1, 1), allReaders["activation grant"].read, "too many"},
		"push members": {list(push, 0xdf, (MaxAfterLogin-len(push)-4)/2, 2), allReaders["reply"].read, "not an unsigned number"},
	}
	for name, c := range cases {
		if len(c.body) > MaxAfterLogin || extent(c.body) != len(c.body) {
			t.Fatalf("%s: %d bytes that are not one value", name, len(c.body))
		}
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		err := c.read(c.body)
		runtime.ReadMemStats(&after)
		if !errors.Is(err, fault.ErrLayout) || !strings.Contains(err.Error(), c.reason) {
			t.Errorf("%s: %v", name, err)
		}
		if taken := after.TotalAlloc - before.TotalAlloc; taken > 64<<10 {
			t.Errorf("%s takes %d bytes", name, taken)
		}
	}
}

// TestLogoutRequest has the row dbrequest-logout-own of numeric_vectors.json.
func TestLogoutRequest(t *testing.T) {
	if got, err := LogoutRequest(); err != nil || hex.EncodeToString(got) != "81208100c2" {
		t.Errorf("got %x, %v", got, err)
	}
}

// FuzzFrames gives any bytes to every reader: no panic, and what is accepted
// is one whole value.
func FuzzFrames(f *testing.F) {
	for _, seed := range []string{
		"930107c402aabb", "9302c0af696e76616c69645f72657175657374", "92038400000101020203c403010203",
		"93c4200000000000000000000000000000000000000000000000000000000000000000cf00000000000000ffc440",
	} {
		f.Add(unhex(f, seed))
	}
	f.Add(grantFrame(f, []any{dictionary()}))
	f.Fuzz(func(t *testing.T, in []byte) {
		for name, reader := range allReaders {
			err := reader.read(in)
			if err != nil && !errors.Is(err, fault.ErrLayout) && !errors.Is(err, fault.ErrTooLarge) {
				t.Errorf("%s: %v", name, err)
			}
			if err == nil && extent(in) != len(in) {
				t.Errorf("%s accepts %d bytes of %d", name, extent(in), len(in))
			}
		}
		if payload, err := Read(bytes.NewReader(in), MaxBeforeLogin); err == nil && len(payload) > MaxBeforeLogin {
			t.Errorf("a payload of %d bytes", len(payload))
		}
		if payload, err := Message(in, MaxBeforeLogin); err == nil && len(payload)+4 != len(in) {
			t.Errorf("a message of %d bytes gives %d", len(in), len(payload))
		}
	})
}
