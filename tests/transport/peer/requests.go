package peer

import (
	"bytes"
	"encoding/hex"
	"errors"

	"github.com/shamir-db/shamir-db-go/internal/msgpack"
	"github.com/shamir-db/shamir-db-go/internal/session/frame"
	"github.com/shamir-db/shamir-db-go/internal/session/login"
)

// Session is one connection after its login.
type Session struct {
	*Conn
	Generation uint64

	server *Server
	grant  *frame.Grant
	holder holder
	next   uint64
}

// Request is one request of the client, checked.
type Request struct {
	ID   uint32
	Body []byte
}

func (s *Server) session(c *Conn, grant *frame.Grant) *Session {
	s.mu.Lock()
	defer s.mu.Unlock()
	return &Session{Conn: c, Generation: grant.Generation, server: s, grant: grant, holder: s.holder}
}

// logout is the row dbrequest-logout-own of numeric_vectors.json.
const logout = "81208100c2"

// requests reads until the client or the handler ends the connection.
func (s *Session) requests() {
	handle := s.server.Handle
	if handle == nil {
		handle = Echo
	}
	for {
		r, err := s.Request()
		if err != nil {
			return
		}
		if hex.EncodeToString(r.Body) == logout {
			s.server.ForgetSession()
			s.server.note("logout")
			// One session ended.
			_ = s.Reply(r.ID, []byte{0x81, 0x20, 0x81, 0x00, 0x01})
			// The client closes first, as the real server lets it.
			_, _ = s.Read()
			return
		}
		if handle(s, r) != nil {
			return
		}
	}
}

// Identity names the session. Tags on destructive operations are made with it.
func (s *Session) Identity() []byte { return s.grant.Identity.Bytes() }

// Echo answers with the body of the request.
func Echo(s *Session, r Request) error { return s.Reply(r.ID, r.Body) }

// Request reads the next request and checks its session, its number and its proof.
func (s *Session) Request() (Request, error) {
	outer, err := receive(s.Conn)
	if err != nil {
		return Request{}, err
	}
	envelope, _ := outer[1].([]byte)
	decoded, err := msgpack.Decode(envelope)
	if err != nil {
		return Request{}, err
	}
	items, ok := decoded.([]any)
	if !ok || len(outer) != 3 || outer[0] != uint64(4) || len(items) != 7 {
		return Request{}, errors.New("this is not a request")
	}
	digest := login.HandleDigest(s.grant.Handle)
	if !bytes.Equal(items[0].([]byte), digest[:]) || items[1] != s.grant.Generation ||
		!bytes.Equal(items[2].([]byte), s.grant.ConnectionNonce.Bytes()) || !bytes.Equal(items[3].([]byte), s.grant.GenerationNonce.Bytes()) ||
		items[4] != s.next {
		return Request{}, errors.New("a request of another session or out of its order")
	}
	id := uint32(items[5].(uint64))
	header := frame.RequestHeader{
		HandleDigest: digest, Generation: s.grant.Generation, ConnectionNonce: s.grant.ConnectionNonce,
		GenerationNonce: s.grant.GenerationNonce, Sequence: s.next, ID: frame.ID(id),
	}
	if !s.holder.verify(login.RequestTranscript(header, envelope), outer[2].([]byte)) {
		return Request{}, errors.New("a request without its proof")
	}
	s.next++
	return Request{ID: id, Body: items[6].([]byte)}, nil
}

// Reply answers the request id.
func (s *Session) Reply(id uint32, body []byte) error {
	return send(s.Conn, uint64(1), uint64(id), body)
}

// Refuse answers the request id with an error of the session layer.
func (s *Session) Refuse(id uint32, code string) error {
	return send(s.Conn, uint64(2), uint64(id), code)
}

// Push sends data to a subscription.
func (s *Session) Push(subscription, sequence uint64, data []byte) error {
	return send(s.Conn, uint64(3), msgpack.Map{
		{Key: uint64(0), Value: uint64(frame.PushEvent)}, {Key: uint64(1), Value: subscription},
		{Key: uint64(2), Value: sequence}, {Key: uint64(3), Value: data},
	})
}

// Send sends any frame.
func (s *Session) Send(items ...any) error { return send(s.Conn, items...) }
