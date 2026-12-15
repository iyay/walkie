package permission

import (
	"strconv"
	"testing"
	"time"
)

// roomA and roomB are two Announcement chats. They hold no real group id.
const roomA, roomB = "room-a@g.us", "room-b@g.us"

// testClock is the second a test table reads as now. The test moves it by hand.
type testClock struct{ now int64 }

// table makes a wait table that reads its time off clock. Its history starts at second zero, so
// allow <n> is not refused as if the daemon had just started.
func table(clock *testClock) *PermWaits {
	p := NewPermWaits()
	p.Started = 0
	p.Now = func() time.Time { return time.Unix(clock.now, 0) }
	return p
}

// openWait opens the wait of session n's prompt msgID the way the daemon does: it draws the code
// the hook printed, then writes down the chat and the second the wait opened. It returns what the
// prompt holds and what it shares.
func openWait(p *PermWaits, n int, msgID, chat, code string) (own, shared string) {
	p.Mu.Lock()
	defer p.Mu.Unlock()
	key := PermKey{N: n, ID: msgID}
	p.Open[key] = make(chan string, 1)
	own, shared, dropped := p.DrawCode(chat, code, msgID)
	p.Meta[key] = PermMeta{Chat: chat, Opened: p.Now().Unix(), Code: own, Shared: shared, Dropped: dropped}
	return own, shared
}

// everyone lets the chat speak for every session.
func everyone(int) bool { return true }

// A code a prompt showed stays taken, whether that prompt has a wait or only a note. Another
// prompt of the chat that draws it shares it, so a typed code answers neither prompt.
func TestPermWaitsNotedCodeStaysTaken(t *testing.T) {
	const code = "1k7q"
	t0 := 4 * PermWindow
	type step struct {
		// wait opens the prompt's wait. Without it the prompt only went out and was noted.
		wait bool
		id   string
		// room is the chat the prompt went to, roomA when it is empty.
		room string
		// after is how many seconds after the first step this one comes.
		after int64
		// own and shared are what a wait holds and shares when it opens.
		own, shared string
	}
	for _, tc := range []struct {
		name  string
		steps []step
		// answers is the prompt a typed code answers at the end, "" for none.
		answers string
	}{
		{"a note, then another prompt's wait", []step{{id: "A"}, {wait: true, id: "B", after: 5, shared: code}}, ""},
		{"a prompt's own note, then its own wait", []step{{id: "A"}, {wait: true, id: "A", after: 5, own: code}}, "A"},
		{"two notes, then one wait opens", []step{{id: "A"}, {id: "B", after: 2}, {wait: true, id: "A", after: 5, shared: code}}, ""},
		{"two notes, then both waits open", []step{{id: "A"}, {id: "B", after: 2}, {wait: true, id: "A", after: 5, shared: code}, {wait: true, id: "B", after: 7, shared: code}}, ""},
		{"a note made while an open prompt shows the code", []step{{wait: true, id: "A", own: code}, {id: "B", after: 5}}, ""},
		{"a note exactly 2 windows old, then another prompt's wait", []step{{id: "A"}, {wait: true, id: "B", after: 2 * PermWindow, shared: code}}, ""},
		{"a note older than 2 windows, then another prompt's wait", []step{{id: "A"}, {wait: true, id: "B", after: 2*PermWindow + 1, own: code}}, "B"},
		{"a note in another chat, then a prompt's wait", []step{{id: "A", room: roomB}, {wait: true, id: "B", after: 5, own: code}}, "B"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clock := &testClock{now: t0}
			p := table(clock)
			var waits []string
			for _, s := range tc.steps {
				clock.now = t0 + s.after
				room := s.room
				if room == "" {
					room = roomA
				}
				if !s.wait {
					p.NoteCode(room, code, 1, s.id, clock.now)
					continue
				}
				waits = append(waits, s.id)
				if own, shared := openWait(p, 1, s.id, room, code); own != s.own || shared != s.shared {
					t.Fatalf("prompt %s holds %q and shares %q, want %q and %q", s.id, own, shared, s.own, s.shared)
				}
			}
			clock.now += 10
			out, _ := p.AnswerCode(roomA, code, "allow", "T1", clock.now, everyone)
			if tc.answers != "" && (out != CodeAnswered || p.IsOpen(1, tc.answers)) {
				t.Fatalf("the typed code did %v, want it to answer prompt %s", out, tc.answers)
			}
			if _, shared := p.SharedCode(roomA, code, everyone); tc.answers == "" && (out != CodeNoMatch || !shared) {
				t.Fatalf("the typed code did %v and shared is %v, want no answer and a shared code", out, shared)
			}
			for _, id := range waits {
				if id != tc.answers && !p.IsOpen(1, id) {
					t.Fatalf("prompt %s is gone", id)
				}
			}
		})
	}
}

