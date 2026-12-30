package channel

import (
	"context"
	"net"
	"sync"
	"time"

	"github.com/shamir-db/shamir-db-go/internal/session/fault"
	"github.com/shamir-db/shamir-db-go/internal/session/frame"
	"github.com/shamir-db/shamir-db-go/internal/session/identity"
)

// stream is a channel over a stream of bytes.
type stream struct {
	conn net.Conn
	// raw is the connection under TLS, or conn itself. Closing it ends every call
	// at once: closing a TLS connection may wait for a peer that does not read.
	raw     net.Conn
	watch   *identity.EndWatch
	binding identity.Binding
	closing sync.Once
}

func newStream(conn, raw net.Conn, watch *identity.EndWatch, binding identity.Binding) *stream {
	return &stream{conn: conn, raw: raw, watch: watch, binding: binding}
}

func (s *stream) Binding() identity.Binding { return s.binding }

func (s *stream) abort() { _ = s.raw.Close() }

func (s *stream) Read(ctx context.Context, limit int) (payload []byte, err error) {
	err = during(ctx, s.abort, func() (err error) {
		payload, err = frame.Read(s.conn, limit)
		return err
	})
	if err != nil {
		return nil, err
	}
	return payload, nil
}

func (s *stream) Write(ctx context.Context, payload []byte) error {
	// One write for the whole frame: a farewell can not come in between.
	out, err := framed(payload)
	if err != nil {
		return err
	}
	defer clear(out)
	return during(ctx, s.abort, func() error {
		if _, err := s.conn.Write(out); err != nil {
			return fault.Wrap(fault.Transport, fault.CodeIO, "", "writing a frame failed", err)
		}
		return nil
	})
}

func (s *stream) Cut() bool { return s.watch != nil && s.watch.Cut() }

func (s *stream) Close(farewell time.Duration) {
	s.closing.Do(func() {
		if farewell > 0 {
			within(farewell, s.abort, func() {
				_, _ = s.conn.Write(frame.AppendClose(nil))
				_ = s.conn.Close()
			})
		}
		s.abort()
	})
}

// within runs op, and cut when op takes longer than limit. It returns when op
// does; cut may be at work a moment longer.
func within(limit time.Duration, cut, op func()) {
	timer := time.AfterFunc(limit, cut)
	defer timer.Stop()
	op()
}
