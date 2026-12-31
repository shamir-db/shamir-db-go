package transport_test

import (
	"bytes"
	"context"
	"errors"
	"net"
	"slices"
	"testing"
	"time"

	quicgo "github.com/quic-go/quic-go"

	"github.com/shamir-db/shamir-db-go/internal/session/fault"
	"github.com/shamir-db/shamir-db-go/internal/session/frame"
	"github.com/shamir-db/shamir-db-go/quic/internal/native"
	"github.com/shamir-db/shamir-db-go/quic/tests/listen"
	"github.com/shamir-db/shamir-db-go/tests/transport/peer"
)

const limit = frame.MaxAfterLogin

func TestFrames(t *testing.T) {
	noGoroutinesLeft(t, "frames", func(t *testing.T) {
		client, server := connect(t, native.Limits{}, listen.Options{})
		if !client.Binding().Equal(server.Binding) {
			t.Fatal("the two ends are bound to different channels")
		}
		ctx := patient(t)
		one, two := []byte("one"), bytes.Repeat([]byte{7}, 300)

		// Two frames in one packet.
		if err := server.WriteRaw(slices.Concat(server.Frame(one), server.Frame(two))); err != nil {
			t.Fatal(err)
		}
		for _, want := range [][]byte{one, two} {
			if got, err := client.Read(ctx, limit); err != nil || !bytes.Equal(got, want) {
				t.Fatalf("got %d bytes, %v", len(got), err)
			}
		}
		// One frame in many packets.
		go func() {
			for _, b := range server.Frame(two) {
				if server.WriteRaw([]byte{b}) != nil {
					return
				}
			}
		}()
		if got, err := client.Read(ctx, len(two)); err != nil || !bytes.Equal(got, two) {
			t.Fatalf("byte by byte: %d bytes, %v", len(got), err)
		}

		// The largest one there and back: several times the window of both sides.
		large := bytes.Repeat([]byte("0123456789abcdef"), limit/16)
		echoed := make(chan error, 1)
		go func() {
			got, err := server.Read()
			if err == nil && !bytes.Equal(got, large) {
				err = errors.New("the frame has changed")
			}
			echoed <- errors.Join(err, server.Write(large))
		}()
		if err := client.Write(ctx, large); err != nil {
			t.Fatal(err)
		}
		if got, err := client.Read(ctx, limit); err != nil || !bytes.Equal(got, large) {
			t.Fatalf("the largest frame: %d bytes, %v", len(got), err)
		}
		if err := peer.Soon(t, "the echo of the largest frame", echoed); err != nil {
			t.Fatal(err)
		}
	})
}

// TestFrameEndsAtEachByte ends the stream after every byte of a frame, as a server does that
// refuses a login or stops.
func TestFrameEndsAtEachByte(t *testing.T) {
	payload := []byte("abc")
	whole := len(payload) + 4
	noGoroutinesLeft(t, "ends", func(t *testing.T) {
		for sent := range whole + 1 {
			client, server := connect(t, native.Limits{}, listen.Options{})
			if err := server.WriteRaw(server.Frame(payload)[:sent]); err != nil {
				t.Fatal(err)
			}
			server.Close()
			if sent == whole {
				if got, err := client.Read(patient(t), limit); err != nil || !bytes.Equal(got, payload) {
					t.Fatalf("a whole frame before the end: %q, %v", got, err)
				}
			}
			_, err := client.Read(patient(t), limit)
			f := wantFault(t, "the end", err, fault.ErrTransport)
			if between := sent == 0 || sent == whole; errors.Is(err, fault.ErrEnded) != between || !between && f.Code != fault.CodeTruncated {
				t.Errorf("%d bytes: %v", sent, err)
			}
			// The server has said it, nobody else can.
			if client.Cut() {
				t.Errorf("%d bytes: an end of the server is taken for a cut", sent)
			}
			client.Close(0)
		}
	})
}

// TestFrameIsCutAtEachByte breaks the connection there. What was on its way may be lost, but
// never looks like an end that the server has meant.
func TestFrameIsCutAtEachByte(t *testing.T) {
	payload := []byte("abc")
	noGoroutinesLeft(t, "cuts", func(t *testing.T) {
		for sent := range len(payload) + 5 {
			client, server := connect(t, native.Limits{}, listen.Options{})
			if err := server.WriteRaw(server.Frame(payload)[:sent]); err != nil {
				t.Fatal(err)
			}
			server.Cut()
			got, err := client.Read(patient(t), limit)
			if err == nil {
				if !bytes.Equal(got, payload) {
					t.Errorf("%d bytes: a frame that did not come: %q", sent, got)
				}
				_, err = client.Read(patient(t), limit)
			}
			if wantFault(t, "the cut", err, fault.ErrTransport); errors.Is(err, fault.ErrEnded) || errors.Is(err, fault.ErrClosed) {
				t.Errorf("%d bytes: the cut looks like a word of the server: %v", sent, err)
			}
			client.Close(0)
		}
	})
}