// A prompt that draws a code only an ended prompt had holds none, but the phone shows the code on
// it. So the code stays taken while that prompt is open and for 2 windows after it ends, also once
// the ended prompt is forgotten, and a code typed off it answers no newer prompt (BUG-0173). The
// steps of TestPermWaitsNotedCodeStaysTaken cannot end a prompt, so this table stands beside it.
func TestPermWaitsDroppedCodeStaysTaken(t *testing.T) {
	const code = "1k7q"
	t0 := 4 * PermWindow
	// Prompt A ends at t0. Prompt B opens 1 second before A's record runs out, so B gets no code.
	tB := t0 + 2*PermWindow - 1
	for _, tc := range []struct {
		name string
		// ended is how many seconds after B opened it ends, 0 when it stays open.
		ended int64
		// drawn is how many seconds after B opened prompt C draws the code.
		drawn int64
		// own is the code C holds, and out what a typed code then does.
		own string
		out CodeOutcome
	}{
		{"C draws while B is open and A is forgotten", 0, 2, "", CodeNoMatch},
		{"C draws just after B ended", 2, 3, "", CodeNoMatch},
		{"C draws exactly 2 windows after B ended", 2, 2 + 2*PermWindow, "", CodeNoMatch},
		{"C draws more than 2 windows after B ended", 2, 3 + 2*PermWindow, code, CodeAnswered},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clock := &testClock{now: t0}
			p := table(clock)
			openWait(p, 1, "A", roomA, code)
			p.Drop(PermKey{N: 1, ID: "A"})
			clock.now = tB
			if own, shared := openWait(p, 1, "B", roomA, code); own != "" || shared != "" {
				t.Fatalf("prompt B holds %q and shares %q, want neither", own, shared)
			}
			if tc.ended > 0 {
				clock.now = tB + tc.ended
				p.Drop(PermKey{N: 1, ID: "B"})
			}
			clock.now = tB + tc.drawn
			if own, shared := openWait(p, 1, "C", roomA, code); own != tc.own || shared != "" {
				t.Fatalf("prompt C holds %q and shares %q, want %q and nothing shared", own, shared, tc.own)
			}
			clock.now += 10
			if out, _ := p.AnswerCode(roomA, code, "allow", "T1", clock.now, everyone); out != tc.out || p.IsOpen(1, "C") == (tc.out == CodeAnswered) {
				t.Fatalf("the typed code did %v and C is open %v, want %v", out, p.IsOpen(1, "C"), tc.out)
			}
			if tc.ended == 0 && !p.IsOpen(1, "B") {
				t.Fatal("the typed code answered prompt B, which holds no code")
			}
		})
	}
}

