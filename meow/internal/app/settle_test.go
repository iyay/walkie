package app

import (
	"bytes"
	"slices"
	"strings"
	"testing"

	"walkie/internal/delivery"
	"walkie/internal/outbound"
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
}

func TestSettleWithNothingOpenOrABadSessionChangesNothing(t *testing.T) {
	s, _, dir := newTestServer(t)
	liveSession(t, dir, 1, ownGroup(t, s))
	if got := s.handle(wire.Request{Cmd: "settle", To: "1"}); !got.OK {
		t.Fatalf("nothing open: %+v", got)
	}
	if got := s.handle(wire.Request{Cmd: "settle", To: "x"}); got.OK {
		t.Fatalf("bad session: %+v", got)
	}
}

func TestSettleCommandRefusesBadArguments(t *testing.T) {
	dir := t.TempDir()
	var out, errs bytes.Buffer
	c := newCLI(dir)
	c.Out, c.Err = &out, &errs
	for _, args := range [][]string{nil, {"x"}, {"1", "2"}} {
		if code := outbound.Settle(&c.Env, args); code != 2 {
			t.Fatalf("args %q: exit %d", args, code)
		}
	}
	if code := outbound.Settle(&c.Env, []string{"9"}); code != 2 || !strings.Contains(errs.String(), "session #9 does not exist") {
		t.Fatalf("missing session: exit %d, %q", code, errs.String())
	}
}