// TestCodes: the server may close the connection and not the stream before. One code is an end
// that it has meant for this client. A server that stops is another matter, and all other codes
// are failures.
func TestCodes(t *testing.T) {
	noGoroutinesLeft(t, "codes", func(t *testing.T) {
		for code, isEnd := range map[quicgo.ApplicationErrorCode]bool{0: true, 1: false, 2: false, 0x100: false} {
			client, server := connect(t, native.Limits{}, listen.Options{Write: func(c *listen.Conn, _ int) bool {
				_ = c.QUIC.CloseWithError(code, "")
				return false
			}})
			_ = server.Write([]byte("not sent"))
			_, err := client.Read(patient(t), limit)
			if wantFault(t, "a close", err, fault.ErrTransport); errors.Is(err, fault.ErrEnded) != isEnd {
				t.Errorf("the code %#x: %v", uint64(code), err)
			}
			client.Close(0)
		}
	})
}

// TestAServerThatReadsNoMore: the write fails and leaves the word to the reader, who gets what
// the server has sent before, and its end.
func TestAServerThatReadsNoMore(t *testing.T) {
	noGoroutinesLeft(t, "last", func(t *testing.T) {
		client, server := connect(t, native.Limits{}, listen.Options{})
		if err := server.Write([]byte("last")); err != nil {
			t.Fatal(err)
		}
		server.Close()
		var err error
		for ctx := patient(t); err == nil; {
			err = client.Write(ctx, []byte("a"))
		}
		if wantFault(t, "a write", err, fault.ErrTransport); !errors.Is(err, net.ErrClosed) {
			t.Errorf("the write does not leave it to the reader: %v", err)
		}
		if got, err := client.Read(patient(t), limit); err != nil || string(got) != "last" {
			t.Errorf("the last frame: %q, %v", got, err)
		}
		_, err = client.Read(patient(t), limit)
		wantFault(t, "the end", err, fault.ErrEnded)
	})
}

func TestWhatThePeerMayNotSend(t *testing.T) {
	noGoroutinesLeft(t, "frames", func(t *testing.T) {
		ctx := patient(t)
		const small = 10
		client, server := connect(t, native.Limits{}, listen.Options{})
		if err := server.WriteRaw(slices.Concat(server.Frame(make([]byte, small)), server.Frame(make([]byte, small+1)))); err != nil {
			t.Fatal(err)
		}
		if got, err := client.Read(ctx, small); err != nil || len(got) != small {
			t.Fatalf("a frame at the limit: %d bytes, %v", len(got), err)
		}
		_, err := client.Read(ctx, small)
		wantFault(t, "a frame over the limit", err, fault.ErrTooLarge)

		client, server = connect(t, native.Limits{}, listen.Options{})
		if err := server.WriteRaw(server.Goodbye()); err != nil {
			t.Fatal(err)
		}
		_, err = client.Read(ctx, limit)
		wantFault(t, "an announced end", err, fault.ErrClosed)
	})
}

// TestWhatTheServerIsNotGranted: one stream is all there is, and it belongs to the client.
func TestWhatTheServerIsNotGranted(t *testing.T) {
	noGoroutinesLeft(t, "streams", func(t *testing.T) {
		tried := false
		_, server := connect(t, native.Limits{}, listen.Options{Write: func(c *listen.Conn, _ int) bool {
			tried = true
			if _, err := c.QUIC.OpenStream(); err == nil {
				t.Error("the server has opened a stream")
			}
			if _, err := c.QUIC.OpenUniStream(); err == nil {
				t.Error("the server has opened a stream of one direction")
			}
			if err := c.QUIC.SendDatagram([]byte("a")); err == nil {
				t.Error("the server has sent a datagram")
			}
			if state := c.QUIC.ConnectionState(); state.Version != quicgo.Version1 || state.TLS.NegotiatedProtocol != "shamir/1" {
				t.Errorf("the connection is %v, %q", state.Version, state.TLS.NegotiatedProtocol)
			}
			return true
		}})
		if err := server.Write([]byte("a")); err != nil {
			t.Error(err)
		}
		if !tried {
			t.Error("nothing was tried")
		}
	})
}

