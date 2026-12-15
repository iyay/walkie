package app

import (
	"context"
	"io"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"walkie/internal/clienv"
	"walkie/internal/daemonapi"
	"walkie/internal/delivery"
	"walkie/internal/permission"
	"walkie/internal/wire"
)

// promptRequest is the send of a permission prompt with code on it, as the guard builds it.
func promptRequest(chat, code string) wire.Request {
	return wire.Request{Cmd: "send", To: chat, Text: "*Claude Code:*\n\nA tool waits.", Parts: map[string]string{"ask": "1", "unread_if_queued": "1"}, Code: code}
}

// A prompt that reached the Announcement keeps its code taken even when no wait opened for it,
// as in BUG-0160: the guard had too little budget left. A second prompt there that drew the same
// code does not get it, so a code typed off the first prompt never answers the second.
func TestPermissionPromptWithNoWaitKeepsItsCode(t *testing.T) {
	r := newPromptRig(t)
	r.refuse(r.groupOf(t))
	old := permission.PermBudget
	permission.PermBudget = 10 * time.Second
	t.Cleanup(func() { permission.PermBudget = old })
	c := &cli{Env: clienv.Env{Dir: r.dir, Out: io.Discard, Err: io.Discard}}
	if got := permission.PermissionGuard(&c.Env, context.Background(), strings.NewReader(bashInput)); got != 0 {
		t.Fatalf("guard exit %d, want 0 always", got)
	}
	code := promptCodeIn(r.sent())
	if code == "" || r.openPrompt() != "" {
		t.Fatalf("want a prompt with a code and no wait; code %q, wait %q:\n%s", code, r.openPrompt(), r.sent())
	}
	a := announceRig{s: r.s, wa: r.wa, dir: r.dir, sock: filepath.Join(r.dir, "meow.sock")}
	a.openCode(t, 1, "NEXT", fallbackAnnounce, code)
	if got := permCodeOn(a, 1, "NEXT"); got != "" {
		t.Fatalf("the next prompt holds %q, the code of a prompt that is still on the phone", got)
	}
	r.s.onMessage(wire.InMsg{Chat: fallbackAnnounce, ID: "TYPED", Text: "allow " + code, Time: afterOpen(r.s)})
	if !r.s.perms.IsOpen(1, "NEXT") {
		t.Fatal("a code typed off the first prompt answered the next one")
	}
}

// Every way a prompt send can end that leaves a message id leaves the code taken in that chat:
// the next prompt there that drew it does not get it. A send that surely did not go out, or a code
// that is not a prompt code, leaves the code free. A sent prompt: TestPermissionPromptWithNoWaitKeepsItsCode.
func TestPermissionPromptSendNotesItsCodeHoweverItEnds(t *testing.T) {
	for _, tc := range []struct {
		name string
		send func(t *testing.T, r announceRig) daemonapi.Response
		want string
	}{
		{"may have gone out", func(t *testing.T, r announceRig) daemonapi.Response {
			return hangingSend(t, r.s, r.wa, promptRequest(fallbackAnnounce, "1k7q"))
		}, ""},
		{"queued and not sent yet", func(t *testing.T, r announceRig) daemonapi.Response {
			r.s.mu.Lock()
			r.s.limit = delivery.NewLimiter(0, 0, 0)
			r.s.mu.Unlock()
			return r.s.handle(promptRequest(fallbackAnnounce, "1k7q"))
		}, ""},
		{"refused", func(t *testing.T, r announceRig) daemonapi.Response {
			guardRig{r.s, r.wa, r.dir}.refuse(fallbackAnnounce)
			return r.s.handle(promptRequest(fallbackAnnounce, "1k7q"))
		}, "1k7q"},
		{"a code longer than the shape", func(t *testing.T, r announceRig) daemonapi.Response {
			return r.s.handle(promptRequest(fallbackAnnounce, "1k7qz"))
		}, "1k7q"},
		{"a code sent to a chat that is not this Announcement", func(t *testing.T, r announceRig) daemonapi.Response {
			return r.s.handle(promptRequest(r.g1, "1k7q"))
		}, "1k7q"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newAnnounceRig(t)
			resp := tc.send(t, r)
			r.openCode(t, 1, "NEXT", fallbackAnnounce, "1k7q")
			if got := permCodeOn(r, 1, "NEXT"); got != tc.want {
				t.Fatalf("send %+v; the next prompt holds %q, want %q", resp, got, tc.want)
			}
		})
	}
}