// A prompt opened when it went out, the second of its note, not when its wait opened. A queued
// prompt went out when the outbox sent it, before or after its wait opened. A code or allow 1
// sent after that second answers it; one sent in that second or before answers nothing. A prompt
// with no note opened when its wait opened.
func TestPermWaitsPromptOpensAtItsNote(t *testing.T) {
	const code = "1k7q"
	t0 := 4 * PermWindow
	for _, tc := range []struct {
		name  string
		noted bool
		// move is how many seconds after the note the outbox sent a queued prompt, 0 when it was
		// not queued. The wait opens 5 seconds after the note.
		move int64
		// sent is how many seconds after the note the answer was sent.
		sent int64
		// typed sends allow 1 instead of the code.
		typed   bool
		answers bool
	}{
		{"noted, the code sent before the wait opened", true, 0, 3, false, true},
		{"noted, the code sent in the second of the note", true, 0, 0, false, false},
		{"not noted, the code sent before the wait opened", false, 0, 3, false, false},
		{"noted, allow 1 sent before the wait opened", true, 0, 3, true, true},
		{"noted, allow 1 sent in the second of the note", true, 0, 0, true, false},
		{"queued and sent out before the wait opened, the code sent before that", true, 3, 2, false, false},
		{"queued and sent out after the wait opened, the code sent before that", true, 8, 7, false, false},
		{"queued and sent out after the wait opened, allow 1 sent before that", true, 8, 7, true, false},
		{"queued and sent out after the wait opened, the code sent after that", true, 8, 9, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clock := &testClock{now: t0}
			p := table(clock)
			if tc.noted {
				p.NoteCode(roomA, code, 1, "A", t0)
			}
			if tc.move > 0 && tc.move < 5 {
				clock.now = t0 + tc.move
				p.MoveNote(roomA, "A", clock.now)
			}
			clock.now = t0 + 5
			openWait(p, 1, "A", roomA, code)
			if tc.move > 5 {
				clock.now = t0 + tc.move
				p.MoveNote(roomA, "A", clock.now)
			}
			clock.now = t0 + 10
			var answered bool
			if tc.typed {
				answered = p.AnswerTyped(roomA, 1, "allow", t0+tc.sent, "T1")
			} else {
				out, _ := p.AnswerCode(roomA, code, "allow", "T1", t0+tc.sent, everyone)
				answered = out == CodeAnswered
				if !answered && out != CodeLate {
					t.Fatalf("the code did %v, want it late", out)
				}
			}
			if answered != tc.answers || p.IsOpen(1, "A") == tc.answers {
				t.Fatalf("answered %v and the prompt open %v, want answered %v", answered, p.IsOpen(1, "A"), tc.answers)
			}
		})
	}
}

// A queued prompt reaches the phone only when the outbox sends it. While it waits, time alone never
// frees its code, whatever became of its note or its wait. From the send its code stays taken for
// 2 windows, or 2 windows from its wait's end when that comes later, and once the outbox no longer
// holds it, no longer.
func TestPermWaitsQueuedPromptKeepsItsCodeFromItsSend(t *testing.T) {
	t0 := 4 * PermWindow
	for _, tc := range []struct {
		name string
		// opened, ended and sent are how many seconds after the queue the prompt's wait opened,
		// its wait ended and the outbox sent it; 0 when its wait never opened or never ended.
		opened, ended, sent int64
	}{
		{"its note alive", 0, 0, 30},
		{"its note older than 2 windows", 0, 0, 2*PermWindow + 30},
		{"its wait open", 5, 90, 30},
		{"its wait ended less than 2 windows before", 5, 590, 1500},
		{"its wait ended more than 2 windows before", 5, 590, 590 + 2*PermWindow + 30},
	} {
		t.Run(tc.name, func(t *testing.T) {
			last := max(tc.sent, tc.ended)
			for _, c := range []struct {
				when string
				at   int64
				held bool
			}{
				{"still queued, 1 second before the send", tc.sent - 1, true},
				{"1 second after the send", tc.sent + 1, true},
				{"2 windows after the send or the later end of its wait", last + 2*PermWindow, true},
				{"1 second more", last + 2*PermWindow + 1, false},
			} {
				if own := queuedThenDraw(t0, tc.opened, tc.ended, tc.sent, t0+c.at); (own == "") != c.held {
					t.Fatalf("%s: a new prompt holds %q, want the code taken %v", c.when, own, c.held)
				}
			}
		})
	}
}

