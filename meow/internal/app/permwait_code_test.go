package app

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"math"
	"net"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"walkie/internal/clienv"
	"walkie/internal/permission"
	"walkie/internal/wire"
)

// openCode holds a prompt open for session n that was sent to chat with answer code, as the
// hook asks, and returns the connection to read its answer from.
func (r announceRig) openCode(t *testing.T, n int, id, chat, code string) (net.Conn, *bufio.Reader) {
	t.Helper()
	c, err := net.Dial("unix", r.sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	json.NewEncoder(c).Encode(wire.Request{Cmd: "permwait", To: strconv.Itoa(n), ID: id, Chat: chat, Code: code, Text: "60"})
	permOpen(t, r.s, n, id)
	return c, bufio.NewReader(c)
}

// A code answers the one open prompt that was printed with it, in the Announcement it was sent to.
func TestPermwaitCodeAnswersItsPrompt(t *testing.T) {
	for _, tc := range []struct{ text, want string }{
		{"allow 1k7q", "allow"}, {"deny 1k7q", "deny"}, {"ALLOW 1K7Q", "allow"}, {"  Deny 1k7Q ", "deny"},
	} {
		t.Run(tc.text, func(t *testing.T) {
			r := newAnnounceRig(t)
			c, rd := r.openCode(t, 1, "P1", fallbackAnnounce, "1k7q")
			// The daemon has just started. That stops allow <n>, which has no history yet, but
			// not a code, since the code names its prompt.
			at := afterOpen(r.s)
			r.s.perms.Mu.Lock()
			r.s.perms.Started = at
			r.s.perms.Mu.Unlock()
			r.s.onMessage(wire.InMsg{Chat: fallbackAnnounce, ID: "T1", Text: tc.text, Time: at})
			if got := nextLine(t, c, rd); !got.OK || got.Text != tc.want {
				t.Fatalf("answer %+v, want %s", got, tc.want)
			}
			if got := queueIDs(t, r.dir, 2) + queueIDs(t, r.dir, 1); got != "" {
				t.Fatalf("the answer was also queued as an order: %q", got)
			}
		})
	}
}

// sayAt moves the daemon's clock to second at and delivers a message sent at that second.
func sayAt(r announceRig, clock *permClock, chat, id, text string, at int64) {
	clock.at(at)
	r.s.onMessage(wire.InMsg{Chat: chat, ID: id, Text: text, Time: at})
}

// noWaitReply is the one line a typed code gets when walkie showed it on a prompt in that chat
// but no wait holds it. It holds no code: the user may not have read the prompt open now.
func noWaitReply(n int) string {
	return "#" + strconv.Itoa(n) + ": no prompt waits for that code here. If the tool still asks, answer in the terminal."
}

// Everything that is not exactly a code of an open prompt in that chat answers nothing. A code
// walkie showed in that chat in the last 2 windows, on a prompt with no wait that holds it, gets
// one line with no code in it and is no order, so the user does not think the tool was approved.
// Anything else stays an order for the session that owns the chat.
func TestPermwaitCodeAnswersNothingElse(t *testing.T) {
	type typed struct {
		chat, text, quoted string
		forwarded          bool
		// order is the session whose queue gets the message, 0 when the chat gets the no-wait
		// line instead.
		order int
	}
	// past is a second more than 2 windows before any message of this test.
	past := time.Now().Unix() - 2*permission.PermWindow - 10
	for _, tc := range []struct {
		name string
		// open sets up the prompts and says which one must stay open afterwards.
		open func(t *testing.T, r announceRig) (n int, id string)
		msg  typed
	}{
		{"a code with more words after it", func(t *testing.T, r announceRig) (int, string) {
			r.openCode(t, 1, "P1", fallbackAnnounce, "1k7q")
			return 1, "P1"
		}, typed{chat: fallbackAnnounce, text: "allow 1k7q please", order: 2}},
		{"a code that is on no prompt", func(t *testing.T, r announceRig) (int, string) {
			r.openCode(t, 1, "P1", fallbackAnnounce, "1k7q")
			return 1, "P1"
		}, typed{chat: fallbackAnnounce, text: "allow 1zzz", order: 2}},
		{"a forwarded code", func(t *testing.T, r announceRig) (int, string) {
			r.openCode(t, 1, "P1", fallbackAnnounce, "1k7q")
			return 1, "P1"
		}, typed{chat: fallbackAnnounce, text: "allow 1k7q", forwarded: true, order: 2}},
		{"a code that quotes another message", func(t *testing.T, r announceRig) (int, string) {
			r.openCode(t, 1, "P1", fallbackAnnounce, "1k7q")
			return 1, "P1"
		}, typed{chat: fallbackAnnounce, text: "allow 1k7q", quoted: "OTHER", order: 2}},
		{"a code typed in the session group", func(t *testing.T, r announceRig) (int, string) {
			r.openCode(t, 1, "P1", fallbackAnnounce, "1k7q")
			return 1, "P1"
		}, typed{chat: "g1", text: "allow 1k7q", order: 1}},
		{"a code typed in another workspace's Announcement", func(t *testing.T, r announceRig) (int, string) {
			r.openCode(t, 1, "P1", fallbackAnnounce, "1k7q")
			return 1, "P1"
		}, typed{chat: fallbackOtherAnn, text: "allow 1k7q", order: 4}},
		{"a prompt whose chat does not speak for its session", func(t *testing.T, r announceRig) (int, string) {
			r.openCode(t, 1, "P1", fallbackOtherAnn, "1k7q")
			return 1, "P1"
		}, typed{chat: fallbackOtherAnn, text: "allow 1k7q", order: 4}},
		{"the code of another session's prompt in another workspace's Announcement", func(t *testing.T, r announceRig) (int, string) {
			r.openCode(t, 3, "P3", fallbackOtherAnn, "3k7q")
			return 3, "P3"
		}, typed{chat: fallbackAnnounce, text: "allow 3k7q", order: 2}},
		{"the code of a prompt that already closed", func(t *testing.T, r announceRig) (int, string) {
			c, _ := r.openCode(t, 1, "OLD", fallbackAnnounce, "1k7q")
			endWait(t, r.s, c, 1, "OLD")
			r.openCode(t, 1, "NEW", fallbackAnnounce, "1m2d")
			return 1, "NEW"
		}, typed{chat: fallbackAnnounce, text: "allow 1k7q"}},
		{"the code of a prompt that went out with no wait", func(t *testing.T, r announceRig) (int, string) {
			if resp := r.s.handle(promptRequest(fallbackAnnounce, "1k7q")); !resp.OK {
				t.Fatalf("send %+v", resp)
			}
			r.openCode(t, 1, "NEXT", fallbackAnnounce, "1m2d")
			return 1, "NEXT"
		}, typed{chat: fallbackAnnounce, text: "allow 1k7q"}},
		{"the code an open prompt showed but did not get", func(t *testing.T, r announceRig) (int, string) {
			// A had the code and ended long ago, so only B, which is still open, shows it now.
			clock := useClock(r.s, past)
			c, _ := r.openCode(t, 1, "A", fallbackAnnounce, "1k7q")
			endWait(t, r.s, c, 1, "A")
			clock.at(past + 5)
			r.openCode(t, 1, "B", fallbackAnnounce, "1k7q")
			return 1, "B"
		}, typed{chat: fallbackAnnounce, text: "allow 1k7q"}},
		{"the code of a prompt with no wait, in an Announcement that does not speak for its session", func(t *testing.T, r announceRig) (int, string) {
			if resp := r.s.handle(promptRequest(fallbackOtherAnn, "1k7q")); !resp.OK {
				t.Fatalf("send %+v", resp)
			}
			r.openCode(t, 3, "P3", fallbackOtherAnn, "3m2d")
			return 3, "P3"
		}, typed{chat: fallbackOtherAnn, text: "allow 1k7q", order: 4}},
		{"a code shown more than 2 windows ago", func(t *testing.T, r announceRig) (int, string) {
			// One prompt ended with the code and another went out with it and got no wait.
			useClock(r.s, past)
			c, _ := r.openCode(t, 1, "OLD", fallbackAnnounce, "1k7q")
			endWait(t, r.s, c, 1, "OLD")
			if resp := r.s.handle(promptRequest(fallbackAnnounce, "1k7q")); !resp.OK {
				t.Fatalf("send %+v", resp)
			}
			r.openCode(t, 1, "NEW", fallbackAnnounce, "1m2d")
			return 1, "NEW"
		}, typed{chat: fallbackAnnounce, text: "allow 1k7q", order: 2}},
	} {
		t.Run(tc.name+" answers nothing", func(t *testing.T) {
			r := newAnnounceRig(t)
			n, id := tc.open(t, r)
			chat := tc.msg.chat
			if chat == "g1" {
				chat = r.g1
			}
			r.s.onMessage(wire.InMsg{Chat: chat, ID: "X1", Text: tc.msg.text, Time: afterOpen(r.s), Quoted: tc.msg.quoted, Forwarded: tc.msg.forwarded})
			if !r.s.perms.IsOpen(n, id) {
				t.Fatalf("%q answered prompt %s", tc.msg.text, id)
			}
			if tc.msg.order != 0 {
				if got := queueIDs(t, r.dir, tc.msg.order); got != "X1" {
					t.Fatalf("queue of session %d is %q, want X1 as an order", tc.msg.order, got)
				}
				return
			}
			waitSent(t, r.s, r.wa, "text "+chat+" *walkie:* "+noWaitReply(1))
			if sent := sentTexts(r.s, r.wa); strings.Contains(sent, "1k7q") {
				t.Fatalf("the reply holds the code:\n%s", sent)
			}
			if got := queueIDs(t, r.dir, 2) + queueIDs(t, r.dir, 1); got != "" {
				t.Fatalf("the typed code went on as an order: %q", got)
			}
		})
	}

	t.Run("the no-wait line fits one WhatsApp line for a two-digit session", func(t *testing.T) {
		if n := len([]rune("*walkie:* " + noWaitReply(12))); n > wire.MaxLine {
			t.Fatalf("the line has %d runes, over %d, so it would be cut", n, wire.MaxLine)
		}
	})

	t.Run("a code answers once, and then its prompt has ended", func(t *testing.T) {
		r := newAnnounceRig(t)
		c, rd := r.openCode(t, 1, "P1", fallbackAnnounce, "1k7q")
		r.s.onMessage(wire.InMsg{Chat: fallbackAnnounce, ID: "A1", Text: "allow 1k7q", Time: afterOpen(r.s)})
		nextLine(t, c, rd)
		r.s.onMessage(wire.InMsg{Chat: fallbackAnnounce, ID: "A2", Text: "allow 1k7q", Time: afterOpen(r.s)})
		waitSent(t, r.s, r.wa, "text "+fallbackAnnounce+" *walkie:* "+noWaitReply(1))
		if got := queueIDs(t, r.dir, 2); got != "" {
			t.Fatalf("dispatcher queue %q, want no order", got)
		}
	})
}

// shortcutRefusal is the one line walkie answers a refused allow <n> or deny <n> with. It holds
// no code, so a user who never read a prompt cannot type its code from here.
func shortcutRefusal(n int) string {
	return "#" + strconv.Itoa(n) + " has a permission prompt waiting above. Type the code on its last line."
}

// The user types allow 1 for a prompt that was already answered, before the outcome line
// reaches the phone. The next prompt of that session must not take it, and the user gets the
// code to type.
func TestPermwaitRetypedShortcutDoesNotApproveTheNextPrompt(t *testing.T) {
	t0 := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC).Unix()
	r := newAnnounceRig(t)
	clock := useClock(r.s, t0)
	a, ard := r.openCode(t, 1, "A", fallbackAnnounce, "1k7q")
	sayAt(r, clock, fallbackAnnounce, "M1", "allow 1", t0+10)
	if got := nextLine(t, a, ard); !got.OK || got.Text != "allow" {
		t.Fatalf("answer %+v", got)
	}
	clock.at(t0 + 20)
	r.openCode(t, 1, "B", fallbackAnnounce, "1m2d")
	sayAt(r, clock, fallbackAnnounce, "M2", "allow 1", t0+30)
	if !r.s.perms.IsOpen(1, "B") {
		t.Fatal("the retyped allow 1 approved the next prompt")
	}
	waitSent(t, r.s, r.wa, "text "+fallbackAnnounce+" *walkie:* "+shortcutRefusal(1))
	if sent := sentTexts(r.s, r.wa); strings.Contains(sent, "1m2d") || strings.Contains(sent, "1k7q") {
		t.Fatalf("the reply to the refused shortcut holds a code:\n%s", sent)
	}
	if got := queueIDs(t, r.dir, 2) + queueIDs(t, r.dir, 1); got != "" {
		t.Fatalf("the refused answer went on as an order: %q", got)
	}
}

