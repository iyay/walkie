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
	// A send that may have gone out leaves its code taken too.
	a = newAnnounceRig(t)
	resp := hangingSend(t, a.s, a.wa, promptRequest(fallbackAnnounce, "1k7q"))
	a.openCode(t, 1, "NEXT", fallbackAnnounce, "1k7q")
	if got := permCodeOn(a, 1, "NEXT"); got != "" {
		t.Fatalf("send %+v; the next prompt holds %q, the code of a prompt that may be on the phone", resp, got)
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
