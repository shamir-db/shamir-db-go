package transport_test

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/shamir-db/shamir-db-go/internal/session/fault"
	"github.com/shamir-db/shamir-db-go/internal/session/frame"
	"github.com/shamir-db/shamir-db-go/internal/transport/address"
	"github.com/shamir-db/shamir-db-go/internal/transport/channel"
	"github.com/shamir-db/shamir-db-go/tests/transport/peer"
)

const limit = frame.MaxAfterLogin

// secured says whether the end of a stream can be told from a cut.
func secured(kind address.Kind) bool { return kind == address.TLS || kind == address.WebSocket }

func TestFrames(t *testing.T) {
	overEveryTransport(t, func(t *testing.T, kind address.Kind) {
		client, server := connect(t, kind, channel.Options{})
		if !client.Binding().Equal(server.Binding) {
			t.Fatal("the two ends are bound to different channels")
		}
		ctx := patient(t)
		one, two := []byte("one"), bytes.Repeat([]byte{7}, 300)

		// Two frames in one segment.
		if err := server.WriteRaw(slices.Concat(server.Frame(one), server.Frame(two))); err != nil {
			t.Fatal(err)
		}
		for _, want := range [][]byte{one, two} {
			if got, err := client.Read(ctx, limit); err != nil || !bytes.Equal(got, want) {
				t.Fatalf("got %d bytes, %v", len(got), err)
			}
		}
		// One frame in many segments.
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

		// A large one there and back.
		large := bytes.Repeat([]byte{1, 2, 3, 4, 5}, 200_000)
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
			t.Fatalf("a large frame: %d bytes, %v", len(got), err)
		}
		if err := peer.Soon(t, "the echo of the large frame", echoed); err != nil {
			t.Fatal(err)
		}
		if large[0] != 1 {
			t.Error("Write changed what it was given")
		}
		wantFault(t, "an empty frame", client.Write(ctx, nil), fault.ErrLocal)
		wantFault(t, "a frame larger than any", client.Write(ctx, make([]byte, limit+1)), fault.ErrTooLarge)
	})
}

// TestFrameCutAtEachByte ends the connection after every byte of a frame, once in
// an orderly way and once as somebody on the path would.
func TestFrameCutAtEachByte(t *testing.T) {
	overEveryTransport(t, func(t *testing.T, kind address.Kind) {
		ctx := patient(t)
		payload := []byte("abc")
		for orderly, end := range map[bool]func(*peer.Conn){true: (*peer.Conn).Close, false: (*peer.Conn).Cut} {
			for sent := 0; ; sent++ {
				client, server := connect(t, kind, channel.Options{})
				whole := server.Frame(payload)
				if sent > len(whole) {
					break
				}
				if err := server.WriteRaw(whole[:sent]); err != nil {
					t.Fatal(err)
				}
				end(server)
				if sent == len(whole) {
					if got, err := client.Read(ctx, limit); err != nil || !bytes.Equal(got, payload) {
						t.Fatalf("a whole frame before the end: %q, %v", got, err)
					}
				}
				got, err := client.Read(ctx, limit)
				if got != nil {
					t.Errorf("%d bytes: a frame that did not come: %q", sent, got)
				}
				f := wantFault(t, "the end", err, fault.ErrTransport)
				between := sent == 0 || sent == len(whole)
				if ended := errors.Is(err, fault.ErrEnded); ended != (between && kind != address.WebSocket) {
					t.Errorf("%d bytes: an end between two frames: %v", sent, err)
				}
				if errors.Is(err, fault.ErrClosed) || !between && f.Code != fault.CodeTruncated {
					t.Errorf("%d bytes: %v", sent, err)
				}
				if client.Cut() != (secured(kind) && !orderly) {
					t.Errorf("%d bytes, orderly %v: cut %v", sent, orderly, client.Cut())
				}
				client.Close(0)
			}
		}
	})
}