// A prompt that went out with a code and got no wait is still on the phone, and allow 1 may be
// meant for it. The next prompt of that session stays open. The refused shortcut gets the line
// that points at that prompt when it shows a code, and the line that sends the user to the
// terminal when it was sent with none. Either way the message is no order.
func TestPermwaitShortcutAfterAPromptWithNoWaitAnswersNothing(t *testing.T) {
	t0 := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC).Unix()
	for _, tc := range []struct {
		name string
		// code is the code on the next prompt, "" for a prompt from an older hook.
		code string
		// line is the one line walkie answers the refused shortcut with.
		line string
	}{
		{"the next prompt shows a code", "1m2d", shortcutRefusal(1)},
		{"the next prompt shows no code", "", noCodeReply(1)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newAnnounceRig(t)
			r.s.background = func(f func()) { f() }
			clock := useClock(r.s, t0)
			if resp := r.s.handle(promptRequest(fallbackAnnounce, "1k7q")); !resp.OK {
				t.Fatalf("send %+v", resp)
			}
			clock.at(t0 + 20)
			if tc.code != "" {
				r.openCode(t, 1, "B", fallbackAnnounce, tc.code)
			} else {
				r.openIn(t, 1, "B", fallbackAnnounce)
			}
			sayAt(r, clock, fallbackAnnounce, "M1", "allow 1", t0+30)
			if !r.s.perms.IsOpen(1, "B") {
				t.Fatal("allow 1 approved the next prompt while the one with no wait was on the phone")
			}
			if got := walkieSaid(r, fallbackAnnounce); got != tc.line {
				t.Fatalf("walkie said %q, want %q", got, tc.line)
			}
			if sent := sentTexts(r.s, r.wa); strings.Contains(sent, "1k7q") || strings.Contains(sent, "1m2d") {
				t.Fatalf("a reply holds a code:\n%s", sent)
			}
			if got := queueIDs(t, r.dir, 2) + queueIDs(t, r.dir, 1); got != "" {
				t.Fatalf("the refused shortcut went on as an order: %q", got)
			}
		})
	}
}

