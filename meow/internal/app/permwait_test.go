package app

import (
	"bufio"
	"encoding/json"
	"net"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"walkie/internal/permission"
	"walkie/internal/wire"
)

// permConn opens a permission wait for message id in session n.
func permConn(t *testing.T, sock string, n, id, secs string) (net.Conn, *bufio.Reader) {
	t.Helper()
	c, err := net.Dial("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	json.NewEncoder(c).Encode(wire.Request{Cmd: "permwait", To: n, ID: id, Text: secs})
	return c, bufio.NewReader(c)
}

// sentTexts reads what the fake account sent, under the lock every send takes.
func sentTexts(s *server, wa *fakeWA) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return strings.Join(wa.sent, "\n")
}

// waitSent waits until the account sent a text holding want.
func waitSent(t *testing.T, s *server, wa *fakeWA, want string) {
	t.Helper()
	for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		if strings.Contains(sentTexts(s, wa), want) {
			return
		}
	}
	t.Fatalf("never sent %q; sent:\n%s", want, sentTexts(s, wa))
}

// permOpen waits until the daemon holds a permission wait for session n and message id, so
// a reply sent next cannot race the wait being registered.
func permOpen(t *testing.T, s *server, n int, id string) {
	t.Helper()
	for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); time.Sleep(time.Millisecond) {
		if s.perms.IsOpen(n, id) {
			return
		}
	}
	t.Fatalf("no wait opened for session %d, message %s", n, id)
}

func TestPermwaitLeavesOtherRepliesToTheAgent(t *testing.T) {
	s, _, dir := newTestServer(t)
	g := ownGroup(t, s)
	liveSession(t, dir, 1, g)
	sock := serveTest(t, s, dir)
	// SENT1 is a message this session sent, the way a real prompt is.
	c, r := permConn(t, sock, "1", "SENT1", "60")
	permOpen(t, s, 1, "SENT1")

	s.onMessage(wire.InMsg{Chat: g, ID: "A", Text: "allow"})
	s.onMessage(wire.InMsg{Chat: g, ID: "B", Text: "allow", Quoted: "OTHER"})
	s.onMessage(wire.InMsg{Chat: g, ID: "C", Text: "allow please", Quoted: "SENT1"})
	s.onReaction(wire.InMsg{Chat: g, ID: "D", Text: "👍", Target: "SENT1"})
	// Someone else in the group is dropped before anything, so they can never approve.
	logged := stderrOf(t, func() { s.onMessage(wire.InMsg{Chat: g, ID: "G", Text: "allow", Quoted: "SENT1", Other: true}) })
	if !strings.Contains(logged, "another sender") {
		t.Fatalf("the other sender was not dropped: %q", logged)
	}
	if got := queueIDs(t, dir, 1); got != "A,B,C,D" {
		t.Fatalf("queued %q, want every non-answer", got)
	}
	if !s.perms.IsOpen(1, "SENT1") {
		t.Fatal("a non-answer closed the wait")
	}
	s.onMessage(wire.InMsg{Chat: g, ID: "E", Text: "deny", Quoted: "SENT1"})
	if got := nextLine(t, c, r); got.Text != "deny" {
		t.Fatalf("answer %+v", got)
	}
	// The wait is gone now, so the same reply again is an ordinary order.
	s.onMessage(wire.InMsg{Chat: g, ID: "F", Text: "allow", Quoted: "SENT1"})
	if got := queueIDs(t, dir, 1); got != "A,B,C,D,F" {
		t.Fatalf("queued %q after the wait closed", got)
	}
}

// permClock is a clock a test moves by hand, in Unix seconds, so the ten minute rules are
// checked without waiting.
type permClock struct{ sec atomic.Int64 }

func (c *permClock) now() time.Time { return time.Unix(c.sec.Load(), 0) }

// at moves the clock to second sec.
func (c *permClock) at(sec int64) { c.sec.Store(sec) }

// useClock gives the server's prompt waits a hand-made clock that starts at sec. The daemon
// is treated as one that started long before, so its history covers any message a test sends.
func useClock(s *server, sec int64) *permClock {
	c := &permClock{}
	c.at(sec)
	s.perms.Mu.Lock()
	s.perms.Now = c.now
	s.perms.Started = sec - 2*permission.PermWindow
	s.perms.Mu.Unlock()
	return c
}