func TestWhatThePeerMayNotSend(t *testing.T) {
	overEveryTransport(t, func(t *testing.T, kind address.Kind) {
		ctx := patient(t)
		const small = 10
		client, server := connect(t, kind, channel.Options{})
		if err := server.WriteRaw(slices.Concat(server.Frame(make([]byte, small)), server.Frame(make([]byte, small+1)))); err != nil {
			t.Fatal(err)
		}
		if got, err := client.Read(ctx, small); err != nil || len(got) != small {
			t.Fatalf("a frame at the limit: %d bytes, %v", len(got), err)
		}
		_, err := client.Read(ctx, small)
		if f := wantFault(t, "a frame over the limit", err, fault.ErrTooLarge); f.Kind != fault.Protocol {
			t.Errorf("a frame over the limit: %v", err)
		}

		client, server = connect(t, kind, channel.Options{})
		if err := server.WriteRaw(server.Goodbye()); err != nil {
			t.Fatal(err)
		}
		_, err = client.Read(ctx, limit)
		wantFault(t, "an announced end", err, fault.ErrClosed)

		if kind != address.WebSocket {
			// The length alone is enough: nobody waits for the rest.
			client, server = connect(t, kind, channel.Options{})
			if err := server.WriteRaw([]byte{0xff, 0xff, 0xff, 0xff}); err != nil {
				t.Fatal(err)
			}
			_, err = client.Read(ctx, limit)
			wantFault(t, "a frame of 4 GiB", err, fault.ErrTooLarge)
			return
		}
		for name, message := range map[string][]byte{
			"text":             peer.Message(peer.OpText, []byte{0, 0, 0, 1, 'a'}),
			"no prefix":        peer.Message(peer.OpBinary, []byte{0, 0, 0}),
			"another length":   peer.Message(peer.OpBinary, []byte{0, 0, 0, 2, 'a'}),
			"an empty message": peer.Message(peer.OpBinary, nil),
		} {
			client, server = connect(t, kind, channel.Options{})
			if err := server.WriteRaw(message); err != nil {
				t.Fatal(err)
			}
			_, err = client.Read(ctx, limit)
			wantFault(t, name, err, fault.ErrProtocol)
		}
	})
}

// TestPing: the server ends a WebSocket that does not answer its pings.
func TestPing(t *testing.T) {
	client, server := connect(t, address.WebSocket, channel.Options{})
	if err := server.WriteRaw(slices.Concat(peer.Message(peer.OpPing, []byte("12345678")), server.Frame([]byte("a")))); err != nil {
		t.Fatal(err)
	}
	if got, err := client.Read(patient(t), limit); err != nil || string(got) != "a" {
		t.Fatalf("the frame after a ping: %q, %v", got, err)
	}
	if op, body, err := server.ReadMessage(); err != nil || op != peer.OpPong || string(body) != "12345678" {
		t.Errorf("the answer to a ping: %d %q %v", op, body, err)
	}
}

// TestPingDuringALargeWrite: the answer gets in between the fragments of a message
// that the server reads slowly.
func TestPingDuringALargeWrite(t *testing.T) {
	noGoroutinesLeft(t, "ping", func(t *testing.T) {
		client, server := connect(t, address.WebSocket, channel.Options{})
		ctx := patient(t)
		reads := make(chan error, 1)
		go func() {
			got, err := client.Read(ctx, limit)
			if err == nil && string(got) != "done" {
				err = errors.New("another frame")
			}
			reads <- err
		}()
		large := bytes.Repeat([]byte("0123456789abcdef"), limit/16)
		writes := make(chan error, 1)
		go func() { writes <- client.Write(ctx, large) }()

		pongs, fragments, size := 0, 0, 0
		for last := false; !last; {
			op, end, body, err := server.ReadFragment()
			if err != nil {
				t.Fatal(err)
			}
			if op == peer.OpPong {
				pongs++
				continue
			}
			fragments++
			size += len(body)
			last = end
			if fragments <= 20 {
				if err := server.WriteRaw(peer.Message(peer.OpPing, []byte("12345678"))); err != nil {
					t.Fatal(err)
				}
				time.Sleep(time.Millisecond)
			}
		}
		if size != 4+len(large) || fragments < 200 {
			t.Errorf("%d bytes in %d fragments", size, fragments)
		}
		if pongs == 0 {
			t.Error("no ping was answered before the end of the message")
		}
		if err := peer.Soon(t, "the end of the writing", writes); err != nil {
			t.Error(err)
		}
		// The rest of the answers, and the connection goes on.
		if err := server.Write([]byte("done")); err != nil {
			t.Fatal(err)
		}
		if err := peer.Soon(t, "the last frame", reads); err != nil {
			t.Error(err)
		}
	})
}