// A shortcut that is refused while its session has open prompts with codes gets a line that
// points at the prompt and holds no code, and the message is not an order.
// Prompts sent with no code have none to give, so the line sends the user to the terminal.
func TestPermwaitRefusedShortcutPointsAtThePromptWithNoCode(t *testing.T) {
	const reply = "text " + fallbackAnnounce + " *walkie:* "
	t.Run("two open prompts: one line, none of their codes", func(t *testing.T) {
		r := newAnnounceRig(t)
		clock := useClock(r.s, 1000)
		r.openCode(t, 1, "OLD", fallbackAnnounce, "1k7q")
		clock.at(1030)
		r.openCode(t, 1, "NEW", fallbackAnnounce, "1m2d")
		sayAt(r, clock, fallbackAnnounce, "M1", "deny 1", 1050)
		waitSent(t, r.s, r.wa, reply+shortcutRefusal(1))
		if sent := sentTexts(r.s, r.wa); strings.Contains(sent, "1m2d") || strings.Contains(sent, "1k7q") {
			t.Fatalf("the reply holds a code of an open prompt:\n%s", sent)
		}
		if !r.s.perms.IsOpen(1, "OLD") || !r.s.perms.IsOpen(1, "NEW") {
			t.Fatal("a refused shortcut answered a prompt")
		}
		if got := queueIDs(t, r.dir, 2); got != "" {
			t.Fatalf("the refused shortcut went on as an order: %q", got)
		}
	})

	t.Run("prompts from an older hook have no code, so the line sends the user to the terminal", func(t *testing.T) {
		r := newAnnounceRig(t)
		r.s.background = func(f func()) { f() }
		clock := useClock(r.s, 1000)
		r.openIn(t, 1, "OLD", fallbackAnnounce)
		clock.at(1030)
		r.openIn(t, 1, "NEW", fallbackAnnounce)
		sayAt(r, clock, fallbackAnnounce, "M1", "allow 1", 1050)
		if got := queueIDs(t, r.dir, 2); got != "" {
			t.Fatalf("the refused shortcut went on as an order: %q", got)
		}
		if got := walkieSaid(r, fallbackAnnounce); got != noCodeReply(1) {
			t.Fatalf("walkie said %q, want only the terminal line", got)
		}
	})

	t.Run("an open prompt in another chat gives no code", func(t *testing.T) {
		r := newAnnounceRig(t)
		clock := useClock(r.s, 1000)
		r.openCode(t, 1, "G1", r.g1, "1k7q")
		sayAt(r, clock, fallbackAnnounce, "M1", "allow 1", 1050)
		if got := queueIDs(t, r.dir, 2); got != "M1" {
			t.Fatalf("dispatcher queue %q, want M1 as an order", got)
		}
		if strings.Contains(sentTexts(r.s, r.wa), reply) {
			t.Fatalf("a code of another chat was told here:\n%s", sentTexts(r.s, r.wa))
		}
	})

	t.Run("an Announcement that does not speak for the session gets no code", func(t *testing.T) {
		r := newAnnounceRig(t)
		clock := useClock(r.s, 1000)
		r.openCode(t, 1, "P1", fallbackOtherAnn, "1k7q")
		sayAt(r, clock, fallbackOtherAnn, "M1", "allow 1", 1050)
		if got := queueIDs(t, r.dir, 4); got != "M1" {
			t.Fatalf("session 4 queue %q, want M1 as an order", got)
		}
		if strings.Contains(sentTexts(r.s, r.wa), reply) {
			t.Fatalf("a code was told to a chat that may not answer:\n%s", sentTexts(r.s, r.wa))
		}
	})
}

