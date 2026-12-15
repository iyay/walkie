package app

import (
	"bufio"
	"encoding/json"
	"net"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"walkie/internal/daemonapi"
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

// rawLine reads the very first line the daemon writes, keepalive or not.
func rawLine(t *testing.T, c net.Conn, r *bufio.Reader) daemonapi.Response {
	t.Helper()
	c.SetReadDeadline(time.Now().Add(2 * time.Second))
	line, err := r.ReadBytes('\n')
	if err != nil {
		t.Fatalf("no line: %v", err)
	}
	var resp daemonapi.Response
	if json.Unmarshal(line, &resp) != nil {
		t.Fatalf("bad line %q", line)
	}
	return resp
}

func TestPermwaitSaysWhenTheWaitIsOpen(t *testing.T) {
	s, _, dir := newTestServer(t)
	g := ownGroup(t, s)
	liveSession(t, dir, 1, g)
	sock := serveTest(t, s, dir)
	c, r := permConn(t, sock, "1", "P1", "60")
	// The first line says the wait is open, and the wait is held by the time it is read.
	if got := rawLine(t, c, r); !got.OK || !got.Keepalive {
		t.Fatalf("first line %+v, want the ready line", got)
	}
	if !s.perms.IsOpen(1, "P1") {
		t.Fatal("the ready line came before the wait was open")
	}
	s.onMessage(wire.InMsg{Chat: g, ID: "R1", Text: "allow", Quoted: "P1"})
	if got := rawLine(t, c, r); !got.OK || got.Keepalive || got.Text != "allow" {
		t.Fatalf("answer %+v", got)
	}
}

func TestPermwaitAnswersOnlyAnExactSwipeReply(t *testing.T) {
	for _, tc := range []struct{ text, answer, line string }{
		{"allow", "allow", "*walkie:* Allowed for #1."},
		{"  Allow \n", "allow", "*walkie:* Allowed for #1."},
		{"DENY", "deny", "*walkie:* Denied for #1."},
	} {
		t.Run(tc.text, func(t *testing.T) {
			s, wa, dir := newTestServer(t)
			g := ownGroup(t, s)
			liveSession(t, dir, 1, g)
			sock := serveTest(t, s, dir)
			c, r := permConn(t, sock, "1", "P1", "60")
			permOpen(t, s, 1, "P1")

			s.onMessage(wire.InMsg{Chat: g, ID: "R1", Text: tc.text, Quoted: "P1"})

			if got := nextLine(t, c, r); !got.OK || got.Text != tc.answer {
				t.Fatalf("answer %+v, want %q", got, tc.answer)
			}
			if q := readQueue(t, dir, 1); len(q) != 0 {
				t.Fatalf("an answer reached the agent: %+v", q)
			}
			if !strings.Contains(string(mustRead(t, dir+"/inbox.jsonl")), `"id":"R1"`) {
				t.Fatal("the answer is missing from the inbox")
			}
			waitSent(t, s, wa, tc.line)
		})
	}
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

func TestPermwaitKeepsEachPromptApart(t *testing.T) {
	s, _, dir := newTestServer(t)
	g1 := ownGroup(t, s)
	liveSession(t, dir, 1, g1)
	g2 := makeGroup(t, s, "@2")
	liveSession(t, dir, 2, g2)
	sock := serveTest(t, s, dir)
	c1, r1 := permConn(t, sock, "1", "P1", "60")
	c2, r2 := permConn(t, sock, "1", "P2", "60")
	permConn(t, sock, "2", "P9", "60")
	permOpen(t, s, 1, "P1")
	permOpen(t, s, 1, "P2")
	permOpen(t, s, 2, "P9")

	// A reply in session 1's group never answers session 2's prompt.
	s.onMessage(wire.InMsg{Chat: g1, ID: "X", Text: "allow", Quoted: "P9"})
	if got := queueIDs(t, dir, 1); got != "X" || !s.perms.IsOpen(2, "P9") {
		t.Fatalf("queued %q, session 2 open %v", got, s.perms.IsOpen(2, "P9"))
	}
	s.onMessage(wire.InMsg{Chat: g1, ID: "Y", Text: "deny", Quoted: "P2"})
	if got := nextLine(t, c2, r2); got.Text != "deny" {
		t.Fatalf("P2 answer %+v", got)
	}
	if !s.perms.IsOpen(1, "P1") {
		t.Fatal("answering P2 closed P1")
	}
	s.onMessage(wire.InMsg{Chat: g1, ID: "Z", Text: "allow", Quoted: "P1"})
	if got := nextLine(t, c1, r1); got.Text != "allow" {
		t.Fatalf("P1 answer %+v", got)
	}
}

func TestPermwaitTimesOutWithoutTheServerLock(t *testing.T) {
	s, wa, dir := newTestServer(t)
	g := ownGroup(t, s)
	liveSession(t, dir, 1, g)
	sock := serveTest(t, s, dir)
	// A request that holds the lock must not hold up the wait's own answer.
	s.mu.Lock()
	c, r := permConn(t, sock, "1", "P1", "1")
	got := nextLine(t, c, r)
	s.mu.Unlock()
	if !got.OK || got.Text != "" {
		t.Fatalf("timeout answer %+v", got)
	}
	waitSent(t, s, wa, "*walkie:* No answer in time; the prompt is now in the terminal.")
	if s.perms.IsOpen(1, "P1") {
		t.Fatal("a timed-out wait is still open")
	}
}

func TestPermwaitClosedConnectionFreesTheWaitQuietly(t *testing.T) {
	s, wa, dir := newTestServer(t)
	g := ownGroup(t, s)
	liveSession(t, dir, 1, g)
	sock := serveTest(t, s, dir)
	c, _ := permConn(t, sock, "1", "P1", "60")
	permOpen(t, s, 1, "P1")
	c.Close()
	for deadline := time.Now().Add(2 * time.Second); s.perms.IsOpen(1, "P1"); time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("a closed connection kept its wait")
		}
	}
	s.onMessage(wire.InMsg{Chat: g, ID: "LATE", Text: "allow", Quoted: "P1"})
	if got := queueIDs(t, dir, 1); got != "LATE" {
		t.Fatalf("queued %q", got)
	}
	time.Sleep(50 * time.Millisecond)
	if strings.Contains(sentTexts(s, wa), "*walkie:*") {
		t.Fatalf("a closed wait sent a line: %s", sentTexts(s, wa))
	}
}

