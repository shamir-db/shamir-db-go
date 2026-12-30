package native

import (
	"bytes"
	"context"
	"crypto/tls"
	"io"
	"math/rand/v2"
	"testing"
	"time"

	quicgo "github.com/quic-go/quic-go"

	"github.com/shamir-db/shamir-db-go/quic/tests/listen"
	"github.com/shamir-db/shamir-db-go/tests/transport/peer"
)

func patient(t testing.TB) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), peer.Patience)
	t.Cleanup(cancel)
	return ctx
}

// unchecked is what the client asks of TLS when the pin is all.
func unchecked() *tls.Config {
	return &tls.Config{MinVersion: tls.VersionTLS13, ServerName: "127.0.0.1", InsecureSkipVerify: true, NextProtos: []string{"shamir/1"}}
}

// until waits for something that this package sees under its mutex.
func (t *tail) until(tb testing.TB, what string, holds func() bool) {
	tb.Helper()
	for end := time.Now().Add(peer.Patience); ; time.Sleep(time.Millisecond) {
		t.mu.Lock()
		is := holds()
		t.mu.Unlock()
		if is {
			return
		}
		if time.Now().After(end) {
			tb.Fatalf("waited in vain for %s", what)
		}
	}
}

// ending opens a connection whose server sends data, ends its stream if finishes says so, and
// closes the connection when the data has arrived. Nobody has read anything of it then.
func ending(t *testing.T, data []byte, finishes bool, code quicgo.ApplicationErrorCode) *conn {
	t.Helper()
	arrived := make(chan struct{})
	listener := listen.QUIC(t, listen.Options{Write: func(c *listen.Conn, _ int) bool {
		stream, err := c.Stream()
		if err == nil {
			_, err = stream.Write(data)
		}
		if err == nil && finishes {
			err = stream.Close()
		}
		if err != nil {
			t.Error(err)
		}
		peer.Held(arrived)
		_ = c.QUIC.CloseWithError(code, "")
		return false
	}})
	served := make(chan struct{})
	go func() {
		defer close(served)
		if c, err := listener.Accept(); err == nil {
			if _, err := c.Read(); err == nil {
				_ = c.Write([]byte("the listener sends something else"))
			}
		}
	}()
	opened, err := Limits{}.Dial(patient(t), listener.Endpoint.DialAddress(), unchecked())
	if err != nil {
		listener.Close()
		t.Fatal(err)
	}
	c := opened.(*conn)
	t.Cleanup(c.Abort)
	if _, err := c.Write([]byte{0, 0, 0, 1, 'a'}); err != nil {
		t.Fatal(err)
	}
	c.tail.until(t, "the data", func() bool { return c.tail.front == int64(len(data)) && c.tail.isEnded == finishes })
	close(arrived)
	c.tail.until(t, "the close of the server", func() bool { return c.tail.isHeld })
	peer.Soon(t, "the server", served)
	return c
}

// The library forgets at a close what nobody has read. This is the test of the way around it.
func TestNothingIsLostAtAClose(t *testing.T) {
	data := make([]byte, 1<<20)
	for i := range data {
		data[i] = byte(i * 7)
	}
	for name, test := range map[string]struct {
		finishes  bool
		code      quicgo.ApplicationErrorCode
		isOrderly bool
	}{
		"the end of a session":        {true, codeNormal, true},
		"a server that stops":         {true, codeShutdown, true},
		"a close without an end":      {false, codeShutdown, true},
		"a failure behind the stream": {false, 7, false},
	} {
		t.Run(name, func(t *testing.T) {
			c := ending(t, data, test.finishes, test.code)
			got, err := io.ReadAll(c)
			if !bytes.Equal(got, data) {
				t.Errorf("read %d bytes of %d", len(got), len(data))
			}
			// ReadAll makes nil of io.EOF.
			if (err == nil) != test.isOrderly {
				t.Errorf("the end is %v", err)
			}
			peer.Soon(t, "the end of the connection", c.quic.Context().Done())
		})
	}
}

// Whoever does not want the rest is not held.
func TestAbortBeforeTheRestIsRead(t *testing.T) {
	for name, end := range map[string]func(c *conn){"abort": (*conn).Abort, "close": func(c *conn) { _ = c.Close() }} {
		t.Run(name, func(t *testing.T) {
			c := ending(t, make([]byte, 1000), true, codeNormal)
			done := make(chan struct{})
			go func() {
				defer close(done)
				end(c)
			}()
			peer.Soon(t, "the end of the connection", done)
			if _, err := c.Read(make([]byte, 1)); err == nil {
				t.Error("a read after the end")
			}
		})
	}
}

// The parts of a stream come in any order, and twice, and not always cut at the same places.
func TestArrivals(t *testing.T) {
	const size = 1000
	random := rand.New(rand.NewPCG(1, 2))
	for round := range 200 {
		tail := newTail()
		has := make([]bool, size)
		for tail.front < size {
			begin := random.Int64N(size)
			end := min(size, begin+random.Int64N(60))
			tail.arrived(span{begin, end}, end == size)
			for i := begin; i < end; i++ {
				has[i] = true
			}
			front := int64(0)
			for front < size && has[front] {
				front++
			}
			if tail.front != front {
				t.Fatalf("round %d: the front is %d, not %d", round, tail.front, front)
			}
			for i := 1; i < len(tail.ahead); i++ {
				if tail.ahead[i-1].begin >= tail.ahead[i].begin {
					t.Fatalf("round %d: out of order: %v", round, tail.ahead)
				}
			}
		}
		if len(tail.ahead) != 0 || !tail.isEnded {
			t.Fatalf("round %d: at the end %v, %v", round, tail.ahead, tail.isEnded)
		}
	}
}