// A queued prompt reaches the phone only when the outbox sends it, so it opened then, and its own
// wait keeps its code. A code typed before that second was typed off an older prompt and answers
// nothing; one typed after it answers.
func TestPermissionQueuedPromptOpensWhenTheOutboxSendsIt(t *testing.T) {
	t0 := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC).Unix()
	r := newAnnounceRig(t)
	clock := useClock(r.s, t0)
	r.s.mu.Lock()
	r.s.limit = delivery.NewLimiter(0, 0, 0)
	r.s.mu.Unlock()
	resp := r.s.handle(promptRequest(fallbackAnnounce, "1k7q"))
	if resp.Status != "queued" {
		t.Fatalf("send %+v, want it queued", resp)
	}
	c, rd := r.openCode(t, 1, resp.ID, fallbackAnnounce, "1k7q")
	if got := permCodeOn(r, 1, resp.ID); got != "1k7q" {
		t.Fatalf("the wait of the queued prompt holds %q, want its own code", got)
	}
	clock.at(t0 + 100)
	r.s.mu.Lock()
	r.s.limit = delivery.NewLimiter(60, 60, 60)
	r.s.mu.Unlock()
	if sent, _ := r.s.sendNext(time.Now()); !sent {
		t.Fatal("the queued prompt did not go out")
	}
	clock.at(t0 + 110)
	r.s.onMessage(wire.InMsg{Chat: fallbackAnnounce, ID: "EARLY", Text: "allow 1k7q", Time: t0 + 50})
	if !r.s.perms.IsOpen(1, resp.ID) {
		t.Fatal("a code typed before the queued prompt went out answered it")
	}
	r.s.onMessage(wire.InMsg{Chat: fallbackAnnounce, ID: "LATER", Text: "allow 1k7q", Time: t0 + 101})
	if got := nextLine(t, c, rd); !got.OK || got.Text != "allow" {
		t.Fatalf("answer %+v, want allow", got)
	}
}

// limitSends sets how many sends may go out, per hour and per minute, in all and in one group. At
// 0 every send waits in the outbox.
func limitSends(r announceRig, n int) {
	r.s.mu.Lock()
	defer r.s.mu.Unlock()
	r.s.limit = delivery.NewLimiter(n, n, n)
}

// queuePrompt sends a prompt with code to the Announcement while no send may go out, so it waits
// in the outbox, and returns the answer of that send.
func queuePrompt(t *testing.T, r announceRig, code string) daemonapi.Response {
	t.Helper()
	limitSends(r, 0)
	resp := r.s.handle(promptRequest(fallbackAnnounce, code))
	if resp.Status != "queued" {
		t.Fatalf("send %+v, want it queued", resp)
	}
	return resp
}

