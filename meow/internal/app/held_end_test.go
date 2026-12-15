package app

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"walkie/internal/clienv"
	"walkie/internal/orderbook"
	"walkie/internal/statedir"
	"walkie/internal/wire"
)

// holdOne writes one held item of session 1 whose 💭 sits on the answer A1, the state a held
// --done leaves behind.
func holdOne(t *testing.T, dir, group string) {
	t.Helper()
	item := orderbook.HeldItem{OpenOrder: orderbook.OpenOrder{ID: "O1", Chat: group, Text: "fix it", Mark: "A1"}, Answer: "A1", AnswerChat: group}
	if err := orderbook.WriteHeld(dir, 1, []orderbook.HeldItem{item}); err != nil {
		t.Fatal(err)
	}
}

// tail is r from index from on, or nothing when r is shorter.
func tail(r []string, from int) []string {
	if len(r) <= from {
		return nil
	}
	return r[from:]
}

// markOf is the message that holds the 💭 of held item id.
func markOf(dir, id string) string {
	for _, h := range orderbook.ReadHeld(dir, 1) {
		if h.ID == id {
			return h.MarkMsg()
		}
	}
	return ""
}

// A plain send in the held chat moves the held 💭 onto itself, so the ✅ lands on the agent's
// latest message at the turn end. A held item from another chat keeps its 💭 where it is.
func TestPlainSendMovesHeldThinkingOnlyInItsChat(t *testing.T) {
	s, wa, dir, group := heldRig(t)
	done := sendDone(t, s, group)
	const other = "announce@g.us"
	held := append(orderbook.ReadHeld(dir, 1), orderbook.HeldItem{OpenOrder: orderbook.OpenOrder{ID: "X1", Chat: other, Text: "from the Announcement"}, Answer: done.ID, AnswerChat: group})
	if err := orderbook.WriteHeld(dir, 1, held); err != nil {
		t.Fatal(err)
	}
	before := len(reactionsSoon(t, wa, 3))
	// The plain send comes after the progress wait, so walkie sends it at once.
	old := orderbook.ProgressClock
	orderbook.ProgressClock = func() time.Time { return time.Now().Add(10 * time.Minute) }
	t.Cleanup(func() { orderbook.ProgressClock = old })
	plain := s.handle(wire.Request{Cmd: "send", To: group, Text: "one more thing", Parts: map[string]string{"progress": "move"}})
	if !plain.OK || plain.ID == "" {
		t.Fatalf("plain send %+v", plain)
	}
	moved := tail(reactionsSoon(t, wa, before+2), before)
	slices.Sort(moved)
	want := []string{group + " " + done.ID + " ", group + " " + plain.ID + " 💭"}
	if !slices.Equal(moved, want) {
		t.Fatalf("move reactions %q, want %q", moved, want)
	}
	if markOf(dir, "O1") != plain.ID || markOf(dir, "X1") != "X1" {
		t.Fatalf("marks O1 %q X1 %q, want O1 on the plain send and X1 on its own message", markOf(dir, "O1"), markOf(dir, "X1"))
	}
	endTurn(s, os.Getpid())
	closed := tail(reactionsSoon(t, wa, before+4), before+2)
	slices.Sort(closed)
	want = []string{other + " X1 ✅", group + " " + plain.ID + " ✅"}
	slices.Sort(want)
	if !slices.Equal(closed, want) {
		t.Fatalf("turn end reactions %q, want %q", closed, want)
	}
}

// A failed turn or a dead harness never ends the work the agent held, so it gets ⚠️.
func TestHarnessFailureGivesHeldItemsAWarning(t *testing.T) {
	s, wa, dir, group := heldRig(t)
	done := sendDone(t, s, group)
	before := len(reactionsSoon(t, wa, 3))
	old := harnessPush
	harnessPush = func(_, _, _, _ string, _ bool) error { return nil }
	t.Cleanup(func() { harnessPush = old })
	s.finishHarnessNotice(&cli{Env: clienv.Env{Dir: dir, Err: io.Discard}}, 1, statedir.SessionDir(dir, 1), "the turn failed")
	if r := reactionsSoon(t, wa, before+1); len(r) <= before || r[before] != group+" "+done.ID+" ⚠️" {
		t.Fatalf("reactions %q, want ⚠️ on the held answer", r)
	}
	if ids := heldIDs(dir); len(ids) != 0 {
		t.Fatalf("held %q, want none", ids)
	}
}

// exit and close end the session for good, so the held items get their ✅ first.
func TestExitAndCloseGiveHeldItemsTheirDone(t *testing.T) {
	for _, word := range []string{"exit", "close"} {
		t.Run(word, func(t *testing.T) {
			r := newExitWordRig(t)
			holdOne(t, r.dir, r.group)
			r.send(word)
			if r.sessionKept(t) {
				t.Fatalf("the session stayed; sent %q", r.wa.sentLines())
			}
			if got := reactionsSoon(t, r.wa, 1); !slices.Contains(got, r.group+" A1 ✅") {
				t.Fatalf("reactions %q, want ✅ on the held mark", got)
			}
		})
	}
}

