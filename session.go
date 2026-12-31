package shamir

import (
	"math"
	"time"
)

// Session is what the client knows of its server and of its own session there.
type Session struct {
	// Account is the user of the session, as the server writes the name.
	Account string
	// Pin is that of the key with which the server has proved at the login that it is the right
	// one.
	Pin Pin
	// Change is set when the server was changing its key at the login: Pin is that of the new
	// one then.
	Change *KeyChange
	// QueryVersion is the version of the query language that both sides speak.
	QueryVersion int
	// Ends is when the server ends the session at the latest. The next request after that logs
	// in anew, and transactions, cursors and subscriptions end.
	Ends time.Time
}

// KeyChange is a change of the key of a server that the old key has signed.
type KeyChange struct {
	// Previous is the pin of the old key.
	Previous Pin
	// TransitionUntilNS is the exact signed rotation deadline in Unix nanoseconds.
	TransitionUntilNS uint64
	// Until is the end of the time in which the change can still be proved to somebody who has
	// only the old pin. After it he is refused with ErrPinMismatch.
	Until time.Time
}

// Session tells of the session of the last login, also when that has ended meanwhile. It asks
// nobody.
//
// A program that has the pin of its server in a configuration looks here for a change of the
// key, because WithPin alone stays what it is:
//
//	client, err := shamir.Open(ctx, addr, credentials, shamir.WithPin(pin), shamir.TrustRotation())
//	...
//	if session := client.Session(); session.Change != nil {
//		log.Printf("the pin of the server has to be %v before %v", session.Pin, session.Change.Until)
//	}
//
// It sees the Change with the old pin and with the new one. Without TrustRotation the old pin is
// refused at once, with ErrPinRotated and the new one in Error.ServerPin. A server whose key was
// replaced without such a time, as `shamir-server replace-server-key` does it, says nothing
// before: the login fails with ErrPinMismatch, and the administrator has the new pin.
func (c *Client) Session() Session {
	session := c.exchange.Current().Session()
	told := Session{
		Account: session.Account(), Pin: Pin(session.Pin()), QueryVersion: int(session.QueryVersion()), Ends: timeOf(session.ExpiresAtNS()),
	}
	if change := session.Change(); change != nil {
		told.Change = &KeyChange{Previous: Pin(change.PreviousPin), TransitionUntilNS: change.UntilNS, Until: timeOf(change.UntilNS)}
	}
	return told
}

func timeOf(nanoseconds uint64) time.Time {
	return time.Unix(0, int64(min(nanoseconds, math.MaxInt64)))
}