func TestContextOfAFrame(t *testing.T) {
	overEveryTransport(t, func(t *testing.T, kind address.Kind) {
		client, server := connect(t, kind, channel.Options{})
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

		// The other call at work hears that this side has given up, not that the server
		// has ended the connection: a login would take that for a refusal.
		client, _ = connect(t, kind, channel.Options{})
		reads := make(chan error, 1)
		go func() {
			_, err := client.Read(context.Background(), limit)
			reads <- err
		}()
		// Small frames: with a large one the time could pass before the write begins, and
		// that leaves the connection alone.
		small := make([]byte, 64<<10)
		for err = nil; err == nil; {
			select {
			case err = <-reads:
			default:
				soon, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
				_ = client.Write(soon, small)
				cancel()
			}
		}
		if wantFault(t, "a read during a write past its deadline", err, fault.ErrTransport); !errors.Is(err, context.DeadlineExceeded) ||
			errors.Is(err, fault.ErrEnded) || errors.Is(err, fault.ErrClosed) {
			t.Errorf("the cause is not the write: %v", err)
		}
		// It does not wait for the frame that was written only in part.
		if err := client.Write(patient(t), small); !errors.Is(err, fault.ErrTransport) || !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("a write after one that was given up: %v", err)
		}

		// A peer that does not read. The system takes some of it first.
		client, _ = connect(t, kind, channel.Options{})
		soon, cancel = context.WithTimeout(context.Background(), 30*time.Millisecond)
		defer cancel()
		large := make([]byte, limit)
		for err = nil; err == nil; {
			err = client.Write(soon, large)
		}
		if wantFault(t, "a write past its deadline", err, fault.ErrLocal); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("the cause is lost: %v", err)
		}
	})
}

func TestClose(t *testing.T) {
	overEveryTransport(t, func(t *testing.T, kind address.Kind) {
		// With a farewell, while a read waits.
		client, server := connect(t, kind, channel.Options{})
		reads := make(chan error, 1)
		go func() {
			_, err := client.Read(context.Background(), limit)
			reads <- err
		}()
		heard := make(chan error, 1)
		go func() {
			_, err := server.Read()
			heard <- err
		}()
		client.Close(patience)
		if err := peer.Soon(t, "the end of the read", reads); err == nil {
			t.Error("a read outlives the close")
		}
		if err := peer.Soon(t, "the farewell", heard); !errors.Is(err, peer.ErrGoodbye) {
			t.Errorf("the server heard %v", err)
		}
		client.Close(patience)
		wantFault(t, "a write after the close", client.Write(patient(t), []byte("a")), fault.ErrTransport)

		// The peer neither reads nor answers: the farewell has its limit.
		client, _ = connect(t, kind, channel.Options{})
		writes := make(chan error, 1)
		go func() {
			var err error
			for err == nil {
				err = client.Write(context.Background(), make([]byte, limit))
			}
			writes <- err
		}()
		begin := time.Now()
		client.Close(20 * time.Millisecond)
		if took := time.Since(begin); took > 4*time.Second {
			t.Errorf("the farewell took %v", took)
		}
		wantFault(t, "a write during the close", peer.Soon(t, "the end of the write", writes), fault.ErrTransport)
	})
}
