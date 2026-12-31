package address

import (
	"errors"
	"strings"
	"testing"

	"github.com/shamir-db/shamir-db-go/internal/session/fault"
	"github.com/shamir-db/shamir-db-go/internal/session/identity"
)

func TestParse(t *testing.T) {
	pin := identity.Pin{0xfb, 0xff, 1}
	const (
		inBase64 = "-_8BAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"
		inHex    = "fbff010000000000000000000000000000000000000000000000000000000000"
	)
	cases := []struct {
		text      string
		kind      Kind
		authority string
		account   string
		pin       bool
		acceptNew bool
		// written is Endpoint.String where it is not text.
		written string
	}{
		{"shamir+tcp://alice@db.example.com:7331?pin=" + inBase64, TLS, "db.example.com:7331", "alice", true, false, "shamir+tcp://db.example.com:7331"},
		{"shamir+tcp://alice@db.example.com?pin=" + inHex, TLS, "db.example.com:7331", "alice", true, false, "shamir+tcp://db.example.com:7331"},
		{"shamir+tcp://DB.Example.com:1?pin=" + inBase64 + "%3D", TLS, "db.example.com:1", "", true, false, "shamir+tcp://db.example.com:1"},
		{"shamir+tcp://127.0.0.1:7334?plain=1", Plain, "127.0.0.1:7334", "", false, false, ""},
		{"shamir+tcp://[::1]:7334?plain=1", Plain, "[::1]:7334", "", false, false, ""},
		{"shamir+tcp://10.0.0.5:7331?plain=0&accept_new_host=1", TLS, "10.0.0.5:7331", "", false, true, "shamir+tcp://10.0.0.5:7331"},
		{"shamir+ws://db", WebSocket, "db:7332", "", false, false, "shamir+ws://db:7332"},
		{"shamir+ws://[2001:DB8:0:0::1]:7332/", WebSocket, "[2001:db8::1]:7332", "", false, false, "shamir+ws://[2001:db8::1]:7332"},
		{"shamir+quic://alice@db?pin=" + inHex, QUIC, "db:7331", "alice", true, false, "shamir+quic://db:7331"},
		{"shamir+quic://[2001:db8::1]:7341", QUIC, "[2001:db8::1]:7341", "", false, false, ""},
		{"shamir+tcp://a%20b@[::1]:7331", TLS, "[::1]:7331", "a b", false, false, "shamir+tcp://[::1]:7331"},
		{"SHAMIR+TCP://my_db.svc.:65535", TLS, "my_db.svc:65535", "", false, false, "shamir+tcp://my_db.svc:65535"},
	}
	for _, c := range cases {
		got, err := Parse(c.text)
		if err != nil {
			t.Errorf("%s: %v", c.text, err)
			continue
		}
		e := got.Endpoint
		if e.Kind() != c.kind || e.Authority() != c.authority || e.DialAddress() != c.authority || got.Account != c.account || got.AcceptNew != c.acceptNew {
			t.Errorf("%s: %+v", c.text, got)
		}
		if (got.Pin != nil) != c.pin || c.pin && *got.Pin != pin {
			t.Errorf("%s: the pin is %v", c.text, got.Pin)
		}
		written := c.written
		if written == "" {
			written = c.text
		}
		if e.String() != written {
			t.Errorf("%s is written %s", c.text, e)
		}
		if again, err := Parse(e.String()); err != nil || again.Endpoint != e {
			t.Errorf("%s does not read back: %+v, %v", e, again, err)
		}
	}
}

func TestParseRefuses(t *testing.T) {
	const secret = "hunter2"
	for name, text := range map[string]string{
		"nothing":                  "",
		"a host alone":             "db.example.com:7331",
		"another scheme":           "https://db.example.com",
		"a local scheme":           "shamir+unix:///run/shamir.sock",
		"no slashes":               "shamir+tcp:db:7331",
		"no host":                  "shamir+tcp://:7331",
		"a path":                   "shamir+ws://db:7332/shamir/v1",
		"a fragment":               "shamir+tcp://db:7331#x",
		"a password":               "shamir+tcp://alice:" + secret + "@db:7331",
		"a password with a slash":  "shamir+tcp://alice:" + secret + "/x@db:7331",
		"a password and a space":   "shamir+tcp://alice:" + secret + " x@d b:7331",
		"an empty account":         "shamir+tcp://@db:7331",
		"port 0":                   "shamir+tcp://db:0",
		"a large port":             "shamir+tcp://db:65536",
		"an empty port":            "shamir+tcp://db:",
		"plain without a port":     "shamir+tcp://127.0.0.1?plain=1",
		"plain on a network":       "shamir+tcp://10.0.0.5:7331?plain=1",
		"plain on a host name":     "shamir+tcp://localhost:7331?plain=1",
		"plain on a DNS name":      "shamir+tcp://db.example.com:7331?plain=1",
		"plain on dotted loopback": "shamir+tcp://127.0.0.1.:7331?plain=1",
		"plain WebSocket":          "shamir+ws://127.0.0.1:7332?plain=1",
		"plain QUIC":               "shamir+quic://127.0.0.1:7331?plain=1",
		"plain of another value":   "shamir+tcp://127.0.0.1:7331?plain=yes",
		"an unknown parameter":     "shamir+tcp://db:7331?bootstrap=1",
		"a parameter twice":        "shamir+tcp://db:7331?plain=0&plain=1",
		"a short pin":              "shamir+tcp://db:7331?pin=abcd",
		"no pin":                   "shamir+tcp://db:7331?pin=",
		"a pin that is no hex":     "shamir+tcp://db:7331?pin=" + strings.Repeat("g", 64),
		"a zone":                   "shamir+tcp://[fe80::1%25eth0]:7331",
		"IPv4 in brackets":         "shamir+tcp://[127.0.0.1]:7331",
		"half an IPv4 address":     "shamir+tcp://127.1:7331",
		"octal IPv4":               "shamir+tcp://0177.0.0.1:7331",
		"an international name":    "shamir+tcp://b\u00fccher.example:7331",
		"a label with a hyphen":    "shamir+tcp://-db:7331",
		"two dots":                 "shamir+tcp://db..example:7331",
		"a long label":             "shamir+tcp://" + strings.Repeat("a", 64) + ":7331",
		"a relative path":          "run/shamir.sock",
	} {
		got, err := Parse(text)
		if !errors.Is(err, fault.ErrLocal) {
			t.Errorf("%s: %+v, %v", name, got, err)
			continue
		}
		if strings.Contains(err.Error(), secret) {
			t.Errorf("%s: the error shows the password: %v", name, err)
		}
	}
}