func TestContextOfAFrame(t *testing.T) {
	noGoroutinesLeft(t, "contexts", func(t *testing.T) {
		client, server := connect(t, native.Limits{}, listen.Options{})
		ended, cancel := context.WithCancel(context.Background())
		cancel()
		_, err := client.Read(ended, limit)
		wantFault(t, "a read nobody waits for", err, fault.ErrLocal)
		wantFault(t, "a write nobody waits for", client.Write(ended, []byte("a")), fault.ErrLocal)
		// They have not touched the connection.
		if err := server.Write([]byte("a")); err != nil {
			t.Fatal(err)
		}
		if got, err := client.Read(patient(t), limit); err != nil || string(got) != "a" {
			t.Fatalf("the connection afterwards: %q, %v", got, err)
		}
		soon, cancel := context.WithCancel(context.Background())
		defer cancel()
		time.AfterFunc(5*time.Millisecond, cancel)
		_, err = client.Read(soon, limit)
		if wantFault(t, "a read given up", err, fault.ErrLocal); !errors.Is(err, context.Canceled) {
			t.Errorf("the cause is lost: %v", err)
		}

		// A server that does not read: its window is smaller than one of these frames. The read
		// hears that this side has given up, not that the server has ended.
		client, _ = connect(t, native.Limits{}, listen.Options{})
		reads := make(chan error, 1)
		go func() {
			_, err := client.Read(context.Background(), limit)
			reads <- err
		}()
		frame := make([]byte, 128<<10)
		var written error
		for err = nil; err == nil; {
			select {
			case err = <-reads:
			default:
				// When the time has passed before the write begins, it leaves the connection
				// alone, and the next one tries.
				soon, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
				written = client.Write(soon, frame)
				cancel()
			}
		}
		if !errors.Is(written, context.DeadlineExceeded) {
			t.Errorf("a write past its deadline: %v", written)
		}
		if wantFault(t, "a read during that write", err, fault.ErrTransport); !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, fault.ErrEnded) {
			t.Errorf("the cause is not the write: %v", err)
		}
	})
}

func TestClose(t *testing.T) {
	noGoroutinesLeft(t, "close", func(t *testing.T) {
		// With a farewell, while a read waits.
		client, server := connect(t, native.Limits{Shutdown: peer.Patience}, listen.Options{})
		reads, heard := make(chan error, 1), make(chan error, 1)
		go func() {
			_, err := client.Read(context.Background(), limit)
			reads <- err
		}()
		go func() {
			_, err := server.Read()
			// It answers with its own end, and only then the client is done.
			server.Close()
			heard <- err
		}()
		begin := time.Now()
		client.Close(peer.Patience)
		if took := time.Since(begin); took > peer.Patience/2 {
			t.Errorf("the farewell took %v", took)
		}
		if err := peer.Soon(t, "the end of the read", reads); err == nil {
			t.Error("a read outlives the close")
		}
		if err := peer.Soon(t, "the farewell", heard); !errors.Is(err, peer.ErrGoodbye) {
			t.Errorf("the server heard %v", err)
		}
		client.Close(peer.Patience)
		wantFault(t, "a write after the close", client.Write(patient(t), []byte("a")), fault.ErrTransport)

		// The server neither reads nor answers: the farewell has its limit.
		client, _ = connect(t, native.Limits{Shutdown: peer.Patience}, listen.Options{})
		writes := make(chan error, 1)
		go func() {
			var err error
			for err == nil {
				err = client.Write(context.Background(), make([]byte, limit))
			}
			writes <- err
		}()
		begin = time.Now()
		client.Close(20 * time.Millisecond)
		if took := time.Since(begin); took > peer.Patience/2 {
			t.Errorf("the farewell took %v", took)
		}
		wantFault(t, "a write during the close", peer.Soon(t, "the end of the write", writes), fault.ErrTransport)

		// The connection has a limit of its own for that.
		client, _ = connect(t, native.Limits{Shutdown: 20 * time.Millisecond}, listen.Options{})
		begin = time.Now()
		client.Close(peer.Patience)
		if took := time.Since(begin); took > peer.Patience/2 {
			t.Errorf("the wait for a server that says nothing took %v", took)
		}
	})
}

// TestSilence: whoever stands on the way can only stop the packets. The client notices that by
// itself, and does not take it for a word of the server. The time is not shorter, because a
// computer that stands still for so long looks the same.
func TestSilence(t *testing.T) {
	noGoroutinesLeft(t, "silence", func(t *testing.T) {
		listener := listen.QUIC(t, listen.Options{})
		relay := listen.NewRelay(t, listener.Endpoint)
		server := make(chan error, 1)
		go func() {
			c, err := listener.Accept()
			if err == nil {
				if _, err = c.Read(); err == nil {
					err = c.Write([]byte("there"))
				}
			}
			server <- err
		}()
		client := opened(t, relay.Endpoint, native.Limits{Idle: 2 * time.Second, KeepAlive: 200 * time.Millisecond})
		if err := client.Write(patient(t), []byte("hello")); err != nil {
			t.Fatal(err)
		}
		if got, err := client.Read(patient(t), limit); err != nil || string(got) != "there" {
			t.Fatalf("before the silence: %q, %v", got, err)
		}
		if err := peer.Soon(t, "the server", server); err != nil {
			t.Fatal(err)
		}
		relay.Cut()
		_, err := client.Read(patient(t), limit)
		var idle *quicgo.IdleTimeoutError
		if wantFault(t, "silence", err, fault.ErrTransport); !errors.As(err, &idle) || errors.Is(err, fault.ErrEnded) {
			t.Errorf("the error is %v", err)
		}
	})
}
