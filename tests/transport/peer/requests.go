package peer

import (
	"bytes"
	"encoding/hex"
	"errors"
	"fmt"
	"sync"

	"github.com/shamir-db/shamir-db-go/internal/msgpack"
	"github.com/shamir-db/shamir-db-go/internal/session/frame"
	"github.com/shamir-db/shamir-db-go/internal/session/login"
	"github.com/shamir-db/shamir-db-go/internal/wire"
)

// Session is one connection after its login.
type Session struct {
	*Conn
	Generation uint64

	server *Server
	grant  *frame.Grant
	holder holder
	next   uint64
	// changing are both nonces of a change of the password.
	changing []byte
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
		if full := s.server.Full; full != nil && full(r) {
			if s.Refuse(r.ID, "rate_limited") != nil {
				return
			}
			continue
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

// Once is for Full: each request is refused when it comes, and taken when the same comes again
// as the next one.
func Once() func(r Request) bool {
	var mu sync.Mutex
	var last []byte
	return func(r Request) bool {
		mu.Lock()
		defer mu.Unlock()
		if last != nil && bytes.Equal(last, r.Body) {
			last = nil
			return false
		}
		last = r.Body
		return true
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

// Tree is an object of the numeric wire: pairs of a number and a value. An int stands for the
// unsigned number that the wire has.
func Tree(pairs ...any) msgpack.Map {
	unsigned := func(v any) any {
		if number, isInt := v.(int); isInt {
			return uint64(number)
		}
		return v
	}
	tree := msgpack.Map{}
	for i := 0; i < len(pairs); i += 2 {
		tree = append(tree, msgpack.Entry{Key: unsigned(pairs[i]), Value: unsigned(pairs[i+1])})
	}
	return tree
}

// Member gives a member of a Tree by the numbers that lead to it, or nil.
func Member(tree any, numbers ...int) any {
	for _, number := range numbers {
		entries, _ := tree.(msgpack.Map)
		tree = nil
		for _, entry := range entries {
			if entry.Key == any(uint64(number)) {
				tree = entry.Value
			}
		}
	}
	return tree
}

// Asked is a request that was read: its number and its members.
type Asked struct {
	*Session
	ID      uint32
	Kind    uint64
	Members any
}

// Numeric is a Handle that gives requests as trees. answer runs on the goroutine of the
// connection and gives the reply, or nil for none; an error ends the connection. A ping is
// answered without it.
func Numeric(answer func(a *Asked) (reply any, err error)) func(s *Session, r Request) error {
	return func(s *Session, r Request) error {
		decoded, err := wire.DecodeRequest(r.Body)
		if err != nil {
			return err
		}
		a := &Asked{Session: s, ID: r.ID}
		switch decoded := decoded.(type) {
		case uint64:
			a.Kind = decoded
		case msgpack.Map:
			if len(decoded) != 1 {
				return errors.New("a request with several names")
			}
			a.Kind, _ = decoded[0].Key.(uint64)
			a.Members = decoded[0].Value
		}
		const ping, pong = 0, uint64(0)
		if a.Kind == ping {
			return a.Answer(pong)
		}
		reply, err := answer(a)
		if err != nil || reply == nil {
			return err
		}
		return a.Answer(reply)
	}
}

// Answer sends a reply.
func (a *Asked) Answer(reply any) error {
	body, err := msgpack.Encode(reply)
	if err != nil {
		// An error would only end the connection, and the test would take that for a cut.
		panic(fmt.Sprintf("the test makes a reply that can not be written: %v", err))
	}
	return a.Reply(a.ID, body)
}

// Last sends the reply to a request that has ended the session, as the real server does it: it
// answers nothing more and lets the client close first. A client that does not know of the end
// sends a frame instead: before the server closes then, it does what comes next.
func (a *Asked) Last(reply any, next ...func()) error {
	a.server.ForgetSession()
	if err := a.Answer(reply); err != nil {
		return err
	}
	_, _ = a.Read()
	for _, do := range next {
		do()
	}
	return errors.New("the session is over")
}

// Numbers of a batch.
const (
	requestExecute = 2
	replyBatch     = 3
	replyFault     = 14
)

// Operation is the one operation of a batch, its number and its members.
func (a *Asked) Operation() (number uint64, members any) {
	queries, _ := Member(a.Members, 2, 7).(msgpack.Map)
	if a.Kind != requestExecute || len(queries) != 1 {
		return 0, nil
	}
	operation, _ := Member(queries[0].Value, 0).(msgpack.Map)
	if len(operation) != 1 {
		return 0, nil
	}
	number, _ = operation[0].Key.(uint64)
	return number, operation[0].Value
}

// Batch is the reply to a batch whose one operation has this record.
func Batch(record any) msgpack.Map {
	result := Tree(1, []any{record})
	return Tree(replyBatch, Tree(0, Tree(0, 1, 1, Tree(0, result), 2, []any{[]any{uint64(0)}}, 4, 5)))
}

// Refusal is the reply with this code of a fault.
func Refusal(code int) msgpack.Map { return Tree(replyFault, Tree(0, code)) }