// /new ends the conversation the items were held for, so they get their ✅.
func TestNewGivesHeldItemsTheirDone(t *testing.T) {
	nc := newCatchFixture(t)
	nc.rebindAfterTyping()
	holdOne(t, nc.dir, nc.group)
	nc.send("/new")
	if got := reactionsSoon(t, nc.wa, 1); !slices.Contains(got, nc.group+" A1 ✅") {
		t.Fatalf("reactions %q, want ✅ on the held mark", got)
	}
	if ids := heldIDs(nc.dir); len(ids) != 0 {
		t.Fatalf("held %q, want none", ids)
	}
}

// A takeover stops the old agent, so its held items get their ✅ before the stop runs.
func TestTakeoverGivesHeldItemsTheirDoneBeforeTheStop(t *testing.T) {
	s, wa, dir, group := heldRig(t)
	done := sendDone(t, s, group)
	before := len(reactionsSoon(t, wa, 3))
	s.takeovers.Register(1, "a1b2c3d4e5f6")
	// The stop itself is not run: it would signal the harness this test pretends to be.
	got := s.takeoverStop(context.Background(), wire.Request{Cmd: "takeoverstop", Parts: map[string]string{"session": "1", "token": "a1b2c3d4e5f6"}})
	if got.After == nil {
		t.Fatalf("takeover stop %+v, want the stop to follow", got)
	}
	if r := reactionsSoon(t, wa, before+1); len(r) <= before || r[before] != group+" "+done.ID+" ✅" {
		t.Fatalf("reactions %q, want ✅ on the held answer", r)
	}
	if ids := heldIDs(dir); len(ids) != 0 {
		t.Fatalf("held %q, want none", ids)
	}
}

// walkie close, exit and prune end the session from the terminal and remove its folder, held
// file and all. No turn end comes after that, so the held items get their ✅ first. An item
// from the Announcement shows it: that chat is not cleared with the parked group. Prune
// renames the folder before it ends the session, so it is its own case.
func TestTerminalCloseGivesHeldItemsTheirDone(t *testing.T) {
	for _, args := range [][]string{{"close", "1"}, {"prune", "all", "--yes"}} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			s, wa, dir, group := heldRig(t)
			serveTest(t, s, dir)
			done, other := holdAnnouncementItem(t, s, dir, group)
			before := len(reactionsSoon(t, wa, 3))
			if code, out, errOut := runTestCLI(t, dir, args...); code != 0 {
				t.Fatalf("exit %d %q %q", code, out, errOut)
			}
			got := tail(reactionsSoon(t, wa, before+2), before)
			if !slices.Contains(got, other+" X1 ✅") || !slices.Contains(got, group+" "+done+" ✅") {
				t.Fatalf("reactions after %q, want ✅ on X1 and on the held answer", got)
			}
		})
	}
}

// A close the daemon cannot serve (here WhatsApp is unlinked) must not throw the held items
// away: the session stays, held file and all, for a retry once the daemon can give the ✅.
// The session has no group, so no park would stop the close on its own.
func TestCloseKeepsHeldItemsWhenTheDaemonCannotMarkThem(t *testing.T) {
	s, wa, dir, group := heldRig(t)
	serveTest(t, s, dir)
	holdAnnouncementItem(t, s, dir, group)
	os.Remove(filepath.Join(statedir.SessionDir(dir, 1), "group"))
	wa.user = ""
	code, out, _ := runTestCLI(t, dir, "close", "1")
	if code == 0 || !strings.Contains(out, "NOT CLOSED") {
		t.Fatalf("close: exit %d %q, want NOT CLOSED", code, out)
	}
	if ids := heldIDs(dir); !slices.Contains(ids, "X1") {
		t.Fatalf("held %q after a refused close, want X1 kept", ids)
	}
}

// holdAnnouncementItem sends a held --done and adds an item from the Announcement to it. It
// returns the answer's id and the Announcement chat.
func holdAnnouncementItem(t *testing.T, s *server, dir, group string) (string, string) {
	t.Helper()
	done := sendDone(t, s, group)
	const other = "announce@g.us"
	held := append(orderbook.ReadHeld(dir, 1), orderbook.HeldItem{OpenOrder: orderbook.OpenOrder{ID: "X1", Chat: other, Text: "from the Announcement"}, Answer: done.ID, AnswerChat: group})
	if err := orderbook.WriteHeld(dir, 1, held); err != nil {
		t.Fatal(err)
	}
	return done.ID, other
}