// A message that already answered a prompt never answers again, whatever the phone redelivers.
func TestPermwaitAnsweringMessageNeverAnswersTwice(t *testing.T) {
	t0 := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC).Unix()
	for _, tc := range []struct{ name, text, nextCode string }{
		{"a typed shortcut", "allow 1", ""},
		{"a typed code", "allow 1k7q", "1k7q"},
	} {
		t.Run(tc.name+" redelivered", func(t *testing.T) {
			r := newAnnounceRig(t)
			clock := useClock(r.s, t0)
			a, ard := r.openCode(t, 1, "A", fallbackAnnounce, "1k7q")
			sayAt(r, clock, fallbackAnnounce, "M1", tc.text, t0+10)
			if got := nextLine(t, a, ard); !got.OK || got.Text != "allow" {
				t.Fatalf("answer %+v", got)
			}
			clock.at(t0 + 20)
			// The next prompt may even carry the same code, by chance.
			code := tc.nextCode
			if code == "" {
				code = "1m2d"
			}
			r.openCode(t, 1, "B", fallbackAnnounce, code)
			sayAt(r, clock, fallbackAnnounce, "M1", tc.text, t0+10)
			if !r.s.perms.IsOpen(1, "B") {
				t.Fatal("the redelivered message answered the next prompt")
			}
			if got := queueIDs(t, r.dir, 2) + queueIDs(t, r.dir, 1); got != "" {
				t.Fatalf("the redelivered message became an order: %q", got)
			}
		})
	}

	t.Run("the ids are kept twice the window and then forgotten", func(t *testing.T) {
		r := newAnnounceRig(t)
		clock := useClock(r.s, t0)
		a, ard := r.openCode(t, 1, "A", fallbackAnnounce, "1k7q")
		sayAt(r, clock, fallbackAnnounce, "M1", "allow 1k7q", t0+10)
		nextLine(t, a, ard)
		count := func() int {
			r.s.perms.Mu.Lock()
			defer r.s.perms.Mu.Unlock()
			return len(r.s.perms.AnsweredIDs)
		}
		if count() != 1 {
			t.Fatalf("%d answering ids kept, want 1", count())
		}
		// Another prompt ends exactly 2 windows after the answer: the id stays. One second
		// later it goes.
		for _, tc := range []struct {
			id   string
			at   int64
			want int
		}{{"X", t0 + 10 + 2*permission.PermWindow, 1}, {"Y", t0 + 10 + 2*permission.PermWindow + 1, 0}} {
			clock.at(tc.at)
			c, _ := r.openIn(t, 3, tc.id, fallbackOtherAnn)
			endWait(t, r.s, c, 3, tc.id)
			if got := count(); got != tc.want {
				t.Fatalf("at %d: %d answering ids kept, want %d", tc.at, got, tc.want)
			}
		}
	})
}

