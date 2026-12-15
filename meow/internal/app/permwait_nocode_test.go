package app

import (
	"strconv"
	"testing"
	"time"

	"walkie/internal/permission"
	"walkie/internal/wire"
)

// noCodeReply is the one line a refused allow <n> or deny <n> gets when session n has a prompt open
// in that chat that was sent with no code. It holds no code, since that prompt has none.
func noCodeReply(n int) string {
	return "#" + strconv.Itoa(n) + ": answer that prompt in the terminal."
}

// An older hook that still runs during an update sends its prompt with no code. walkie keeps no
// note of such a prompt, so it cannot tell when the phone showed it, or whether the outbox still
// holds it. allow <n> and deny <n> leave it open, the chat gets one line that sends the user to the
// terminal, and the message is no order. The phone sending the message again gets no second line.
// A wait whose code is of another session or of the wrong shape counts as one with no code.
func TestPermwaitNoCodeTakesNoTypedAnswer(t *testing.T) {
	t0 := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC).Unix()
	for _, tc := range []struct {
		name string
		// code is the code on the wait's request. queued keeps the prompt in the outbox.
		code   string
		queued bool
	}{
		{"no code, sent", "", false},
		{"no code, still in the outbox", "", true},
		{"a code of another session", "2k7q", false},
		{"a code of the wrong shape", "1k7qz", false},
	} {
		for _, word := range []string{"allow", "deny"} {
			t.Run(tc.name+", "+word, func(t *testing.T) {
				r := newAnnounceRig(t)
				r.s.background = func(f func()) { f() }
				clock := useClock(r.s, t0)
				if tc.queued {
					limitSends(r, 0)
				}
				resp := r.s.handle(promptRequest(fallbackAnnounce, ""))
				if resp.ID == "" || (resp.Status == "queued") != tc.queued {
					t.Fatalf("send %+v, want it queued %v", resp, tc.queued)
				}
				r.openCode(t, 1, resp.ID, fallbackAnnounce, tc.code)
				sayAt(r, clock, fallbackAnnounce, "M1", word+" 1", t0+30)
				if tc.queued {
					// The outbox sends the prompt, then the line.
					limitSends(r, 60)
					for range 2 {
						r.s.sendNext(time.Now())
					}
				}
				sayAt(r, clock, fallbackAnnounce, "M1", word+" 1", t0+40)
				if !r.s.perms.IsOpen(1, resp.ID) {
					t.Fatalf("%s 1 answered a prompt sent with no code", word)
				}
				if got := walkieSaid(r, fallbackAnnounce); got != noCodeReply(1) {
					t.Fatalf("walkie said %q, want the terminal line once", got)
				}
				if got := queueIDs(t, r.dir, 2) + queueIDs(t, r.dir, 1); got != "" {
					t.Fatalf("the refused shortcut went on as an order: %q", got)
				}
			})
		}
	}
}

// Next to a prompt with no code, an open prompt of the same session that shows a code wins: the
// refused shortcut gets the line that points at that prompt, and no other line. A chat that may
// not speak for the session gets no line at all, and the message stays an order there.
func TestPermwaitNoCodeLineGoesOnlyWhenNoOtherLineDid(t *testing.T) {
	t0 := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC).Unix()
	t.Run("next to an open prompt of the session with a code", func(t *testing.T) {
		r := newAnnounceRig(t)
		r.s.background = func(f func()) { f() }
		clock := useClock(r.s, t0)
		r.openIn(t, 1, "OLD", fallbackAnnounce)
		clock.at(t0 + 10)
		r.openCode(t, 1, "NEW", fallbackAnnounce, "1k7q")
		sayAt(r, clock, fallbackAnnounce, "M1", "allow 1", t0+30)
		if !r.s.perms.IsOpen(1, "OLD") || !r.s.perms.IsOpen(1, "NEW") {
			t.Fatal("a refused shortcut answered a prompt")
		}
		if got := walkieSaid(r, fallbackAnnounce); got != shortcutRefusal(1) {
			t.Fatalf("walkie said %q, want only the line that points at the prompt above", got)
		}
		if got := queueIDs(t, r.dir, 2); got != "" {
			t.Fatalf("the refused shortcut went on as an order: %q", got)
		}
	})

	t.Run("a chat that does not speak for the session", func(t *testing.T) {
		r := newAnnounceRig(t)
		r.s.background = func(f func()) { f() }
		clock := useClock(r.s, t0)
		r.openIn(t, 1, "P1", fallbackOtherAnn)
		sayAt(r, clock, fallbackOtherAnn, "M1", "allow 1", t0+30)
		if !r.s.perms.IsOpen(1, "P1") {
			t.Fatal("a chat that may not answer for #1 answered its prompt")
		}
		if got := walkieSaid(r, fallbackOtherAnn); got != "" {
			t.Fatalf("a chat that may not answer for #1 was told %q", got)
		}
		if got := queueIDs(t, r.dir, 4); got != "M1" {
			t.Fatalf("session 4 queue %q, want M1 as an order", got)
		}
	})
}