// queuedThenDraw plays one queued prompt in a new table, as the daemon meets it, up to second
// until: noted at t0 while the outbox holds it, its wait opened and ended, then sent by the
// outbox, which no longer holds it after that. A step at second 0 does not happen. Then a new
// prompt of the chat draws the same code, and it returns what that prompt holds.
func queuedThenDraw(t0, opened, ended, sent, until int64) string {
	const code = "1k7q"
	clock := &testClock{now: t0}
	p := table(clock)
	p.NoteQueued(roomA, code, 1, "A", t0)
	at := func(sec int64, step func()) {
		if sec > 0 && t0+sec <= until {
			clock.now = t0 + sec
			step()
		}
	}
	end := func() { p.Drop(PermKey{N: 1, ID: "A"}) }
	at(opened, func() { openWait(p, 1, "A", roomA, code) })
	if ended < sent {
		at(ended, end)
	}
	at(sent, func() {
		p.MoveNote(roomA, "A", clock.now)
		p.Unqueue([]string{"A"})
	})
	if ended > sent {
		at(ended, end)
	}
	clock.now = until
	own, _ := openWait(p, 1, "NEW", roomA, code)
	return own
}

// A queued prompt is not on the phone, so no typed message answers it, whatever second it carries:
// its code is late, allow 1 answers nothing, and it shows no code to point at. That stays so when
// the outbox gives up on it. Once the outbox sends it, it opened in the second the send began, also
// when its wait shows a code its note did not, and from there it is answered like any prompt.
func TestPermWaitsQueuedPromptOpensOnlyWhenSent(t *testing.T) {
	const noted = "1k7q"
	t0 := 4 * PermWindow
	for _, tc := range []struct {
		name string
		// code is the code the wait shows; it opens 5 seconds after the queue. sent is when the
		// outbox sent the prompt, 0 when it did not, and gaveUp lets it go unsent.
		code   string
		sent   int64
		gaveUp bool
		// shortcut types allow 1 instead of the code, at second typed. shows says the prompt
		// points at a code by then, and answers that the message took it.
		shortcut       bool
		typed          int64
		shows, answers bool
	}{
		{"queued, the code", noted, 0, false, false, 50, false, false},
		{"queued, allow 1", noted, 0, false, true, 50, false, false},
		{"given up, the code", noted, 0, true, false, 50, false, false},
		{"given up, allow 1", noted, 0, true, true, 50, false, false},
		{"sent, the code in the second of the send", noted, 30, false, false, 30, true, false},
		{"sent, the code 1 second after", noted, 30, false, false, 31, true, true},
		{"sent, allow 1 in the second of the send", noted, 30, false, true, 30, true, false},
		{"sent, allow 1 1 second after", noted, 30, false, true, 31, true, true},
		{"sent before its wait opened, the code 1 second after", noted, 3, false, false, 4, true, true},
		{"its wait shows another code, that code before the send", "1m2d", 30, false, false, 20, true, false},
		{"its wait shows another code, that code 1 second after", "1m2d", 30, false, false, 31, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clock := &testClock{now: t0}
			p := queuedThenSent(clock, noted, tc.code, tc.sent, tc.gaveUp)
			clock.now = t0 + 60
			if got := p.HasOpenCode(roomA, 1); got != tc.shows {
				t.Fatalf("the prompt points at a code %v, want %v", got, tc.shows)
			}
			answered := typedAnswer(t, p, tc.code, tc.shortcut, t0+tc.typed)
			if answered != tc.answers || p.IsOpen(1, "A") == tc.answers {
				t.Fatalf("answered %v and the prompt open %v, want answered %v", answered, p.IsOpen(1, "A"), tc.answers)
			}
		})
	}
}

