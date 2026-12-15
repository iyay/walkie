package app

import (
	"context"
	"strings"
	"sync"
	"testing"

	"go.mau.fi/whatsmeow"
	"walkie/internal/chatgroups"
	"walkie/internal/daemonapi"
	"walkie/internal/wire"
)

// guardedServer is a test server whose WhatsApp refuses group creation the way a rate limit
// does, and counts how often it was asked.
type guardedServer struct {
	*server
	wa    *fakeWA
	dir   string
	calls int
	// answer lets one test replace the outcome entirely.
	answer func() (string, error)
}

func newGuardedServer(t *testing.T) *guardedServer {
	t.Helper()
	s, wa, dir := newTestServer(t)
	g := &guardedServer{server: s, wa: wa, dir: dir}
	g.answer = func() (string, error) { return "", whatsmeow.ErrIQRateOverLimit }
	wa.makeGroup = func() (string, error) {
		g.calls++
		return g.answer()
	}
	return g
}

// ask sends one daemon request, the way a caller does.
func (g *guardedServer) ask(t *testing.T, r wire.Request) daemonapi.Response {
	t.Helper()
	return g.handle(r)
}

func TestGroupCreateBoundaryOneCreatePerRateLimit(t *testing.T) {
	g := newGuardedServer(t)
	// The first caller sees the rate limit and starts the cooldown.
	resp := g.ask(t, wire.Request{Cmd: "mkgroup", Name: "Work"})
	if resp.OK || !strings.Contains(resp.Error, "rate-limited") {
		t.Fatalf("first create: %+v", resp)
	}
	// Interleaved callers of both operations are refused without touching WhatsApp again.
	for _, cmd := range []string{"mkgroup", "mkcommunity", "mkgroup"} {
		blocked := g.ask(t, wire.Request{Cmd: cmd, Name: "Again"})
		if blocked.OK || !strings.Contains(blocked.Error, "blocked until") {
			t.Fatalf("%s during cooldown: %+v", cmd, blocked)
		}
	}
	if g.calls != 1 {
		t.Fatalf("WhatsApp was asked %d times, want exactly 1", g.calls)
	}
	// Unrelated work still runs: the guard covers creation, not the daemon.
	if status := g.ask(t, wire.Request{Cmd: "status"}); !status.OK {
		t.Fatalf("status during cooldown: %+v", status)
	}
}

func TestGroupCreateBoundaryConcurrentCallers(t *testing.T) {
	g := newGuardedServer(t)
	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			g.handle(wire.Request{Cmd: "mkgroup", Name: "Same"})
		}(i)
	}
	wg.Wait()
	// The daemon serialises requests, so the guard sees one intent and refuses the rest.
	if g.calls != 1 {
		t.Fatalf("concurrent callers asked WhatsApp %d times, want 1", g.calls)
	}
}

func TestGroupCreateBoundaryHoldsUncertainOutcomes(t *testing.T) {
	g := newGuardedServer(t)
	// An answer that is neither a rate limit nor a refusal leaves the attempt open: the group
	// may exist, so nothing may try again.
	g.answer = func() (string, error) { return "", context.DeadlineExceeded }
	first := g.ask(t, wire.Request{Cmd: "mkgroup", Name: "Work"})
	if first.OK || !strings.Contains(first.Error, "unknown") || !strings.Contains(first.Error, "group-create resolve") {
		t.Fatalf("uncertain outcome: %+v", first)
	}
	second := g.ask(t, wire.Request{Cmd: "mkgroup", Name: "Again"})
	if second.OK || !strings.Contains(second.Error, "unresolved") {
		t.Fatalf("second create after an uncertain one: %+v", second)
	}
	if g.calls != 1 {
		t.Fatalf("WhatsApp was asked %d times, want 1", g.calls)
	}
	// A definite refusal is not an unknown outcome: it made nothing, so the attempt clears.
	g2 := newGuardedServer(t)
	g2.answer = func() (string, error) { return "", &whatsmeow.IQError{Code: 400, Text: "bad-request"} }
	if resp := g2.ask(t, wire.Request{Cmd: "mkgroup", Name: "Bad"}); resp.OK {
		t.Fatalf("a refusal must not look like success: %+v", resp)
	}
	guard := chatgroups.NewCreationStore(g2.dir, g2.phone)
	if loaded, err := guard.Load(); err != nil || loaded.Attempt != "" {
		t.Fatalf("a refusal must clear its attempt: %+v %v", loaded, err)
	}
}

func TestGroupCreateBoundaryNeedsTheExactConfirmation(t *testing.T) {
	g := newGuardedServer(t)
	g.answer = func() (string, error) { return "120363000000000001@g.us", nil }
	// A create that works returns its attempt, and the guard keeps it until the caller
	// confirms the group is saved.
	resp := g.ask(t, wire.Request{Cmd: "mkgroup", Name: "Work"})
	if !resp.OK || resp.Attempt == "" || resp.ID == "" {
		t.Fatalf("successful create: %+v", resp)
	}
	// A different attempt clears nothing.
	if wrong := g.ask(t, wire.Request{Cmd: "groupregistered", To: "gc_other"}); wrong.OK {
		t.Fatalf("a foreign confirmation must be refused: %+v", wrong)
	}
	if right := g.ask(t, wire.Request{Cmd: "groupregistered", To: resp.Attempt}); !right.OK {
		t.Fatalf("confirmation: %+v", right)
	}
	guard := chatgroups.NewCreationStore(g.dir, g.phone)
	if loaded, err := guard.Load(); err != nil || loaded.Attempt != "" {
		t.Fatalf("the guard should be clear after confirmation: %+v %v", loaded, err)
	}
	// And the next create is permitted again.
	g.answer = func() (string, error) { return "120363000000000002@g.us", nil }
	if next := g.ask(t, wire.Request{Cmd: "mkgroup", Name: "Next"}); !next.OK {
		t.Fatalf("create after confirmation: %+v", next)
	}
}

// makeGroup is a group created the way a caller does it now: the daemon fences the attempt
// until the caller confirms the group is durably registered.
func makeGroup(t *testing.T, s *server, name string) string {
	t.Helper()
	resp := s.handle(wire.Request{Cmd: "mkgroup", Name: name})
	if resp.ID == "" {
		t.Fatalf("mkgroup %q: %+v", name, resp)
	}
	if resp.Attempt != "" {
		if ok := s.handle(wire.Request{Cmd: "groupregistered", To: resp.Attempt}); !ok.OK {
			t.Fatalf("groupregistered %q: %+v", name, ok)
		}
	}
	return resp.ID
}
