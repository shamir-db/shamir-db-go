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
	// calm is closed at the end of the pause that is on, and nil without one.
	calm chan struct{}
	// pauses counts them, and refusal is why the last one was made. The requests that are sent at
	// one count are a round.
	pauses  uint64
	refusal error
	// length is that of the last pause, or 0 when the server has taken a request of the round
	// before it or of the one after it.
	length time.Duration
	// back counts the refused requests that are not on their way again. Until turn is closed they
	// go before all others; it is nil without them.
	back int
	turn chan struct{}
}

// refused hears that the server had too many requests when this one of the round sent came, and
// gives the length of the pause that begins now, or 0 for none. Those of one round are refused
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

// taken hears that the server has taken a request of the round sent. An older one tells nothing
// about now: it may have been at work for long.
func (p *pace) taken(sent uint64) {
	if sent+1 >= p.pauses {
		p.length = 0
	}
}

// goOn ends the pause.
func (p *pace) goOn() {
	close(p.calm)
	p.calm = nil
}

// comesBack hears that a refused request is to be sent again, goesOn that it is on its way, or
// given up.
func (p *pace) comesBack() {
	if p.back++; p.back == 1 {
		p.turn = make(chan struct{})
	}
}

func (p *pace) goesOn() {
	if p.back--; p.back == 0 {
		close(p.turn)
		p.turn = nil
	}
}
