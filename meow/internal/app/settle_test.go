package app

import (
	"slices"
	"testing"

	"walkie/internal/delivery"
	"walkie/internal/wire"
)

func TestSettleClosesReactionsAndLeavesOrdersOpen(t *testing.T) {
	s, wa, dir := newTestServer(t)
	group := ownGroup(t, s)
	liveSession(t, dir, 1, group)
	s.onMessage(wire.InMsg{Chat: firstGroup, ID: "O1", Text: "fix the build"})
	s.q.Append(s.dir, delivery.Routed{N: 1, Kind: "REACTION", ID: "R1", Target: "M1", Text: "👍"})
	s.handle(delivered("1", "O1", "R1"))

	if got := s.handle(wire.Request{Cmd: "settle", To: "1"}); !got.OK {
		t.Fatalf("settle %+v", got)
	}
	// The reaction joined O1's 💭, so its close leaves that 💭 for the open order.
	want := []string{group + " O1 💭"}
	if got := quietReactions(t, wa, 1); !slices.Equal(got, want) {
		t.Fatalf("reactions %q, want %q", got, want)
	}
	open := s.orders.Open(s.dir, 1)
	if len(open) != 1 || open[0].ID != "O1" {
		t.Fatalf("open %+v, want the order left", open)
	}
	if len(wa.sent) != 0 {
		t.Fatalf("sent %+v, settle sends no message", wa.sent)
	}

	// A lone reaction whose 💭 moved onto an agent message gets its check there.
	s, wa, dir = newTestServer(t)
	group = ownGroup(t, s)
	liveSession(t, dir, 1, group)
	s.recordOrders(1, []delivery.Routed{{Kind: "REACTION", ID: "R1", Target: "T1"}})
	reactionsSoon(t, wa, 1)
	s.moveThinking(1, group, "M1")
	reactionsSoon(t, wa, 3)
	clearReactions(wa)
	s.settleReactions(1)
	if got := quietReactions(t, wa, 1); !slices.Equal(got, []string{group + " M1 ✅"}) {
		t.Fatalf("reactions %q, want the check on M1", got)
	}
}
