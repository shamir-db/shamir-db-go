// Package frame holds the frames of the login and of the session: the length
// prefix, the strict readers of what the server sends and the writers of what
// the client sends.
package frame

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"slices"

	"github.com/shamir-db/shamir-db-go/internal/session/fault"
)

// Largest payload of a frame. The frame that opens the session already falls
// under the second limit: it carries the field names of the databases.
const (
	MaxBeforeLogin = 4 << 10
	MaxAfterLogin  = 16 << 20
)

const prefixBytes = 4

// Append adds the length prefix and the payload to dst. An empty payload is
// refused: length zero closes the connection.
func Append(dst, payload []byte, limit int) ([]byte, error) {
	if len(payload) == 0 {
		return dst, fault.New(fault.Local, fault.CodeInput, "", "a frame needs a payload")
	}
	if len(payload) > limit {
		return dst, tooLarge(fault.Local, uint64(len(payload)), limit)
	}
	dst = slices.Grow(dst, prefixBytes+len(payload))
	dst = binary.BigEndian.AppendUint32(dst, uint32(len(payload)))
	return append(dst, payload...), nil
}

// AppendClose adds the frame that announces a close.
func AppendClose(dst []byte) []byte { return append(dst, 0, 0, 0, 0) }

// firstRead bounds the memory taken before the peer sent anything.
const firstRead = 4 << 10

// Read takes one frame from a byte stream. After any error the stream may
// stand inside a frame: close the connection. fault.ErrClosed is a close the
// peer announced with an empty frame, fault.ErrEnded an end of the stream
// between two frames.
func Read(r io.Reader, limit int) ([]byte, error) {
	var prefix [prefixBytes]byte
	if n, err := io.ReadFull(r, prefix[:]); err != nil {
		if n == 0 && errors.Is(err, io.EOF) {
			return nil, fault.New(fault.Transport, fault.CodeEnded, "", "the connection ended between two frames")
		}
		return nil, broken(err)
	}
	size, err := checkLength(prefix, limit)
	if err != nil {
		return nil, err
	}
	// The buffer grows with what arrives, not with what the prefix promises.
	body := make([]byte, 0, min(size, firstRead))
	for len(body) < size {
		have := len(body)
		more := min(size-have, max(have, firstRead))
		body = slices.Grow(body, more)
		n, err := io.ReadFull(r, body[have:have+more])
		body = body[:have+n]
		if err != nil {
			return nil, broken(err)
		}
	}
	return body, nil
}

// Message takes the one frame of a WebSocket message. The payload shares the
// memory of message.
func Message(message []byte, limit int) ([]byte, error) {
	if len(message) < prefixBytes {
		return nil, fault.New(fault.Protocol, fault.CodeTruncated, "", "the message is shorter than a length prefix")
	}
	size, err := checkLength([prefixBytes]byte(message), limit)
	if err != nil {
		return nil, err
	}
	if body := message[prefixBytes:]; len(body) == size {
		return body, nil
	}
	return nil, fault.New(fault.Protocol, fault.CodeTruncated, "", "the message is not exactly one frame")
}

func checkLength(prefix [prefixBytes]byte, limit int) (int, error) {
	size := binary.BigEndian.Uint32(prefix[:])
	if size == 0 {
		return 0, closed()
	}
	if uint64(size) > uint64(limit) {
		return 0, tooLarge(fault.Protocol, uint64(size), limit)
	}
	return int(size), nil
}

func closed() error {
	return fault.New(fault.Transport, fault.CodeClosed, "", "the peer announced the end of the connection")
}

func broken(err error) error {
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return fault.Wrap(fault.Transport, fault.CodeTruncated, "", "the frame did not arrive whole", io.ErrUnexpectedEOF)
	}
	return fault.Wrap(fault.Transport, fault.CodeIO, "", "reading a frame failed", err)
}

func tooLarge(kind fault.Kind, size uint64, limit int) *fault.Error {
	return fault.New(kind, fault.CodeTooLarge, "", fmt.Sprintf("a frame of %d bytes, the limit is %d", size, limit))
}
