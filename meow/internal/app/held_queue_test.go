package app

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"walkie/internal/daemonapi"
	"walkie/internal/delivery"
	"walkie/internal/outbound"
	"walkie/internal/statedir"
	"walkie/internal/wire"
)

// queueDone sends a --done answer while the rate limit is full, so it waits in the outbox,
// then lets sends go again.
func queueDone(t *testing.T, s *server, group string) daemonapi.Response {
	t.Helper()
	s.limit = delivery.NewLimiter(0, 0, 0)
	got := s.handle(wire.Request{Cmd: "send", To: group, Text: "answer", Parts: map[string]string{"close": "done", "progress": "move"}})
	if !got.OK || got.Status != "queued" {
		t.Fatalf("send --done %+v, want it queued", got)
	}
	s.limit = delivery.NewLimiter(60, 20, 60)
	return got
}

// sendHeldQueued sends the answer waiting in the outbox, the way the outbox loop does.
func sendHeldQueued(t *testing.T, s *server) {
	t.Helper()
	it, _, _, _ := s.pickNext(time.Now())
	if it == nil {
		t.Fatal("no queued answer")
	}
	if after := s.sendPicked(*it, nil, "", time.Now()); after != nil {
		after()
	}
}

func sortedReactions(t *testing.T, wa *fakeWA, want int) []string {
	t.Helper()
	r := reactionsSoon(t, wa, want)
	slices.Sort(r)
	return r
}

func statusMark(dir string) string {
	return strings.TrimSpace(statedir.SessionFile(statedir.SessionDir(dir, 1), "status-mark"))
}

func TestQueuedDoneHoldsWhileItsTurnRuns(t *testing.T) {
	s, wa, dir, group := heldRig(t)
	got := queueDone(t, s, group)
	if got.Parts["held"] != "1" {
		t.Fatalf("queued reply parts %+v, want held", got.Parts)
	}
	sendHeldQueued(t, s)
	if ids := heldIDs(dir); !slices.Equal(ids, []string{"O1", "O2"}) {
		t.Fatalf("held %q, want O1 and O2", ids)
	}
	want := []string{group + " " + got.ID + " 💭", group + " O1 ", group + " O2 "}
	slices.Sort(want)
	if r := sortedReactions(t, wa, 3); !slices.Equal(r, want) {
		t.Fatalf("reactions %q, want %q", r, want)
	}
	if mark := statusMark(dir); mark != "" {
		t.Fatalf("status mark %q before the turn ended", mark)
	}
	endTurn(s, os.Getpid())
	if r := reactionsSoon(t, wa, 4); r[3] != group+" "+got.ID+" ✅" {
		t.Fatalf("reactions %q, want ✅ on the answer at the turn end", r)
	}
}

// A turn that ended while the answer still waited sends no Stop for it, so the answer closes
// its orders as soon as it goes out, and the session shows done.
func TestQueuedDoneClosesAtOnceWhenItsTurnAlreadyEnded(t *testing.T) {
	s, wa, dir, group := heldRig(t)
	got := queueDone(t, s, group)
	if end := endTurn(s, os.Getpid()); !end.OK {
		t.Fatalf("turn end %+v", end)
	}
	sendHeldQueued(t, s)
	if ids := heldIDs(dir); len(ids) != 0 {
		t.Fatalf("held %q, want none", ids)
	}
	want := []string{group + " " + got.ID + " ✅", group + " O1 ", group + " O2 "}
	slices.Sort(want)
	if r := sortedReactions(t, wa, 3); !slices.Equal(r, want) {
		t.Fatalf("reactions %q, want %q", r, want)
	}
	if mark := statusMark(dir); mark != "✅" {
		t.Fatalf("status mark %q, want ✅", mark)
	}
}

// Without proof that the Stop hook runs, a queued --done closes on send, as it always did.
func TestQueuedDoneInASessionThatDoesNotHold(t *testing.T) {
	s, wa, dir, group := openTwo(t)
	got := queueDone(t, s, group)
	if got.Parts["held"] != "" {
		t.Fatalf("queued reply parts %+v, want no hold", got.Parts)
	}
	sendHeldQueued(t, s)
	if ids := heldIDs(dir); len(ids) != 0 {
		t.Fatalf("held %q, want none", ids)
	}
	want := []string{group + " " + got.ID + " ✅", group + " O1 ", group + " O2 "}
	slices.Sort(want)
	if r := sortedReactions(t, wa, 3); !slices.Equal(r, want) {
		t.Fatalf("reactions %q, want %q", r, want)
	}
}

// An answer that never goes out writes no held line: its orders open again, so the Stop hook
// asks the agent for the answer.
func TestSetAsideQueuedDoneWritesNoHeldLine(t *testing.T) {
	s, _, dir, group := heldRig(t)
	queueDone(t, s, group)
	outbound.SetAsideGroup(s.dir, &s.orders, s.out, 1, group, "the chat was cleared by /new")
	if ids := heldIDs(dir); len(ids) != 0 {
		t.Fatalf("held %q, want none", ids)
	}
	open := s.orders.Open(dir, 1)
	if len(open) != 2 || open[0].QueuedAnswer != "" || open[1].QueuedAnswer != "" {
		t.Fatalf("open %+v, want both orders open again", open)
	}
}

// A queued answer that told walkie send it would hold, but closes at once because the proof
// changed before it went out (the harness restarted), still marks the session done.
func TestQueuedDoneThatStopsHoldingStillMarksDone(t *testing.T) {
	s, _, dir, group := heldRig(t)
	if got := queueDone(t, s, group); got.Parts["held"] != "1" {
		t.Fatalf("queued reply parts %+v, want held", got.Parts)
	}
	statedir.WriteFile(filepath.Join(statedir.SessionDir(dir, 1), "harness-id"), "claude-2\n")
	sendHeldQueued(t, s)
	if ids := heldIDs(dir); len(ids) != 0 {
		t.Fatalf("held %q, want none", ids)
	}
	if mark := statusMark(dir); mark != "✅" {
		t.Fatalf("status mark %q, want ✅", mark)
	}
}