func TestLocal(t *testing.T) {
	good := map[string][]string{
		"linux":   {"/run/shamir.sock", "/a..b/..c/s", "/" + strings.Repeat("a", 106)},
		"darwin":  {"/" + strings.Repeat("a", 102)},
		"windows": {`\\.\pipe\shamir`, `\\.\PIPE\Shamir db`, `\\.\pipe\` + strings.Repeat("a", 247)},
	}
	bad := map[string][]string{
		"linux":   {"", "run/s", "@abstract", "/run/../s", "/run/..", "/run/s\x00", "/run/\xff", "/" + strings.Repeat("a", 107), `\\.\pipe\shamir`},
		"darwin":  {"/" + strings.Repeat("a", 103)},
		"windows": {"", "shamir", `\\.\pipe\`, `\\.\pipe\a\b`, `\\server\pipe\shamir`, `\\.\pipe\` + strings.Repeat("a", 248), "/run/shamir.sock", `\\.\pipe\a` + "\x00"},
	}
	for system, paths := range good {
		for _, path := range paths {
			if err := checkLocal(system, path); err != nil {
				t.Errorf("%s %q: %v", system, path, err)
			}
		}
	}
	for system, paths := range bad {
		for _, path := range paths {
			if err := checkLocal(system, path); !errors.Is(err, fault.ErrLocal) {
				t.Errorf("%s %q: %v", system, path, err)
			}
		}
	}

	// One of the two is an address of this system, and it is its own authority.
	found := 0
	for _, path := range []string{"/run/shamir.sock", `\\.\pipe\shamir`} {
		target, err := Parse(path)
		if err != nil {
			continue
		}
		found++
		if e := target.Endpoint; e.Kind() != Local || e.Path() != path || e.Authority() != path || e.String() != path || e.DialAddress() != "" {
			t.Errorf("%q: %+v", path, e)
		}
	}
	if found != 1 {
		t.Errorf("%d of the two local addresses are good here", found)
	}
}

func TestNew(t *testing.T) {
	canonical, err := New(TLS, "DB.Example.com.", 7331)
	if err != nil || canonical.Host() != "db.example.com" || canonical.Authority() != "db.example.com:7331" {
		t.Errorf("a DNS name with its final dot: %v, %v", canonical, err)
	}
	if _, err := New(TLS, "example.com..", 7331); !errors.Is(err, fault.ErrLocal) {
		t.Errorf("two final dots: %v", err)
	}
	if _, err := New(Local, "db", 1); !errors.Is(err, fault.ErrLocal) {
		t.Errorf("a local endpoint with a host: %v", err)
	}
	if _, err := New(0, "db", 1); !errors.Is(err, fault.ErrLocal) {
		t.Errorf("no kind: %v", err)
	}
	if _, err := New(Plain, "127.0.0.1.", 1); !errors.Is(err, fault.ErrLocal) {
		t.Errorf("a dotted numeric loopback host: %v", err)
	}
	if _, err := New(Plain, "fe80::1%eth0", 1); !errors.Is(err, fault.ErrLocal) {
		t.Errorf("a plain address with a zone: %v", err)
	}
	if _, err := New(Plain, "localhost", 1); !errors.Is(err, fault.ErrLocal) {
		t.Errorf("a plain endpoint by a name: %v", err)
	}
	mapped, err := New(Plain, "::ffff:127.0.0.1", 1)
	if err != nil || mapped.Authority() != "[::ffff:127.0.0.1]:1" {
		t.Errorf("a mapped loopback address: %v, %v", mapped, err)
	}
	if none := (Endpoint{}); none.Authority() != "" || none.DialAddress() != "" || none.String() != "no address" {
		t.Errorf("the zero value: %v", none)
	}
}