// From the second the outbox sends a queued prompt, its code is taken for 2 windows, however long
// it waited and whatever became of its note or its wait: a typed copy gets the no-wait line and is
// no order, and the next prompt that draws the code does not hold it alone. A code that does not
// have the shape of a prompt code is never noted, so it stays free.
func TestPermissionQueuedPromptKeepsItsCodeFromItsSend(t *testing.T) {
	t0 := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC).Unix()
	w := permission.PermWindow
	for _, tc := range []struct {
		name, code string
		// ended is how many seconds after the queue the prompt's wait ended, 0 when none opened.
		// sent and typed are when the outbox sent it and when the user typed allow 1k7q. held says
		// the code stays taken after the send.
		ended, sent, typed int64
		held               bool
	}{
		{"no wait opened and its note is older than 2 windows", "1k7q", 0, 2*w + 2, 2*w + 17, true},
		{"its wait ended long before the outbox sent it", "1k7q", 590, 1500, 1855, true},
		{"its code has no prompt shape", "1k7qz", 0, 30, 45, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newAnnounceRig(t)
			clock := useClock(r.s, t0)
			resp := queuePrompt(t, r, tc.code)
			if tc.ended > 0 {
				c, _ := r.openCode(t, 1, resp.ID, fallbackAnnounce, tc.code)
				clock.at(t0 + tc.ended)
				endWait(t, r.s, c, 1, resp.ID)
			}
			// Another prompt opens just before the send, so the table drops what it holds too long.
			clock.at(t0 + tc.sent - 1)
			r.openCode(t, 3, "OTHER", fallbackOtherAnn, "3m2d")
			clock.at(t0 + tc.sent)
			limitSends(r, 60)
			if sent, _ := r.s.sendNext(time.Now()); !sent {
				t.Fatal("the queued prompt did not go out")
			}
			sayAt(r, clock, fallbackAnnounce, "T1", "allow 1k7q", t0+tc.typed)
			order := "T1"
			if tc.held {
				waitSent(t, r.s, r.wa, "text "+fallbackAnnounce+" *walkie:* "+noWaitReply(1))
				order = ""
			}
			if got := queueIDs(t, r.dir, 2) + queueIDs(t, r.dir, 1); got != order {
				t.Fatalf("orders %q, want %q", got, order)
			}
			r.openCode(t, 1, "NEXT", fallbackAnnounce, "1k7q")
			sayAt(r, clock, fallbackAnnounce, "T2", "allow 1k7q", t0+tc.typed+5)
			if r.s.perms.IsOpen(1, "NEXT") != tc.held {
				t.Fatalf("the next prompt open is %v after a typed copy, want %v", r.s.perms.IsOpen(1, "NEXT"), tc.held)
			}
		})
	}
}

// A queued prompt the outbox gave up on never reached the phone. Once the outbox let it go, its
// note runs out 2 windows after its last try, so its code is not taken for ever.
func TestPermissionQueuedPromptTheOutboxGaveUpOnRunsOut(t *testing.T) {
	t0 := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC).Unix()
	r := newAnnounceRig(t)
	clock := useClock(r.s, t0)
	queuePrompt(t, r, "1k7q")
	limitSends(r, 60)
	guardRig{r.s, r.wa, r.dir}.refuse(fallbackAnnounce)
	now := time.Now()
	for try := 1; try <= outboxTries; try++ {
		r.s.sendNext(now)
		// The next try waits its gap; jump past it.
		now = now.Add(time.Hour)
	}
	if r.s.out.Count(fallbackAnnounce) != 0 {
		t.Fatal("the prompt still waits after three refusals")
	}
	// The next pass of the outbox finds the prompt gone from its queue.
	r.s.sendNext(now)
	clock.at(t0 + 2*permission.PermWindow + 1)
	r.openCode(t, 1, "NEXT", fallbackAnnounce, "1k7q")
	if got := permCodeOn(r, 1, "NEXT"); got != "1k7q" {
		t.Fatalf("the next prompt holds %q, want the code of a prompt that never went out to be free", got)
	}
}

