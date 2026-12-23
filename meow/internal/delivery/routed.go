// Package delivery decides which session an incoming WhatsApp message reaches, and what
// may go out: the item a session is handed, the send gates, the limiter and the outbox.
// It also keeps the record of each handoff to a harness.
package delivery

import "walkie/internal/wire"

// Routed is one item for one session: what kind it is, and the text the session sees.
type Routed struct {
	Members    []Routed         `json:"members,omitempty"`
	Attachment *wire.Attachment `json:"attachment,omitempty"`
	Forwarded  bool             `json:"forwarded,omitempty"`
	N          int              `json:"n"`
	// Chat is the chat the item arrived in: the session group, or a bound channel like
	// the Announcement. Old queue lines have none and keep the session group.
	Chat string `json:"chat,omitempty"`
	Kind string `json:"kind"`
	ID   string `json:"id"`
	Time int64  `json:"time,omitempty"`
	Text string `json:"text,omitempty"`
	// Written is when the user wrote a message they scheduled, and 0 for every other item. Time
	// is then when it was due.
	Written int64 `json:"written,omitempty"`
	// Target is the message a reaction is on.
	Target string `json:"target,omitempty"`
	// Quoted is the message a swipe-reply quotes, so the agent knows which question it answers.
	Quoted string `json:"quoted,omitempty"`
	// PeerSource and PeerWorkspace say which agent sent a PEER item, so a receiving agent can
	// answer it as context and never as a user order.
	PeerSource    int    `json:"peer_from,omitempty"`
	PeerWorkspace string `json:"peer_workspace,omitempty"`
	// Note is what the sending agent adds to a relayed order. It stays apart from Text, so it never reads as the user's words.
	Note string `json:"note,omitempty"`
	// Steer marks an order the user sent to cut the agent's running turn, so it goes out first.
	Steer bool `json:"steer,omitempty"`
	// Quiet marks a peer item that is only news. It wakes nobody and waits until an item that
	// does wake the session goes out, then rides along in the same batch.
	Quiet bool `json:"quiet,omitempty"`
}