// A prompt that timed out ended by itself, and still counts: the shortcut answers nothing
// that was sent while it was recent.
func TestPermwaitTimedOutPromptBlocksTheShortcut(t *testing.T) {
	t0 := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC).Unix()
	r := newAnnounceRig(t)
	clock := useClock(r.s, t0)
	// A one second wait runs out on the daemon's own timer, the same path a real prompt takes.
	c, err := net.Dial("unix", r.sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	json.NewEncoder(c).Encode(wire.Request{Cmd: "permwait", To: "1", ID: "A", Chat: fallbackAnnounce, Code: "1k7q", Text: "1"})
	waitSent(t, r.s, r.wa, "text "+fallbackAnnounce+" *walkie:* No answer in time")
	clock.at(t0 + 20)
	r.openCode(t, 1, "B", fallbackAnnounce, "1m2d")
	sayAt(r, clock, fallbackAnnounce, "M1", "allow 1", t0+30)
	if !r.s.perms.IsOpen(1, "B") {
		t.Fatal("the shortcut approved a prompt that came right after a timed-out one")
	}
	waitSent(t, r.s, r.wa, "text "+fallbackAnnounce+" *walkie:* "+shortcutRefusal(1))
	if got := queueIDs(t, r.dir, 2); got != "" {
		t.Fatalf("dispatcher queue %q, want no order", got)
	}
}

// askAsDispatcher asks permission for one tool call as dispatcher session 2, whose own group is
// the Announcement. The budget is short, so a wait the test leaves open ends soon.
func askAsDispatcher(t *testing.T, dir string) *permission.PermWaitConn {
	t.Helper()
	old := permission.PermBudget
	permission.PermBudget = 20 * time.Second
	t.Cleanup(func() { permission.PermBudget = old })
	c := &clienv.Env{Dir: dir, Out: io.Discard, Err: io.Discard}
	return permission.AskPermission(c, context.Background(), 2, "Bash", json.RawMessage(`{"command":"touch x.txt","description":"Create x"}`), time.Now())
}