// A queued prompt is not on the phone, so no typed message answers it, whatever second it carries:
// its code gets the late line and is no order, and allow 1 stays an ordinary order, as when no
// prompt of the session waits. It opened in the second its send began, so a message sent after
// that answers it, even when the send itself took longer.
func TestPermissionQueuedPromptTakesNoAnswerBeforeItsSend(t *testing.T) {
	t0 := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC).Unix()
	for _, tc := range []struct{ text, order, line string }{
		{"allow 1k7q", "", lateReply(1)},
		{"allow 1", "EARLY", ""},
	} {
		t.Run(tc.text, func(t *testing.T) {
			r := newAnnounceRig(t)
			r.s.background = func(f func()) { f() }
			clock := useClock(r.s, t0)
			resp := queuePrompt(t, r, "1k7q")
			c, rd := r.openCode(t, 1, resp.ID, fallbackAnnounce, "1k7q")
			clock.at(t0 + 60)
			r.s.onMessage(wire.InMsg{Chat: fallbackAnnounce, ID: "EARLY", Text: tc.text, Time: t0 + 50})
			if !r.s.perms.IsOpen(1, resp.ID) {
				t.Fatal("a typed message answered a prompt that is still in the outbox")
			}
			if got := queueIDs(t, r.dir, 2) + queueIDs(t, r.dir, 1); got != tc.order {
				t.Fatalf("orders %q, want %q", got, tc.order)
			}
			// The outbox sends the prompt, then any line the message got. Each send takes 5 seconds.
			limitSends(r, 60)
			clock.at(t0 + 100)
			r.wa.onSend = func(string) { clock.at(t0 + 105) }
			for range 2 {
				r.s.sendNext(time.Now())
			}
			if got := walkieSaid(r, fallbackAnnounce); got != tc.line {
				t.Fatalf("walkie said %q, want %q", got, tc.line)
			}
			r.s.onMessage(wire.InMsg{Chat: fallbackAnnounce, ID: "LATER", Text: tc.text, Time: t0 + 101})
			if got := nextLine(t, c, rd); !got.OK || got.Text != "allow" {
				t.Fatalf("answer %+v, want allow", got)
			}
		})
	}

	// The dispatcher's guard queues its own prompt with the code it drew, so the same rule holds.
	t.Run("the dispatcher's own prompt", func(t *testing.T) {
		r := newAnnounceRig(t)
		r.s.background = func(f func()) { f() }
		clock := useClock(r.s, t0)
		limitSends(r, 0)
		w := askAsDispatcher(t, r.dir)
		id := guardRig{r.s, r.wa, r.dir}.openPrompt()
		code := permCodeOn(r, 2, id)
		if w == nil || code == "" || r.s.out.Count(fallbackAnnounce) != 1 {
			t.Fatalf("wait open %v with code %q, %d sends queued; want a queued prompt whose wait holds its code", w != nil, code, r.s.out.Count(fallbackAnnounce))
		}
		clock.at(t0 + 60)
		r.s.onMessage(wire.InMsg{Chat: fallbackAnnounce, ID: "EARLY", Text: "allow 2", Time: t0 + 50})
		r.s.onMessage(wire.InMsg{Chat: fallbackAnnounce, ID: "EARLYCODE", Text: "allow " + code, Time: t0 + 50})
		if !r.s.perms.IsOpen(2, id) {
			t.Fatal("a typed message answered the dispatcher's prompt while it was still in the outbox")
		}
		limitSends(r, 60)
		clock.at(t0 + 100)
		r.wa.onSend = func(string) { clock.at(t0 + 105) }
		if sent, _ := r.s.sendNext(time.Now()); !sent {
			t.Fatal("the queued prompt did not go out")
		}
		r.s.onMessage(wire.InMsg{Chat: fallbackAnnounce, ID: "LATER", Text: "allow " + code, Time: t0 + 101})
		if got := w.Answer(); got != "allow" {
			t.Fatalf("answer %q, want allow", got)
		}
	})
}

// A queued prompt whose send got no answer in time may be on the phone, so it opened in the second
// that send began, as one that surely went out did: a code sent after that answers it.
func TestPermissionQueuedPromptThatMayHaveGoneOutOpens(t *testing.T) {
	t0 := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC).Unix()
	r := newAnnounceRig(t)
	clock := useClock(r.s, t0)
	resp := queuePrompt(t, r, "1k7q")
	c, rd := r.openCode(t, 1, resp.ID, fallbackAnnounce, "1k7q")
	limitSends(r, 60)
	old := outboxSendTimeout
	outboxSendTimeout = 10 * time.Millisecond
	t.Cleanup(func() { outboxSendTimeout = old })
	r.wa.mu.Lock()
	r.wa.hang = true
	r.wa.mu.Unlock()
	clock.at(t0 + 100)
	r.s.sendNext(time.Now())
	r.wa.mu.Lock()
	r.wa.hang = false
	r.wa.mu.Unlock()
	sayAt(r, clock, fallbackAnnounce, "LATER", "allow 1k7q", t0+101)
	if got := nextLine(t, c, rd); !got.OK || got.Text != "allow" {
		t.Fatalf("answer %+v, want allow", got)
	}
}

// walkieSaid is every line walkie sent to chat so far, in order, without the head of the line.
func walkieSaid(r announceRig, chat string) string {
	var said []string
	for _, l := range r.wa.sentLines() {
		if line, ok := strings.CutPrefix(l, "text "+chat+" *walkie:* "); ok {
			said = append(said, line)
		}
	}
	return strings.Join(said, "\n")
}

