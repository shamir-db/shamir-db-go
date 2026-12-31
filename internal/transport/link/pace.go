package link

import "time"

// The server lets 500 requests of a session pass in a second, and as many at once after a rest.
// It refuses the next one before it looks into it, and leaves the connection open: in
// shamir-connect dispatch_request_view (server/infra/dispatch.rs) asks the session
// (server/state/session.rs) before it calls the handler, and in shamir-sync the loop of the
// requests (sync/connection/request_loop.rs) closes after other codes only.
//
// So the link is quiet for a moment then. In a tenth of a second the server makes room for 50.
const (
	firstPause   = 100 * time.Millisecond
	longestPause = time.Second
)

// pace is when the requests of a link may go. The mutex of the link is for it.
type pace struct {
	// calm is closed at the end of the pause that is on, and nil without one. refusal is why it
	// was made.
	calm    chan struct{}
	refusal error
	// pauses counts them. A request keeps the count of the moment in which it was sent.
	pauses uint64
	// length is that of the last pause, or 0 when the server has taken a request since.
	length time.Duration
}

// refused hears that the server had too many requests when this one came, and gives the length
// of the pause that begins now, or 0 for none. Those that were on their way together are refused
// together, and that is one pause, not a longer one for each of them.
func (p *pace) refused(sent uint64, refusal error) time.Duration {
	if p.calm != nil || sent != p.pauses {
		return 0
	}
	p.length = min(max(firstPause, 2*p.length), longestPause)
	p.calm, p.refusal = make(chan struct{}), refusal
	p.pauses++
	return p.length
}

// taken hears that the server has taken a request. One from before the last pause tells nothing
// about now.
func (p *pace) taken(sent uint64) {
	if sent == p.pauses {
		p.length = 0
	}
}

// goOn ends the pause.
func (p *pace) goOn() {
	close(p.calm)
	p.calm, p.refusal = nil, nil
}
