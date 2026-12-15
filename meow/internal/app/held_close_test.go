package app

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"walkie/internal/daemonapi"
	"walkie/internal/delivery"
	"walkie/internal/orderbook"
	"walkie/internal/statedir"
	"walkie/internal/wire"
)

// heldAt is when the fake Claude Code process of these tests started.
var heldAt = time.Date(2026, 12, 12, 21, 0, 0, 0, time.Local)

// heldPID is the harness-pid record of that process: this test process stands in for it, so a
// turn-end request from the test passes the same proof a real Stop hook passes.
func heldPID() string {
	return `{"pid":` + strconv.Itoa(os.Getpid()) + `,"start":` + strconv.FormatInt(heldAt.Unix(), 10) + `}`
}

// heldRig is openTwo for a Claude Code session whose running harness already ended one turn
// through walkie's Stop hook, so a --done there holds its ✅ until the next turn end.
func heldRig(t *testing.T) (*server, *fakeWA, string, string) {
	t.Helper()
	s, wa, dir, group := openTwo(t)
	d := statedir.SessionDir(dir, 1)
	statedir.WriteFile(filepath.Join(d, "harness"), "Claude Code\n")
	statedir.WriteFile(filepath.Join(d, "harness-id"), "claude-1\n")
	statedir.WriteFile(filepath.Join(d, "harness-pid"), heldPID()+"\n")
	useFakeProcs(t, map[int]fakeProc{os.Getpid(): {ppid: 1, command: "claude", start: lstart(heldAt)}})
	if got := endTurn(s, os.Getpid()); !got.OK {
		t.Fatalf("first turn end %+v", got)
	}
	return s, wa, dir, group
}

// endTurn is what walkie's Stop hook sends when a turn ends, from process pid.
func endTurn(s *server, pid int) daemonapi.Response {
	return s.handle(wire.Request{Cmd: "turnend", To: "1", CallerPID: pid, Parts: map[string]string{"session": "claude-1"}})
}

func sendDone(t *testing.T, s *server, group string) daemonapi.Response {
	t.Helper()
	// walkie send marks an agent's own text with progress=move; only that text moves a 💭.
	got := s.handle(wire.Request{Cmd: "send", To: group, Text: "answer", Parts: map[string]string{"close": "done", "progress": "move"}})
	if !got.OK || got.ID == "" {
		t.Fatalf("send --done %+v", got)
	}
	return got
}

func heldIDs(dir string) []string {
	var ids []string
	for _, h := range orderbook.ReadHeld(dir, 1) {
		ids = append(ids, h.ID)
	}
	return ids
}

func TestHeldDoneWaitsForTheTurnEnd(t *testing.T) {
	s, wa, dir, group := heldRig(t)
	got := sendDone(t, s, group)
	if got.Parts["held"] != "1" || got.Parts["closed"] != "2" {
		t.Fatalf("reply parts %+v, want held and two closed", got.Parts)
	}
	if open := s.orders.Open(dir, 1); len(open) != 0 {
		t.Fatalf("open %+v, want the answered orders out of open-orders", open)
	}
	if ids := heldIDs(dir); !slices.Equal(ids, []string{"O1", "O2"}) {
		t.Fatalf("held %q, want O1 and O2", ids)
	}
	// The 💭 leaves each order and goes once onto the answer. No ✅ yet.
	want := []string{group + " O1 ", group + " O2 ", group + " " + got.ID + " 💭"}
	r := reactionsSoon(t, wa, 3)
	slices.Sort(r)
	slices.Sort(want)
	if !slices.Equal(r, want) {
		t.Fatalf("reactions %q, want %q", r, want)
	}
	if mark := statedir.SessionFile(statedir.SessionDir(dir, 1), "status-mark"); mark != "" {
		t.Fatalf("status mark %q before the turn ended", mark)
	}
	if end := endTurn(s, os.Getpid()); !end.OK {
		t.Fatalf("turn end %+v", end)
	}
	if r := reactionsSoon(t, wa, 4); len(r) != 4 || r[3] != group+" "+got.ID+" ✅" {
		t.Fatalf("reactions %q, want ✅ on the answer last", r)
	}
	if ids := heldIDs(dir); len(ids) != 0 {
		t.Fatalf("held %q after the turn end", ids)
	}
	if mark := strings.TrimSpace(statedir.SessionFile(statedir.SessionDir(dir, 1), "status-mark")); mark != "✅" {
		t.Fatalf("status mark %q, want ✅", mark)
	}
}

// Only a turn end seen from the harness process running now proves walkie's Stop hook runs.
// Without that proof a --done closes at once, as it always did.
func TestHeldDoneNeedsProofFromTheRunningHarness(t *testing.T) {
	cases := []struct {
		name string
		file string
		body string
	}{
		{"no turn end yet", "turn-end", ""},
		{"another conversation", "harness-id", "claude-2\n"},
		{"another process", "harness-pid", `{"pid":` + strconv.Itoa(os.Getpid()+1) + `,"start":1}` + "\n"},
		{"the same pid started again", "harness-pid", `{"pid":` + strconv.Itoa(os.Getpid()) + `,"start":1}` + "\n"},
		{"another harness", "harness", "Codex\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, wa, dir, group := heldRig(t)
			path := filepath.Join(statedir.SessionDir(dir, 1), tc.file)
			if tc.body == "" {
				os.Remove(path)
			} else {
				statedir.WriteFile(path, tc.body)
			}
			got := sendDone(t, s, group)
			if got.Parts["held"] != "" {
				t.Fatalf("reply parts %+v, want no hold", got.Parts)
			}
			if ids := heldIDs(dir); len(ids) != 0 {
				t.Fatalf("held %q, want none", ids)
			}
			// As today: the 💭 comes off each order and the ✅ goes once on the answer.
			want := []string{group + " O1 ", group + " O2 ", group + " " + got.ID + " ✅"}
			r := reactionsSoon(t, wa, 3)
			slices.Sort(r)
			slices.Sort(want)
			if !slices.Equal(r, want) {
				t.Fatalf("reactions %q, want %q", r, want)
			}
		})
	}
}