// The typed answer is the only one a prompt with no code loses. The answer in the terminal makes
// the hook go away and ends the wait, and from then on allow 1 is an order again with no line. A
// swipe-reply still answers such a prompt in its session group.
func TestPermwaitNoCodePromptStillEndsOtherWays(t *testing.T) {
	t0 := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC).Unix()
	t.Run("the answer in the terminal", func(t *testing.T) {
		r := newAnnounceRig(t)
		r.s.background = func(f func()) { f() }
		clock := useClock(r.s, t0)
		c, _ := r.openIn(t, 1, "P1", fallbackAnnounce)
		endWait(t, r.s, c, 1, "P1")
		sayAt(r, clock, fallbackAnnounce, "M1", "allow 1", t0+30)
		if got := walkieSaid(r, fallbackAnnounce); got != "" {
			t.Fatalf("walkie said %q after the prompt ended, want nothing", got)
		}
		if got := queueIDs(t, r.dir, 2); got != "M1" {
			t.Fatalf("dispatcher queue %q, want M1 as an order", got)
		}
	})

	t.Run("a swipe-reply in its session group", func(t *testing.T) {
		r := newAnnounceRig(t)
		c, rd := r.openIn(t, 1, "P1", r.g1)
		r.s.onMessage(wire.InMsg{Chat: r.g1, ID: "R1", Text: "allow", Quoted: "P1"})
		if got := nextLine(t, c, rd); !got.OK || got.Text != "allow" {
			t.Fatalf("answer %+v, want allow", got)
		}
	})
}

// A prompt that showed a code and lost it holds no code either, but it was sent with one, so it is
// not a prompt with no code: allow 1 still answers it while it is its session's one recent prompt.
func TestPermwaitLostCodeStillTakesTheShortcut(t *testing.T) {
	t0 := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC).Unix()
	// B opens more than one window after t0, so what happened at t0 is not recent for allow 1, but
	// it is inside the 2 windows that keep a code taken.
	tB := t0 + permission.PermWindow + 5
	for _, tc := range []struct {
		name string
		// before shows the code at t0, so prompt B cannot hold it.
		before func(t *testing.T, r announceRig)
	}{
		{"dropped, since a prompt that ended had it", func(t *testing.T, r announceRig) {
			c, _ := r.openCode(t, 1, "A", fallbackAnnounce, "1k7q")
			endWait(t, r.s, c, 1, "A")
		}},
		{"shared, since a prompt with no wait showed it", func(t *testing.T, r announceRig) {
			if resp := r.s.handle(promptRequest(fallbackAnnounce, "1k7q")); !resp.OK {
				t.Fatalf("send %+v", resp)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newAnnounceRig(t)
			clock := useClock(r.s, t0)
			tc.before(t, r)
			clock.at(tB)
			c, rd := r.openCode(t, 1, "B", fallbackAnnounce, "1k7q")
			if got := permCodeOn(r, 1, "B"); got != "" {
				t.Fatalf("prompt B holds %q, want its code lost", got)
			}
			sayAt(r, clock, fallbackAnnounce, "M1", "allow 1", tB+25)
			if got := nextLine(t, c, rd); !got.OK || got.Text != "allow" {
				t.Fatalf("answer %+v, want allow", got)
			}
		})
	}
}