func TestPermwaitRefusesBadRequests(t *testing.T) {
	s, _, dir := newTestServer(t)
	liveSession(t, dir, 1, ownGroup(t, s))
	sock := serveTest(t, s, dir)
	for _, tc := range []struct{ n, id, secs string }{
		{"0", "P1", "60"}, {"x", "P1", "60"}, {"1", "", "60"},
		{"1", "P1", ""}, {"1", "P1", "abc"}, {"1", "P1", "0"}, {"1", "P1", "-5"},
	} {
		c, r := permConn(t, sock, tc.n, tc.id, tc.secs)
		if got := rawLine(t, c, r); got.OK {
			t.Errorf("permwait %+v was accepted", tc)
		}
	}
	c1, r1 := permConn(t, sock, "1", "DUP", "60")
	permOpen(t, s, 1, "DUP")
	c2, r2 := permConn(t, sock, "1", "DUP", "60")
	if got := rawLine(t, c2, r2); got.OK {
		t.Error("a second wait on the same prompt was accepted")
	}
	c1.Close()
	_ = r1
}

func TestPermSecondsCapsTheWait(t *testing.T) {
	for in, want := range map[string]time.Duration{"1": time.Second, "600": 600 * time.Second, "601": 600 * time.Second, "99999": 600 * time.Second, "99999999999999999": 600 * time.Second} {
		if got, err := permSeconds(in); err != nil || got != want {
			t.Errorf("permSeconds(%q) = %v, %v; want %v", in, got, err, want)
		}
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

// A typed answer counts only when the prompt it names is the one prompt of its session sent to
// that chat in the 10 minutes before the message, however late the message was delivered.
func TestPermwaitTypedAnswerNeedsTheOnlyRecentPrompt(t *testing.T) {
	t0 := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC).Unix()
	const tenMinutes = int64(permission.MaxPermWait / time.Second)

	// typed delivers "allow 1" to the Announcement, sent at second at.
	typed := func(r announceRig, at int64) {
		r.s.onMessage(wire.InMsg{Chat: fallbackAnnounce, ID: "M1", Text: "allow 1", Time: at})
	}
	// noAnswer wants the prompts still open. Each shows a code, so the refused shortcut points at
	// the prompt above and is no order.
	noAnswer := func(t *testing.T, r announceRig, open ...string) {
		t.Helper()
		for _, id := range open {
			if !r.s.perms.IsOpen(1, id) {
				t.Fatalf("a typed answer took prompt %s", id)
			}
		}
		waitSent(t, r.s, r.wa, "text "+fallbackAnnounce+" *walkie:* "+shortcutRefusal(1))
		if got := queueIDs(t, r.dir, 2); got != "" {
			t.Fatalf("dispatcher queue %q, want no order", got)
		}
	}

	t.Run("late delivery after the old prompt closed answers nothing", func(t *testing.T) {
		r := newAnnounceRig(t)
		clock := useClock(r.s, t0)
		oldConn, _ := r.openCode(t, 1, "OLD", fallbackAnnounce, "1k7q")
		clock.at(t0 + 30)
		r.openCode(t, 1, "NEW", fallbackAnnounce, "1m2d")
		// The user typed this while both were open; the phone delivered it after OLD ended.
		clock.at(t0 + 100)
		endWait(t, r.s, oldConn, 1, "OLD")
		typed(r, t0+60)
		noAnswer(t, r, "NEW")
	})

	t.Run("a queued message from an offline phone answers nothing", func(t *testing.T) {
		r := newAnnounceRig(t)
		clock := useClock(r.s, t0)
		oldConn, _ := r.openCode(t, 1, "OLD", fallbackAnnounce, "1k7q")
		clock.at(t0 + 100)
		endWait(t, r.s, oldConn, 1, "OLD")
		clock.at(t0 + 200)
		r.openCode(t, 1, "NEW", fallbackAnnounce, "1m2d")
		clock.at(t0 + 300)
		typed(r, t0+250)
		noAnswer(t, r, "NEW")
	})

	t.Run("a prompt that closed and opened again answers nothing", func(t *testing.T) {
		r := newAnnounceRig(t)
		clock := useClock(r.s, t0)
		c, _ := r.openCode(t, 1, "P1", fallbackAnnounce, "1k7q")
		clock.at(t0 + 10)
		endWait(t, r.s, c, 1, "P1")
		clock.at(t0 + 20)
		r.openCode(t, 1, "P1", fallbackAnnounce, "1m2d")
		typed(r, t0+30)
		noAnswer(t, r, "P1")
	})

	t.Run("a message sent between two open prompts answers neither", func(t *testing.T) {
		r := newAnnounceRig(t)
		clock := useClock(r.s, t0)
		r.openCode(t, 1, "OLD", fallbackAnnounce, "1k7q")
		clock.at(t0 + 30)
		r.openCode(t, 1, "NEW", fallbackAnnounce, "1m2d")
		typed(r, t0+10)
		noAnswer(t, r, "OLD", "NEW")
	})

	t.Run("a message sent in the same second the prompt opened answers nothing", func(t *testing.T) {
		r := newAnnounceRig(t)
		useClock(r.s, t0)
		r.openCode(t, 1, "P1", fallbackAnnounce, "1k7q")
		typed(r, t0)
		noAnswer(t, r, "P1")
	})

	t.Run("a message one second after the prompt opened answers it", func(t *testing.T) {
		r := newAnnounceRig(t)
		clock := useClock(r.s, t0)
		c, rd := r.openCode(t, 1, "P1", fallbackAnnounce, "1k7q")
		clock.at(t0 + 1)
		typed(r, t0+1)
		if got := nextLine(t, c, rd); !got.OK || got.Text != "allow" {
			t.Fatalf("answer %+v", got)
		}
	})

	// The old prompt closed at t0. The message at t0+600 still sees it inside its 10 minutes;
	// one second later it is out.
	for _, tc := range []struct {
		name   string
		at     int64
		answer bool
	}{
		{"an old prompt that closed exactly 10 minutes before the message still blocks it", t0 + tenMinutes, false},
		{"an old prompt that closed more than 10 minutes before the message does not block it", t0 + tenMinutes + 1, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newAnnounceRig(t)
			clock := useClock(r.s, t0-100)
			oldConn, _ := r.openCode(t, 1, "OLD", fallbackAnnounce, "1k7q")
			clock.at(t0)
			endWait(t, r.s, oldConn, 1, "OLD")
			clock.at(t0 + 300)
			c, rd := r.openCode(t, 1, "NEW", fallbackAnnounce, "1m2d")
			clock.at(tc.at)
			typed(r, tc.at)
			if !tc.answer {
				noAnswer(t, r, "NEW")
				return
			}
			if got := nextLine(t, c, rd); !got.OK || got.Text != "allow" {
				t.Fatalf("answer %+v", got)
			}
		})
	}

	t.Run("a prompt that closed in another chat does not block", func(t *testing.T) {
		r := newAnnounceRig(t)
		clock := useClock(r.s, t0)
		groupConn, _ := r.openIn(t, 1, "G1", r.g1)
		clock.at(t0 + 10)
		endWait(t, r.s, groupConn, 1, "G1")
		clock.at(t0 + 20)
		c, rd := r.openCode(t, 1, "NEW", fallbackAnnounce, "1m2d")
		clock.at(t0 + 30)
		typed(r, t0+30)
		if got := nextLine(t, c, rd); !got.OK || got.Text != "allow" {
			t.Fatalf("answer %+v", got)
		}
	})

	t.Run("the history is pruned so it does not grow without end", func(t *testing.T) {
		r := newAnnounceRig(t)
		clock := useClock(r.s, t0)
		c, _ := r.openIn(t, 1, "OLD", fallbackAnnounce)
		endWait(t, r.s, c, 1, "OLD")
		clock.at(t0 + 3*tenMinutes)
		c2, _ := r.openIn(t, 1, "NEW", fallbackAnnounce)
		endWait(t, r.s, c2, 1, "NEW")
		r.s.perms.Mu.Lock()
		kept := len(r.s.perms.Closed)
		r.s.perms.Mu.Unlock()
		if kept != 1 {
			t.Fatalf("history holds %d closed waits, want only the recent one", kept)
		}
	})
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
