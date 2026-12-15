package daemonapi

import "walkie/internal/delivery"

type Response struct {
	OK     bool   `json:"ok"`
	ID     string `json:"id,omitempty"`
	Status string `json:"status,omitempty"`
	Error  string `json:"error,omitempty"`
	// Text is a permission prompt's answer, allow or deny, or empty when time ran out.
	Text string `json:"text,omitempty"`
	// Items are a session's queued items, from wait or peek.
	Items []delivery.Routed `json:"items,omitempty"`
	// Keepalive marks a line an open wait sends so a dead connection is noticed.
	Keepalive bool `json:"keepalive,omitempty"`
	// Attempt is the identity of the group creation attempt this answer belongs to, so a
	// caller confirms exactly the attempt it was given.
	Attempt string `json:"attempt,omitempty"`
	// Parts carries the group creation guard's state back to the status command.
	Parts map[string]string `json:"parts,omitempty"`
	// After is the slow WhatsApp part of a request. It runs once s.mu is let go, so a slow
	// call never holds up the requests behind it.
	After func() Response `json:"-"`
	// AfterAnswer runs once the answer is written to the sender and s.mu is let go. It holds
	// the work the sender never waits for: the unread mark and the push of a sent message.
	AfterAnswer func() `json:"-"`
}

// WrongAccountRefusal is what the daemon says when the linked account is not this user's.
// Doctor gives the same words, so the two never drift apart.
const WrongAccountRefusal = "linked to another account"

// RefuseLink is the answer to a request when the link is not ours. It carries the status, so a
// sender learns the link is down from the refusal and needs no status request first.
func RefuseLink(status string) Response {
	return Response{Error: "NOT SENT: " + WrongAccountRefusal, Status: status}
}

func Fail(why string) Response { return Response{Error: why} }