// queuedThenSent plays prompt A of session 1 in a new table, noted with code noted while the
// outbox holds it: its wait opens 5 seconds later showing code, the outbox sends it sent seconds
// after the note, 0 for never, and lets it go once it sent it or when gaveUp.
func queuedThenSent(clock *testClock, noted, code string, sent int64, gaveUp bool) *PermWaits {
	t0 := clock.now
	p := table(clock)
	p.NoteQueued(roomA, noted, 1, "A", t0)
	send := func() {
		clock.now = t0 + sent
		p.MoveNote(roomA, "A", clock.now)
	}
	if sent > 0 && sent < 5 {
		send()
	}
	clock.now = t0 + 5
	openWait(p, 1, "A", roomA, code)
	if sent >= 5 {
		send()
	}
	if sent > 0 || gaveUp {
		p.Unqueue([]string{"A"})
	}
	return p
}

// typedAnswer types allow 1, or else allow and code, sent at second at, in roomA. It says whether
// the message took a prompt. A code that took none must be late.
func typedAnswer(t *testing.T, p *PermWaits, code string, shortcut bool, at int64) bool {
	t.Helper()
	if shortcut {
		return p.AnswerTyped(roomA, 1, "allow", at, "T1")
	}
	out, _ := p.AnswerCode(roomA, code, "allow", "T1", at, everyone)
	if out != CodeAnswered && out != CodeLate {
		t.Fatalf("the code did %v, want it late", out)
	}
	return out == CodeAnswered
}

// A queued prompt's records never run out while the outbox holds it, so however often a wait opens
// and ends on it, it keeps one record of an ended wait. Once the outbox gives up on it, its records
// and the mark that it never went out run out 2 windows after its wait last ended.
func TestPermWaitsQueuedPromptKeepsOneRecordAndLeavesNoneBehind(t *testing.T) {
	const code = "1k7q"
	t0 := 4 * PermWindow
	clock := &testClock{now: t0}
	p := table(clock)
	p.NoteQueued(roomA, code, 1, "A", t0)
	for i := int64(1); i <= 50; i++ {
		clock.now = t0 + i
		openWait(p, 1, "A", roomA, code)
		p.Drop(PermKey{N: 1, ID: "A"})
	}
	if len(p.Closed) != 1 {
		t.Fatalf("%d records of the ended waits of one queued prompt, want 1", len(p.Closed))
	}
	p.Unqueue([]string{"A"})
	clock.now = t0 + 50 + 2*PermWindow + 1
	if own, _ := openWait(p, 1, "NEW", roomA, code); own != code {
		t.Fatalf("a new prompt holds %q, want the code free", own)
	}
	if len(p.Closed)+len(p.notes)+len(p.queued)+len(p.unsent) != 0 {
		t.Fatalf("records left: ended %v, notes %v, queued %v, never sent %v", p.Closed, p.notes, p.queued, p.unsent)
	}
}

// A prompt that went out with a code and has no wait yet is a recent prompt of its session.
// allow <n> answers nothing while its note is younger than one window, as for a prompt that ended.
func TestPermWaitsNoteBlocksTheShortcut(t *testing.T) {
	t0 := 4 * PermWindow
	for _, tc := range []struct {
		name string
		// noteN, noteID and noteCode are the session, message and code of the noted prompt.
		noteN            int
		noteID, noteCode string
		// sent is how many seconds after the note allow 1 was sent.
		sent    int64
		answers bool
	}{
		{"a note of session 1 younger than one window", 1, "A", "1k7q", 30, false},
		{"the prompt's own note, then its own wait", 1, "B", "1m2d", 30, true},
		{"a note of session 1 older than one window", 1, "A", "1k7q", PermWindow + 1, true},
		{"a note of session 2", 2, "A", "2k7q", 30, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clock := &testClock{now: t0}
			p := table(clock)
			p.NoteCode(roomA, tc.noteCode, tc.noteN, tc.noteID, t0)
			clock.now = t0 + 10
			openWait(p, 1, "B", roomA, "1m2d")
			clock.now = t0 + tc.sent
			if got := p.AnswerTyped(roomA, 1, "allow", clock.now, "T1"); got != tc.answers {
				t.Fatalf("allow 1 answered %v, want %v", got, tc.answers)
			}
			if p.IsOpen(1, "B") == tc.answers {
				t.Fatalf("prompt B open is %v after the shortcut", p.IsOpen(1, "B"))
			}
		})
	}
}