// endWait closes a prompt's connection, as a hook that goes away does, and waits until the
// daemon has dropped the wait.
func endWait(t *testing.T, s *server, c net.Conn, n int, id string) {
	t.Helper()
	c.Close()
	for deadline := time.Now().Add(2 * time.Second); s.perms.IsOpen(n, id); time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("the wait for session %d, message %s did not end", n, id)
		}
	}
}

// A prompt the user answered still counts for the shortcut allow <n>, like every other prompt
// that ended: a retyped allow <n> meant for it must never approve the next prompt. The next
// prompt's own code still works.
func TestPermwaitAnsweredPromptBlocksTheShortcutNotTheCode(t *testing.T) {
	t0 := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC).Unix()
	const tenMinutes = int64(permission.MaxPermWait / time.Second)

	// say delivers a message to the Announcement, sent at second at, with the clock there too.
	say := func(r announceRig, clock *permClock, id, text, quoted string, at int64) {
		clock.at(at)
		r.s.onMessage(wire.InMsg{Chat: fallbackAnnounce, ID: id, Text: text, Quoted: quoted, Time: at})
	}
	wantAnswer := func(t *testing.T, c net.Conn, rd *bufio.Reader) {
		t.Helper()
		if got := nextLine(t, c, rd); !got.OK || got.Text != "allow" {
			t.Fatalf("answer %+v", got)
		}
	}
	// wantRefused wants the prompt still open. It shows a code, so the refused shortcut points at
	// the prompt above and is no order.
	wantRefused := func(t *testing.T, r announceRig, open string) {
		t.Helper()
		if !r.s.perms.IsOpen(1, open) {
			t.Fatalf("a typed answer took prompt %s", open)
		}
		waitSent(t, r.s, r.wa, "text "+fallbackAnnounce+" *walkie:* "+shortcutRefusal(1))
		if got := queueIDs(t, r.dir, 2); got != "" {
			t.Fatalf("dispatcher queue %q, want no order", got)
		}
	}

	t.Run("a typed answer to the next prompt is refused after a typed answer to the last", func(t *testing.T) {
		r := newAnnounceRig(t)
		clock := useClock(r.s, t0)
		a, ard := r.openCode(t, 1, "A", fallbackAnnounce, "1k7q")
		say(r, clock, "M1", "allow 1", "", t0+10)
		wantAnswer(t, a, ard)
		clock.at(t0 + 20)
		r.openCode(t, 1, "B", fallbackAnnounce, "1m2d")
		say(r, clock, "M2", "allow 1", "", t0+30)
		wantRefused(t, r, "B")
	})

	t.Run("a typed answer to the next prompt is refused after a swipe-reply to the last", func(t *testing.T) {
		r := newAnnounceRig(t)
		clock := useClock(r.s, t0)
		a, ard := r.openCode(t, 1, "A", fallbackAnnounce, "1k7q")
		say(r, clock, "R1", "allow", "A", t0+10)
		wantAnswer(t, a, ard)
		clock.at(t0 + 20)
		r.openCode(t, 1, "B", fallbackAnnounce, "1m2d")
		say(r, clock, "M2", "allow 1", "", t0+30)
		wantRefused(t, r, "B")
	})

	t.Run("the next prompt's code works after an answer to the last", func(t *testing.T) {
		r := newAnnounceRig(t)
		clock := useClock(r.s, t0)
		a, ard := r.openCode(t, 1, "A", fallbackAnnounce, "1k7q")
		say(r, clock, "M1", "allow 1k7q", "", t0+10)
		wantAnswer(t, a, ard)
		clock.at(t0 + 20)
		b, brd := r.openCode(t, 1, "B", fallbackAnnounce, "1m2d")
		say(r, clock, "M2", "allow 1m2d", "", t0+30)
		wantAnswer(t, b, brd)
	})

	t.Run("an answer given after the next prompt opened still blocks it", func(t *testing.T) {
		r := newAnnounceRig(t)
		clock := useClock(r.s, t0)
		a, ard := r.openCode(t, 1, "A", fallbackAnnounce, "1k7q")
		clock.at(t0 + 30)
		r.openCode(t, 1, "B", fallbackAnnounce, "1m2d")
		say(r, clock, "R1", "allow", "A", t0+40)
		wantAnswer(t, a, ard)
		say(r, clock, "M2", "allow 1", "", t0+50)
		wantRefused(t, r, "B")
	})

	t.Run("an answer given in the second the next prompt opened still blocks it", func(t *testing.T) {
		r := newAnnounceRig(t)
		clock := useClock(r.s, t0)
		a, ard := r.openCode(t, 1, "A", fallbackAnnounce, "1k7q")
		clock.at(t0 + 30)
		say(r, clock, "R1", "allow", "A", t0+30)
		wantAnswer(t, a, ard)
		r.openCode(t, 1, "B", fallbackAnnounce, "1m2d")
		say(r, clock, "M2", "allow 1", "", t0+40)
		wantRefused(t, r, "B")
	})

	t.Run("late delivery after the old prompt closed answers nothing", func(t *testing.T) {
		r := newAnnounceRig(t)
		clock := useClock(r.s, t0)
		a, _ := r.openCode(t, 1, "A", fallbackAnnounce, "1k7q")
		clock.at(t0 + 30)
		r.openCode(t, 1, "B", fallbackAnnounce, "1m2d")
		// The user typed this while both were open; the phone delivered it after A ended.
		clock.at(t0 + 100)
		endWait(t, r.s, a, 1, "A")
		r.s.onMessage(wire.InMsg{Chat: fallbackAnnounce, ID: "M2", Text: "allow 1", Time: t0 + 60})
		wantRefused(t, r, "B")
	})

	t.Run("a prompt whose hook went away blocks the next one", func(t *testing.T) {
		r := newAnnounceRig(t)
		clock := useClock(r.s, t0)
		a, _ := r.openCode(t, 1, "A", fallbackAnnounce, "1k7q")
		clock.at(t0 + 10)
		endWait(t, r.s, a, 1, "A")
		clock.at(t0 + 20)
		r.openCode(t, 1, "B", fallbackAnnounce, "1m2d")
		say(r, clock, "M2", "allow 1", "", t0+30)
		wantRefused(t, r, "B")
	})

	t.Run("a message dated in the future still sees a recent prompt that ended unanswered", func(t *testing.T) {
		r := newAnnounceRig(t)
		clock := useClock(r.s, t0)
		a, _ := r.openCode(t, 1, "A", fallbackAnnounce, "1k7q")
		clock.at(t0 + 10)
		endWait(t, r.s, a, 1, "A")
		clock.at(t0 + 20)
		r.openCode(t, 1, "B", fallbackAnnounce, "1m2d")
		// The message claims a time more than 10 minutes after A ended, but it is not even
		// that late yet, so it is read as sent now.
		clock.at(t0 + 30)
		r.s.onMessage(wire.InMsg{Chat: fallbackAnnounce, ID: "M2", Text: "allow 1", Time: t0 + 10 + tenMinutes + 100})
		wantRefused(t, r, "B")
	})

	// The daemon started at t0, so its history says nothing about the minutes before that.
	for _, tc := range []struct {
		name   string
		at     int64
		answer bool
	}{
		{"a fresh daemon refuses a message whose 10 minutes began before it started", t0 + tenMinutes - 1, false},
		{"a daemon answers once the message's 10 minutes began at its start", t0 + tenMinutes, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newAnnounceRig(t)
			clock := useClock(r.s, t0)
			r.s.perms.Mu.Lock()
			r.s.perms.Started = t0
			r.s.perms.Mu.Unlock()
			clock.at(t0 + 5)
			c, rd := r.openCode(t, 1, "B", fallbackAnnounce, "1m2d")
			say(r, clock, "M2", "allow 1", "", tc.at)
			if tc.answer {
				wantAnswer(t, c, rd)
				return
			}
			wantRefused(t, r, "B")
		})
	}

	t.Run("the history is kept long enough for a late message to see an old prompt", func(t *testing.T) {
		r := newAnnounceRig(t)
		clock := useClock(r.s, t0)
		old, _ := r.openCode(t, 1, "OLD", fallbackAnnounce, "1k7q")
		endWait(t, r.s, old, 1, "OLD")
		clock.at(t0 + 100)
		r.openCode(t, 1, "NEW", fallbackAnnounce, "1m2d")
		// Another session's prompt ends 650 seconds in and trims the history.
		clock.at(t0 + 650)
		other, _ := r.openIn(t, 3, "X", r.g3)
		endWait(t, r.s, other, 3, "X")
		// The message was sent at 550 and reaches the daemon at 660: OLD ended 550 seconds
		// before it, inside its 10 minutes, so it answers nothing.
		say(r, clock, "M2", "allow 1", "", t0+550)
		wantRefused(t, r, "NEW")
	})
}
