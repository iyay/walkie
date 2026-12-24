package app

import (
	"strconv"
	"testing"
	"time"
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
		{"a code of a session whose number starts with its own", "12k7q", false},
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