// A prompt whose wait came with no code of its session left no note, so walkie cannot tell when
// the phone showed it. allow <n> never answers it, whatever else is open. A prompt that showed a
// code and lost it to an older prompt holds no code either, but it is not marked: the shortcut
// still answers it. The table above sets up a note and a prompt with a code on every row, so these
// rows get their own.
func TestPermWaitsNoCodeTakesNoShortcut(t *testing.T) {
	t0 := 4 * PermWindow
	// Prompt B opens more than one window after t0, so a prompt that ended at t0 is not recent.
	tB := t0 + PermWindow + 5
	for _, tc := range []struct {
		name string
		// noCode opens B the way the daemon opens a wait with no code of its session. Otherwise B
		// draws 1m2d, which prompt A showed and ended with at t0, so B keeps no code of its own.
		noCode bool
		// otherN, when not 0, opens prompt C of that session with a code of its own just before B.
		otherN int
		// sent is how many seconds after B opened allow 1 was sent.
		sent    int64
		answers bool
	}{
		{"the only prompt of its session", true, 0, 30, false},
		{"long after it opened", true, 0, PermWindow - 1, false},
		{"next to an open prompt of its session that has a code", true, 1, 30, false},
		{"next to an open prompt of another session", true, 2, 30, false},
		{"not marked, with its code dropped for an older prompt's", false, 0, 30, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clock := &testClock{now: t0}
			p := table(clock)
			if !tc.noCode {
				openWait(p, 1, "A", roomA, "1m2d")
				p.Drop(PermKey{N: 1, ID: "A"})
			}
			clock.now = tB - 1
			if tc.otherN != 0 {
				openWait(p, tc.otherN, "C", roomA, strconv.Itoa(tc.otherN)+"k7q")
			}
			clock.now = tB
			b := PermKey{N: 1, ID: "B"}
			if tc.noCode {
				openWait(p, 1, "B", roomA, "")
				p.Meta[b] = PermMeta{Chat: roomA, Opened: tB, NoCode: true}
			} else if own, _ := openWait(p, 1, "B", roomA, "1m2d"); own != "" || p.Meta[b].Dropped != "1m2d" {
				t.Fatalf("prompt B holds %q and dropped %q, want the code dropped", own, p.Meta[b].Dropped)
			}
			clock.now = tB + tc.sent
			if got := p.AnswerTyped(roomA, 1, "allow", clock.now, "T1"); got != tc.answers {
				t.Fatalf("allow 1 answered %v, want %v", got, tc.answers)
			}
			if p.IsOpen(1, "B") == tc.answers {
				t.Fatalf("prompt B open is %v after the shortcut", p.IsOpen(1, "B"))
			}
		})
	}
}

// A prompt waits in a chat when it was sent there, or when walkie does not know where it went.
func TestPermWaitsWaitsIn(t *testing.T) {
	const here, there = "120363000000000001@g.us", "120363000000000002@g.us"
	for _, c := range []struct {
		name string
		meta *PermMeta
		want bool
	}{
		{"a prompt sent to this chat", &PermMeta{Chat: here}, true},
		{"a prompt sent to another chat", &PermMeta{Chat: there}, false},
		{"a prompt whose chat is empty", &PermMeta{}, true},
		{"a prompt with no meta at all", nil, true},
	} {
		p := NewPermWaits()
		key := PermKey{N: 1, ID: "M1"}
		p.Open[key] = make(chan string, 1)
		if c.meta != nil {
			p.Meta[key] = *c.meta
		}
		if got := p.WaitsIn(here); got != c.want {
			t.Fatalf("%s: WaitsIn = %v, want %v", c.name, got, c.want)
		}
	}
	if NewPermWaits().WaitsIn(here) {
		t.Fatal("no open prompt still waits")
	}
}