// A prompt the outbox could not send is not on the phone. After each refused try, and once the
// outbox gave up on it, allow 1 stays an ordinary order and its code gets the late line. The
// terminal still answers it, and 2 windows later nothing of it is left: its code is free.
func TestPermissionQueuedPromptTheOutboxCouldNotSendTakesNoAnswer(t *testing.T) {
	t0 := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC).Unix()
	r := newAnnounceRig(t)
	r.s.background = func(f func()) { f() }
	clock := useClock(r.s, t0)
	resp := queuePrompt(t, r, "1k7q")
	c, _ := r.openCode(t, 1, resp.ID, fallbackAnnounce, "1k7q")
	limitSends(r, 60)
	guardRig{r.s, r.wa, r.dir}.refuse(fallbackAnnounce)
	now, orders := time.Now(), []string{}
	// The pass after the last try finds the prompt set aside and lets it go.
	for try := int64(1); try <= outboxTries+1; try++ {
		clock.at(t0 + 100*try)
		r.s.sendNext(now)
		now = now.Add(time.Hour)
		orders = append(orders, "S"+strconv.FormatInt(try, 10))
		sayAt(r, clock, fallbackAnnounce, orders[len(orders)-1], "allow 1", t0+100*try+1)
		if got := queueIDs(t, r.dir, 2); !r.s.perms.IsOpen(1, resp.ID) || got != strings.Join(orders, ",") {
			t.Fatalf("try %d: open %v, orders %q", try, r.s.perms.IsOpen(1, resp.ID), got)
		}
	}
	if r.s.out.Count(fallbackAnnounce) != 0 {
		t.Fatal("the prompt still waits after three refusals")
	}
	r.wa.mu.Lock()
	delete(r.wa.sendErrFor, fallbackAnnounce)
	r.wa.mu.Unlock()
	sayAt(r, clock, fallbackAnnounce, "CODE", "allow 1k7q", t0+501)
	if got := walkieSaid(r, fallbackAnnounce); got != lateReply(1) {
		t.Fatalf("walkie said %q, want only the late line", got)
	}
	endWait(t, r.s, c, 1, resp.ID)
	clock.at(t0 + 502 + 2*permission.PermWindow)
	r.openCode(t, 1, "NEXT", fallbackAnnounce, "1k7q")
	if got := permCodeOn(r, 1, "NEXT"); got != "1k7q" {
		t.Fatalf("the next prompt holds %q, want the code of a prompt that never went out free", got)
	}
}

// The session of a note is the number at the front of its code. A prompt of session 1 sent to the
// Announcement, whose own session is the dispatcher, stops allow 1 there like any recent prompt of
// session 1. A code with any other number, or no prompt code at all, leaves allow 1 alone.
func TestPermissionPromptNoteTakesTheSessionInItsCode(t *testing.T) {
	t0 := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC).Unix()
	for _, tc := range []struct {
		name, code string
		blocks     bool
	}{
		{"a code of session 1", "1k7q", true},
		{"a code of a session in another workspace", "3k7q", false},
		{"a code of a session that does not exist", "9k7q", false},
		{"a code longer than the shape", "1k7qz", false},
		{"no code at all", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newAnnounceRig(t)
			clock := useClock(r.s, t0)
			if resp := r.s.handle(promptRequest(fallbackAnnounce, tc.code)); !resp.OK {
				t.Fatalf("send %+v", resp)
			}
			clock.at(t0 + 5)
			c, rd := r.openCode(t, 1, "P1", fallbackAnnounce, "1m2d")
			sayAt(r, clock, fallbackAnnounce, "A1", "allow 1", t0+10)
			if tc.blocks {
				if !r.s.perms.IsOpen(1, "P1") {
					t.Fatal("allow 1 answered a prompt while another prompt of session 1 was on the phone")
				}
				return
			}
			if got := nextLine(t, c, rd); !got.OK || got.Text != "allow" {
				t.Fatalf("answer %+v, want allow", got)
			}
		})
	}
}
