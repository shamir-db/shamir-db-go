package channel

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"sync"
	"time"

	"github.com/shamir-db/shamir-db-go/internal/session/fault"
	"github.com/shamir-db/shamir-db-go/internal/session/frame"
	"github.com/shamir-db/shamir-db-go/internal/session/identity"
)

// stream is a channel over a stream of bytes.
type stream struct {
	conn io.ReadWriteCloser
	// raw is the connection under TLS, or conn itself. Closing it ends every call
	// at once: closing a TLS connection may wait for a peer that does not read.
	raw     io.Closer
	watch   *identity.EndWatch
	binding identity.Binding
	ending  ending
	closing sync.Once
}

func newStream(conn io.ReadWriteCloser, raw io.Closer, watch *identity.EndWatch, binding identity.Binding) *stream {
	return &stream{conn: conn, raw: raw, watch: watch, binding: binding}
}

func (s *stream) Binding() identity.Binding { return s.binding }

func (s *stream) abort(cause *fault.Error) {
	s.ending.set(cause)
	_ = s.raw.Close()
}

func (s *stream) Read(ctx context.Context, limit int) (payload []byte, err error) {
	err = during(ctx, readGivenUp, s.abort, func() (err error) {
		payload, err = frame.Read(s.conn, limit)
		return s.ending.of(err)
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
	return during(ctx, writeGivenUp, s.abort, func() error {
		if _, err := s.conn.Write(out); err != nil {
			return s.ending.of(fault.Wrap(fault.Transport, fault.CodeIO, "", "writing a frame failed", err))
		}
		return nil
	})
}

func (s *stream) Cut() bool { return s.watch != nil && s.watch.Cut() }

func (s *stream) Close(farewell time.Duration) {
	s.closing.Do(func() {
		s.ending.set(closedHere)
		if farewell > 0 {
			within(farewell, s.raw, func() {
				_, _ = s.conn.Write(frame.AppendClose(nil))
				_ = s.conn.Close()
			})
		}
		_ = s.raw.Close()
	})
}

// foreign is the stream of a QUIC connection. A write that fails with net.ErrClosed says to
// the login and to the link that the reader knows why. That is so for io.EOF of a QUICConn.
// Everything else that the libraries call net.ErrClosed is hidden: the reader may not know it.
type foreign struct{ QUICConn }

func (f foreign) Write(p []byte) (int, error) {
	n, err := f.QUICConn.Write(p)
	switch {
	case errors.Is(err, io.EOF):
		err = fmt.Errorf("the connection has ended: %w", net.ErrClosed)
	case errors.Is(err, net.ErrClosed):
		err = gone{err}
	}
	return n, err
}

// gone is an error that errors.Is finds nothing in, and errors.As all that is there.
type gone struct{ cause error }

func (g gone) Error() string { return g.cause.Error() }

func (g gone) As(target any) bool { return errors.As(g.cause, target) }

// aborter ends a QUIC connection as raw of a stream has to.
type aborter struct{ conn QUICConn }

func (a aborter) Close() error {
	a.conn.Abort()
	return nil
}

// within runs op, and closes raw under it when op takes longer than limit.
func within(limit time.Duration, raw io.Closer, op func()) {
	timer := time.AfterFunc(limit, func() { _ = raw.Close() })
	defer timer.Stop()
	op()
}
