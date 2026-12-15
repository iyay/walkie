package app

import (
	"testing"

	"walkie/internal/delivery"
	"walkie/internal/wire"
)

// Each inbound message, reaction and send reads the session folders once: a read walks every
// session under the daemon lock, and these come in all day.
func TestInboundMessageReadsSessionsOnce(t *testing.T) {
	s, _, _, ws := announcementRig(t)
	// The Announcement is not in the made-groups set, so every check has to read the sessions.
	worker := ws.Announcement
	for name, event := range map[string]func(){
		"message":  func() { s.onMessage(wire.InMsg{Kind: "message", Chat: worker, ID: "S1", Text: "go"}) },
		"reaction": func() { s.onReaction(wire.InMsg{Chat: worker, ID: "S2", Target: "OWN1", Text: "👍"}) },
		"send":     func() { s.handle(wire.Request{Cmd: "send", To: worker, Text: "hi"}) },
	} {
		before := delivery.SessionScans.Load()
		event()
		if got := delivery.SessionScans.Load() - before; got != 1 {
			t.Errorf("%s read the sessions %d times, want 1", name, got)
		}
	}
}