// The code on the last line of the Announcement prompt is the code its wait holds, and typing
// it answers the guard. The dispatcher's own group is the Announcement, where a swipe-reply does
// not work, so its own prompt is built the same way from the first send.
func TestPermissionAnnouncementPromptCarriesItsWaitsCode(t *testing.T) {
	r := newPromptRig(t)
	r.refuse(r.groupOf(t))
	go func() {
		for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
			id := r.openPrompt()
			if id == "" {
				continue
			}
			r.s.perms.Mu.Lock()
			code := r.s.perms.Meta[permission.PermKey{N: 1, ID: id}].Code
			r.s.perms.Mu.Unlock()
			last := strings.Split(r.sent(), "\n")
			want := "Type allow " + code + " or deny " + code + " here within 10 minutes."
			if code == "" || !strings.HasSuffix(last[len(last)-1], want) {
				t.Errorf("registered code %q; last line of the prompt %q, want it to end with %q", code, last[len(last)-1], want)
				code = "1"
			}
			r.s.onMessage(wire.InMsg{Chat: fallbackAnnounce, ID: "CODE1", Text: "deny " + code, Time: afterOpen(r.s)})
			return
		}
	}()
	behavior, _ := decision(t, r.run(t, bashInput, ""))
	if behavior != "deny" {
		t.Fatalf("decision %q, want deny from the typed code", behavior)
	}

	t.Run("the dispatcher's own prompt", func(t *testing.T) {
		r := newPromptRig(t)
		w := askAsDispatcher(t, r.dir)
		sent := r.sent()
		code, held := promptCodeIn(sent), permCodeOn(announceRig{s: r.s}, 2, r.openPrompt())
		last := strings.Split(sent, "\n")
		want := "Type allow " + code + " or deny " + code + " here within 10 minutes."
		if w == nil || held != code || !regexp.MustCompile(`^2[2-9a-hjkmnp-z]{3}$`).MatchString(code) || !strings.HasSuffix(last[len(last)-1], want) {
			t.Fatalf("wait open %v holds code %q; the prompt shows %q, want one code of session 2 on both and on the last line:\n%s", w != nil, held, code, sent)
		}
		if !strings.Contains(sent, "- Tool: Bash\n- Session: #2\n") {
			t.Fatalf("the prompt does not name the session:\n%s", sent)
		}
		r.s.onMessage(wire.InMsg{Chat: fallbackAnnounce, ID: "CODE2", Text: "deny " + code, Time: afterOpen(r.s)})
		if got := w.Answer(); got != "deny" {
			t.Fatalf("answer %q, want deny from the typed code", got)
		}
	})
}

// permCodeOn reads the code the daemon holds for a prompt, "" when it holds none.
func permCodeOn(r announceRig, n int, id string) string {
	r.s.perms.Mu.Lock()
	defer r.s.perms.Mu.Unlock()
	return r.s.perms.Meta[permission.PermKey{N: n, ID: id}].Code
}

// A code answers the wait of its own session only: the session number first, then exactly three
// characters. Any other code opens the wait with no code, so no typed message answers it.
func TestPermwaitRefusesACodeOfAnotherSession(t *testing.T) {
	for _, tc := range []struct {
		name string
		n    int
		code string
		want string
	}{
		{"its own session number then three characters", 1, "1k7q", "1k7q"},
		{"a two digit session number then three characters", 12, "12k7q", "12k7q"},
		{"the number of another session", 1, "2k7q", ""},
		{"the number of a longer session that starts with its own", 1, "12k7q", ""},
		{"four characters after the number", 1, "1k7qz", ""},
		{"two characters after the number", 3, "3k7", ""},
		{"no session number at all", 1, "k7qz", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newAnnounceRig(t)
			r.openCode(t, tc.n, "P1", fallbackAnnounce, tc.code)
			if got := permCodeOn(r, tc.n, "P1"); got != tc.want {
				t.Fatalf("session %d with code %q holds %q, want %q", tc.n, tc.code, got, tc.want)
			}
		})
	}
}

// A code that a prompt in the same chat held in the last 2 windows is not given to a new prompt:
// it is opened with no code, so a typed code can never reach a prompt the user did not read.
// Another chat, or a code gone for longer, is free. A code an open prompt holds is taken from
// both prompts: TestPermwaitSharedCodeAnswersNeither.
func TestPermwaitDoesNotRepeatARecentCode(t *testing.T) {
	t0 := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC).Unix()
	t.Run("two different codes", func(t *testing.T) {
		r := newAnnounceRig(t)
		r.openCode(t, 1, "A", fallbackAnnounce, "1k7q")
		r.openCode(t, 1, "B", fallbackAnnounce, "1m2d")
		if permCodeOn(r, 1, "A") == "" || permCodeOn(r, 1, "B") == "" {
			t.Fatal("two different codes were refused")
		}
	})
	t.Run("a code in another chat", func(t *testing.T) {
		r := newAnnounceRig(t)
		r.openCode(t, 1, "A", fallbackAnnounce, "1k7q")
		r.openCode(t, 1, "B", r.g1, "1k7q")
		if got := permCodeOn(r, 1, "B"); got != "1k7q" {
			t.Fatalf("a prompt in another chat holds %q, want its code", got)
		}
	})
	for _, tc := range []struct {
		name string
		gap  int64
		want string
	}{
		{"a code that closed just now", 5, ""},
		{"a code that closed exactly 2 windows ago", 2 * permission.PermWindow, ""},
		{"a code that closed more than 2 windows ago", 2*permission.PermWindow + 1, "1k7q"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newAnnounceRig(t)
			clock := useClock(r.s, t0)
			c, _ := r.openCode(t, 1, "A", fallbackAnnounce, "1k7q")
			endWait(t, r.s, c, 1, "A")
			clock.at(t0 + tc.gap)
			r.openCode(t, 1, "B", fallbackAnnounce, "1k7q")
			if got := permCodeOn(r, 1, "B"); got != tc.want {
				t.Fatalf("the prompt holds %q, want %q", got, tc.want)
			}
		})
	}
}