// The answer takes only the 💭 of what it closed. An order it did not surely read keeps its
// own 💭, and an order from another chat keeps its 💭 there and gets its ✅ there.
func TestHeldAnswerMovesOnlyItsOwnItems(t *testing.T) {
	s, wa, dir, group := heldRig(t)
	const other = "announce@g.us"
	open := append(s.orders.Open(dir, 1),
		orderbook.OpenOrder{ID: "O3", Chat: group, Text: "unread"},
		orderbook.OpenOrder{ID: "X1", Chat: other, Text: "from the announcement"})
	if err := orderbook.WriteOrders(dir, 1, open); err != nil {
		t.Fatal(err)
	}
	putDelivery(t, dir, 1, "X1", delivery.AdmissionConfirmed)
	got := sendDone(t, s, group)
	if ids := heldIDs(dir); !slices.Equal(ids, []string{"O1", "O2", "X1"}) {
		t.Fatalf("held %q, want O1, O2 and X1", ids)
	}
	if left := s.orders.Open(dir, 1); len(left) != 1 || left[0].ID != "O3" {
		t.Fatalf("open %+v, want only the unread O3", left)
	}
	endTurn(s, os.Getpid())
	r := reactionsSoon(t, wa, 5)
	for _, x := range r {
		if strings.Contains(x, " O3 ") || strings.HasPrefix(x, other+" X1 ") && !strings.HasSuffix(x, "✅") {
			t.Fatalf("reactions %q touched the 💭 of O3 or moved X1's", r)
		}
	}
	if !slices.Contains(r, other+" X1 ✅") || !slices.Contains(r, group+" "+got.ID+" ✅") {
		t.Fatalf("reactions %q, want ✅ on X1 in its chat and on the answer", r)
	}
}

// A message that an open item still uses for its 💭 never gets the ✅: the 💭 stays for that
// item, and the ✅ goes on the held answer.
func TestHeldMarkNeverReplacesAnOpenItemsThinking(t *testing.T) {
	s, wa, dir, group := heldRig(t)
	if err := orderbook.WriteOrders(dir, 1, []orderbook.OpenOrder{{ID: "O3", Chat: group, Text: "new", Mark: "M9"}}); err != nil {
		t.Fatal(err)
	}
	held := []orderbook.HeldItem{{OpenOrder: orderbook.OpenOrder{ID: "O1", Chat: group, Mark: "M9"}, Answer: "A1", AnswerChat: group}}
	if err := orderbook.WriteHeld(dir, 1, held); err != nil {
		t.Fatal(err)
	}
	if end := endTurn(s, os.Getpid()); !end.OK {
		t.Fatalf("turn end %+v", end)
	}
	if r := reactionsSoon(t, wa, 1); !slices.Equal(r, []string{group + " A1 ✅"}) {
		t.Fatalf("reactions %q, want only ✅ on the held answer", r)
	}
}

// When the send timed out the answer may not exist, so every 💭 stays where it is until the
// turn end puts the ✅ there.
func TestHeldTimedOutSendKeepsEveryThinking(t *testing.T) {
	s, wa, dir, group := heldRig(t)
	old := sendBudget
	sendBudget = 0
	t.Cleanup(func() { sendBudget = old })
	wa.hang = true
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	got := s.handleCtx(ctx, wire.Request{Cmd: "send", To: group, Text: "answer", Parts: map[string]string{"close": "done"}})
	cancel()
	if got.ID == "" || !strings.Contains(got.Error, "may have gone out") {
		t.Fatalf("send %+v", got)
	}
	if ids := heldIDs(dir); !slices.Equal(ids, []string{"O1", "O2"}) {
		t.Fatalf("held %q, want O1 and O2", ids)
	}
	time.Sleep(50 * time.Millisecond)
	if r := reactionsSoon(t, wa, 0); len(r) != 0 {
		t.Fatalf("reactions %q before the turn end, want none", r)
	}
	wa.hang = false
	endTurn(s, os.Getpid())
	want := []string{group + " O1 ✅", group + " O2 ✅"}
	if r := reactionsSoon(t, wa, 2); !slices.Equal(r, want) {
		t.Fatalf("reactions %q, want %q", r, want)
	}
}

// Only the session's own harness may end its turn. Any other process changes nothing.
func TestTurnEndRefusesAnotherProcess(t *testing.T) {
	s, wa, dir, group := heldRig(t)
	sendDone(t, s, group)
	reactionsSoon(t, wa, 3)
	before, _ := orderbook.ReadTurnEnd(dir, 1)
	if got := endTurn(s, 9804099); got.OK {
		t.Fatalf("turn end from a stranger %+v, want a refusal", got)
	}
	if got := s.handle(wire.Request{Cmd: "turnend", To: "1", CallerPID: os.Getpid()}); got.OK {
		t.Fatalf("turn end with no session id %+v, want a refusal", got)
	}
	if ids := heldIDs(dir); len(ids) != 2 {
		t.Fatalf("held %q, want both still held", ids)
	}
	if after, _ := orderbook.ReadTurnEnd(dir, 1); after != before {
		t.Fatalf("turn end record changed to %+v", after)
	}
	time.Sleep(50 * time.Millisecond)
	if r := reactionsSoon(t, wa, 4); len(r) != 3 {
		t.Fatalf("reactions %q, want no ✅", r)
	}
}