// A code answers its prompt only when the message was sent after the second the prompt opened.
// A message from a phone that was offline may have been typed off an older prompt that showed
// the same code, so it answers nothing. A message dated later than now counts as sent now.
func TestPermwaitLateCodeAnswersNothing(t *testing.T) {
	t0 := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC).Unix()
	// Prompt A showed the code and ended. Two windows later its code is free, and prompt B
	// draws it again, as in BUG-0159.
	tB := t0 + 2*permission.PermWindow + 1
	for _, tc := range []struct {
		name string
		// now is the daemon's clock when the message comes; sent is its WhatsApp time.
		now, sent int64
		answers   bool
	}{
		{"sent off the older prompt, before this one opened", tB + 10, t0 - 5, false},
		{"sent in the second the prompt opened", tB + 10, tB, false},
		{"sent one second after the prompt opened", tB + 10, tB + 1, true},
		{"dated later than now, while now is the second the prompt opened", tB, tB + 60, false},
		{"dated far in the future, after the prompt opened", tB + 10, math.MaxInt64, true},
		{"dated at second zero", tB + 10, 0, false},
		{"dated with no time at all, which reads as long before second zero", tB + 10, time.Time{}.Unix(), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newAnnounceRig(t)
			clock := useClock(r.s, t0)
			a, _ := r.openCode(t, 1, "A", fallbackAnnounce, "1k7q")
			endWait(t, r.s, a, 1, "A")
			clock.at(tB)
			b, brd := r.openCode(t, 1, "B", fallbackAnnounce, "1k7q")
			if got := permCodeOn(r, 1, "B"); got != "1k7q" {
				t.Fatalf("prompt B holds %q, want the code A showed", got)
			}
			clock.at(tc.now)
			r.s.onMessage(wire.InMsg{Chat: fallbackAnnounce, ID: "M1", Text: "allow 1k7q", Time: tc.sent})
			if tc.answers {
				if got := nextLine(t, b, brd); !got.OK || got.Text != "allow" {
					t.Fatalf("answer %+v, want allow", got)
				}
				return
			}
			if !r.s.perms.IsOpen(1, "B") {
				t.Fatal("a code sent before prompt B opened answered it")
			}
			waitSent(t, r.s, r.wa, "text "+fallbackAnnounce+" *walkie:* "+lateReply(1))
			if sent := sentTexts(r.s, r.wa); strings.Contains(sent, "1k7q") {
				t.Fatalf("the reply holds the code:\n%s", sent)
			}
			// The message was dealt with: the phone sending it again, even dated after B
			// opened, answers nothing either.
			clock.at(tB + 10)
			r.s.onMessage(wire.InMsg{Chat: fallbackAnnounce, ID: "M1", Text: "allow 1k7q", Time: tB + 1})
			if !r.s.perms.IsOpen(1, "B") {
				t.Fatal("the late message answered prompt B when it came again")
			}
			if got := queueIDs(t, r.dir, 2) + queueIDs(t, r.dir, 1); got != "" {
				t.Fatalf("the late code went on as an order: %q", got)
			}
		})
	}

	t.Run("an Announcement that does not speak for the session gets no line", func(t *testing.T) {
		r := newAnnounceRig(t)
		clock := useClock(r.s, tB)
		r.openCode(t, 1, "B", fallbackOtherAnn, "1k7q")
		clock.at(tB + 10)
		r.s.onMessage(wire.InMsg{Chat: fallbackOtherAnn, ID: "M1", Text: "allow 1k7q", Time: tB - 5})
		if !r.s.perms.IsOpen(1, "B") {
			t.Fatal("a chat that may not answer for #1 answered its prompt")
		}
		if got := queueIDs(t, r.dir, 4); got != "M1" {
			t.Fatalf("session 4 queue %q, want M1 as an order", got)
		}
		if strings.Contains(sentTexts(r.s, r.wa), lateReply(1)) {
			t.Fatal("a chat that may not answer for #1 was told about its prompt")
		}
	})
}

// lateReply is the one line a typed code gets when its prompt opened in or after the second the
// message was sent. It holds no code: the user may not have read the prompt that is open now.
func lateReply(n int) string {
	return "#" + strconv.Itoa(n) + ": that code is older than this prompt, so it answered nothing. Type the code on the prompt above."
}

// sharedReply is the one line a typed code gets when two open prompts of session n showed it. It
// holds no code.
func sharedReply(n int) string {
	return "#" + strconv.Itoa(n) + " showed that code on two permission prompts, so it answers neither. Answer in the terminal."
}

// Two open prompts of one session that showed the same code both lose it. A code typed off either
// one answers neither, the chat gets one line with no code in it, and the message is no order.
func TestPermwaitSharedCodeAnswersNeither(t *testing.T) {
	const reply = "text " + fallbackAnnounce + " *walkie:* "
	t0 := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC).Unix()
	// two opens A, then B with the same code, and returns their connections.
	two := func(t *testing.T, r announceRig, clock *permClock) (net.Conn, net.Conn) {
		a, _ := r.openCode(t, 1, "A", fallbackAnnounce, "1k7q")
		clock.at(t0 + 10)
		b, _ := r.openCode(t, 1, "B", fallbackAnnounce, "1k7q")
		return a, b
	}
	for _, tc := range []struct {
		name, word string
		// open opens the prompts and says which ones must still be open after the typed code.
		open func(t *testing.T, r announceRig, clock *permClock) []string
	}{
		{"allow with both prompts open", "allow", func(t *testing.T, r announceRig, clock *permClock) []string {
			two(t, r, clock)
			return []string{"A", "B"}
		}},
		{"deny with both prompts open", "deny", func(t *testing.T, r announceRig, clock *permClock) []string {
			two(t, r, clock)
			return []string{"A", "B"}
		}},
		{"the first prompt ended and the second is still open", "allow", func(t *testing.T, r announceRig, clock *permClock) []string {
			a, _ := two(t, r, clock)
			endWait(t, r.s, a, 1, "A")
			return []string{"B"}
		}},
		{"a third prompt opened after two shared the code", "allow", func(t *testing.T, r announceRig, clock *permClock) []string {
			two(t, r, clock)
			clock.at(t0 + 20)
			r.openCode(t, 1, "C", fallbackAnnounce, "1k7q")
			return []string{"A", "B", "C"}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newAnnounceRig(t)
			clock := useClock(r.s, t0)
			open := tc.open(t, r, clock)
			sayAt(r, clock, fallbackAnnounce, "M1", tc.word+" 1k7q", t0+30)
			for _, id := range open {
				if !r.s.perms.IsOpen(1, id) {
					t.Fatalf("the shared code answered prompt %s", id)
				}
				if got := permCodeOn(r, 1, id); got != "" {
					t.Fatalf("prompt %s still holds %q", id, got)
				}
			}
			waitSent(t, r.s, r.wa, reply+sharedReply(1))
			if sent := sentTexts(r.s, r.wa); strings.Contains(sent, "1k7q") {
				t.Fatalf("the reply holds the code:\n%s", sent)
			}
			if got := queueIDs(t, r.dir, 2) + queueIDs(t, r.dir, 1); got != "" {
				t.Fatalf("the typed code went on as an order: %q", got)
			}
		})
	}

	t.Run("the code stays taken two windows after both prompts end", func(t *testing.T) {
		r := newAnnounceRig(t)
		clock := useClock(r.s, t0)
		a, b := two(t, r, clock)
		endWait(t, r.s, a, 1, "A")
		endWait(t, r.s, b, 1, "B")
		clock.at(t0 + 10 + 2*permission.PermWindow)
		r.openCode(t, 1, "C", fallbackAnnounce, "1k7q")
		clock.at(t0 + 10 + 2*permission.PermWindow + 1)
		r.openCode(t, 1, "D", fallbackAnnounce, "1k7q")
		// C is still open and its phone shows the code, so D cannot get it either.
		if c, d := permCodeOn(r, 1, "C"), permCodeOn(r, 1, "D"); c != "" || d != "" {
			t.Fatalf("C holds %q and D holds %q, want no code on either", c, d)
		}
	})

	t.Run("an Announcement that does not speak for the session gets no line", func(t *testing.T) {
		r := newAnnounceRig(t)
		clock := useClock(r.s, t0)
		r.openCode(t, 1, "A", fallbackOtherAnn, "1k7q")
		clock.at(t0 + 10)
		r.openCode(t, 1, "B", fallbackOtherAnn, "1k7q")
		sayAt(r, clock, fallbackOtherAnn, "M1", "allow 1k7q", t0+30)
		if got := queueIDs(t, r.dir, 4); got != "M1" {
			t.Fatalf("session 4 queue %q, want M1 as an order", got)
		}
		if strings.Contains(sentTexts(r.s, r.wa), sharedReply(1)) {
			t.Fatal("a chat that may not answer for #1 was told about its prompts")
		}
	})

	t.Run("allow 1 still points at the prompt, and a swipe-reply still answers its own prompt", func(t *testing.T) {
		r := newAnnounceRig(t)
		clock := useClock(r.s, t0)
		two(t, r, clock)
		sayAt(r, clock, fallbackAnnounce, "M1", "allow 1", t0+30)
		waitSent(t, r.s, r.wa, reply+shortcutRefusal(1))
		if !r.s.perms.IsOpen(1, "A") || !r.s.perms.IsOpen(1, "B") {
			t.Fatal("a refused allow 1 answered a prompt")
		}
		r.s.onMessage(wire.InMsg{Chat: fallbackAnnounce, ID: "R1", Text: "deny", Quoted: "B"})
		if r.s.perms.IsOpen(1, "B") || !r.s.perms.IsOpen(1, "A") {
			t.Fatal("the swipe-reply to B did not answer B alone")
		}
	})
}
