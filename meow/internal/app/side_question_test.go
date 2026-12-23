package app

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
	"unicode/utf8"

	"walkie/internal/delivery"
	"walkie/internal/statedir"
	"walkie/internal/wire"
	"walkie/internal/workspaces"
)

// echoQuestion is a claude that answers with the last line it was asked.
const echoQuestion = `for asked; do :; done
printf '{"is_error":false,"result":"%s"}' "$(printf '%s' "$asked" | /usr/bin/tail -n 1)"`

// giveClaude makes session n a Claude Code session whose conversation is on disk and whose PATH
// holds only a script named claude. It returns that PATH.
func giveClaude(t *testing.T, dir string, n int, body string) string {
	t.Helper()
	home, bin := t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	project := filepath.Join(home, ".claude", "projects", "-Users-x-proj")
	if err := os.MkdirAll(project, 0o700); err != nil {
		t.Fatal(err)
	}
	writeLines(t, filepath.Join(project, "abc-123.jsonl"), "{}")
	if err := os.WriteFile(filepath.Join(bin, "claude"), []byte("#!/bin/sh\n"+body+"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	for name, v := range map[string]string{"harness": "Claude Code", "harness-id": "abc-123", "path": bin, "start-dir": t.TempDir()} {
		if err := statedir.WriteFile(filepath.Join(statedir.SessionDir(dir, n), name), v+"\n"); err != nil {
			t.Fatal(err)
		}
	}
	return bin
}

// noQuestionOpen fails when session n still has the file of a running question, which would make
// the next daemon start tell the group that the answer was lost.
func noQuestionOpen(t *testing.T, dir string, n int) {
	t.Helper()
	if _, err := os.Stat(filepath.Join(statedir.SessionDir(dir, n), sideQuestionFile)); !os.IsNotExist(err) {
		t.Fatalf("the running question is still on record: %v", err)
	}
}

// fillOutbox puts as many sends in the group's queue as it can hold.
func fillOutbox(t *testing.T, s *server, group string) {
	t.Helper()
	for i := range delivery.OutboxCap {
		it := delivery.OutboxItem{ID: strconv.Itoa(i), Kind: delivery.OutboxText, Req: wire.Request{Cmd: "send", To: group, Text: "waits"}, Queued: time.Now()}
		if _, err := s.out.Add(it); err != nil {
			t.Fatal(err)
		}
	}
}

func TestSideQuestion(t *testing.T) {
	bytes := func(context.Context) ([]byte, error) { return []byte("x"), nil }
	remove := func(name string) func(*testing.T, *server, string, string) {
		return func(t *testing.T, _ *server, dir, _ string) {
			if err := os.Remove(filepath.Join(statedir.SessionDir(dir, 1), name)); err != nil {
				t.Fatal(err)
			}
		}
	}
	write := func(name, text string) func(*testing.T, *server, string, string) {
		return func(t *testing.T, _ *server, dir, _ string) {
			if err := statedir.WriteFile(filepath.Join(statedir.SessionDir(dir, 1), name), text); err != nil {
				t.Fatal(err)
			}
		}
	}
	hold := func(_ *testing.T, s *server, _, group string) {
		s.onMessage(wire.InMsg{Chat: group, ID: "H", Text: "/hold"})
	}
	for _, c := range []struct {
		name   string
		body   string // what the fake claude runs; empty means it repeats the question
		msg    wire.InMsg
		before func(t *testing.T, s *server, dir, group string)
		want   string   // the whole reply; empty means the message goes on to the agent
		marks  []string // what the question carries, in order
	}{
		{name: "a question", msg: wire.InMsg{Text: "/btw which branch?"}, want: "*btw:* which branch?", marks: []string{"💭", "✅"}},
		{name: "any case and outer spaces", msg: wire.InMsg{Text: "  /BTW   which branch? "}, want: "*btw:* which branch?", marks: []string{"💭", "✅"}},
		{name: "on the next line", msg: wire.InMsg{Text: "/btw\nwhich branch?"}, want: "*btw:* which branch?", marks: []string{"💭", "✅"}},
		{name: "a question that starts like a flag", msg: wire.InMsg{Text: "/btw --version"}, want: "*btw:* --version", marks: []string{"💭", "✅"}},
		{name: "while the session is paused", msg: wire.InMsg{Text: "/btw which branch?"}, want: "*btw:* which branch?", marks: []string{"💭", "✅"},
			before: write("stop", "")},
		{name: "while a hold is open", msg: wire.InMsg{Text: "/btw which branch?"}, want: "*btw:* which branch?", marks: []string{"💭", "✅"},
			before: hold},
		{name: "at a full reaction cap the closing mark still goes", msg: wire.InMsg{Text: "/btw which branch?"}, want: "*btw:* which branch?", marks: []string{"✅"},
			before: func(_ *testing.T, s *server, _, group string) {
				s.orders.PerHour = 0
				// The group heard about the cap already, so no notice stands before the answer.
				s.orders.Noticed = map[string]time.Time{group: time.Now()}
			}},

		{name: "the word alone", msg: wire.InMsg{Text: "/btw "}, want: `/btw: write the question after the word, like "/btw which branch is this on?"`},
		{name: "another harness", msg: wire.InMsg{Text: "/btw which branch?"}, want: "/btw: not yet for Codex",
			before: write("harness", "Codex\n")},
		{name: "no conversation yet", msg: wire.InMsg{Text: "/btw which branch?"}, want: "/btw: this session has no conversation yet.",
			marks: []string{"💭", ""}, before: remove("harness-id")},
		{name: "a conversation with no file", msg: wire.InMsg{Text: "/btw which branch?"}, want: "/btw: walkie cannot find this session's conversation.",
			marks: []string{"💭", ""}, before: write("harness-id", "gone-456\n")},
		{name: "no claude on the PATH", msg: wire.InMsg{Text: "/btw which branch?"}, want: "/btw: claude is not on this session's PATH.",
			marks: []string{"💭", ""}, before: remove("path")},
		{name: "claude fails", body: "echo 'no login' >&2; exit 1", msg: wire.InMsg{Text: "/btw which branch?"}, want: "/btw: could not answer: no login", marks: []string{"💭", ""}},
		{name: "no answer in time", body: "/bin/sleep 60", msg: wire.InMsg{Text: "/btw which branch?"}, want: "/btw: no answer in 2 minutes, so walkie stopped it.",
			marks: []string{"💭", ""}, before: func(_ *testing.T, s *server, _, _ string) { s.side.limit = 50 * time.Millisecond }},

		{name: "the plain word is an order", msg: wire.InMsg{Text: "btw which branch?"}},
		{name: "a longer word is an order", msg: wire.InMsg{Text: "/btwx which branch?"}},
		{name: "a swipe-reply is an order", msg: wire.InMsg{Text: "/btw which branch?", Quoted: "SENT1"}},
		{name: "a forward goes to the agent", msg: wire.InMsg{Text: "/btw which branch?", Forwarded: true}},
		{name: "a photo is an order", msg: wire.InMsg{Text: "/btw what is this?", Image: bytes}},
		{name: "a voice note is an order", msg: wire.InMsg{Text: "/btw what is this?", Voice: bytes}},
		{name: "a file is an order", msg: wire.InMsg{Text: "/btw what is this?", Attachment: &wire.Attachment{Kind: "document", Name: "a.txt"}}},
		{name: "a reaction goes to the agent", msg: wire.InMsg{Text: "/btw what is this?", Kind: "reaction", Target: "SENT1"}},

		{name: "a bare ? asks for the status", msg: wire.InMsg{Text: " ? "}, want: "*btw:* status", marks: []string{"💭", "✅"}},
		{name: "a bare ? while the session is paused", msg: wire.InMsg{Text: "?"}, want: "*btw:* status", marks: []string{"💭", "✅"}, before: write("stop", "")},
		{name: "a bare ? while a hold is open", msg: wire.InMsg{Text: "?"}, want: "*btw:* status", marks: []string{"💭", "✅"}, before: hold},
		{name: "a bare ? goes to an agent of another harness", msg: wire.InMsg{Text: "?"}, before: write("harness", "Codex\n")},
		{name: "a bare ? goes to an agent of an unknown harness", msg: wire.InMsg{Text: "?"}, before: remove("harness")},
		{name: "a ? as a swipe-reply goes to the agent", msg: wire.InMsg{Text: "?", Quoted: "SENT1"}},
		{name: "a forwarded ? goes to the agent", msg: wire.InMsg{Text: "?", Forwarded: true}},
		{name: "a ? under a photo goes to the agent", msg: wire.InMsg{Text: "?", Image: bytes}},
	} {
		t.Run(c.name, func(t *testing.T) {
			s, wa, dir, g := helpRig(t, "Claude Code")
			body := c.body
			if body == "" {
				body = echoQuestion
			}
			giveClaude(t, dir, 1, body)
			if c.before != nil {
				c.before(t, s, dir, g)
			}
			sent := len(wa.sentLines())
			m := c.msg
			m.Chat, m.ID = g, "Q"
			s.onMessage(m)
			sendQueued(t, s, g)
			noQuestionOpen(t, dir, 1)
			var queued []string
			for _, item := range readQueue(t, dir, 1) {
				queued = append(queued, item.ID)
			}
			if c.want == "" {
				if !slices.Equal(queued, []string{"Q"}) || len(wa.quotes) != 0 {
					t.Fatalf("the agent got %q and WhatsApp %q, want one order and no answer", queued, wa.sentLines()[sent:])
				}
				return
			}
			if slices.Contains(queued, "Q") {
				t.Fatal("the agent got the side question as an order")
			}
			if got := wa.sentLines()[sent:]; !slices.Equal(got, []string{"text " + g + " " + c.want}) {
				t.Fatalf("replies %q, want %q", got, c.want)
			}
			var marks []string
			for _, mark := range c.marks {
				marks = append(marks, g+" Q "+mark)
			}
			if got := quietReactions(t, wa, len(marks)); !slices.Equal(got, marks) {
				t.Fatalf("reactions %q, want %q", got, marks)
			}
			if len(marks) > 0 {
				self, _ := wa.Self()
				if want := (wire.QuoteRef{ID: "Q", Text: c.msg.Text, Sender: self}); !slices.Equal(wa.quotes, []wire.QuoteRef{want}) {
					t.Fatalf("quotes %+v, want %+v", wa.quotes, want)
				}
			}
		})
	}

	for text, asked := range map[string]string{"/btw which branch?": "which branch?", "?": "status"} {
		t.Run("in the Announcement a copy of the dispatcher answers "+text, func(t *testing.T) {
			s, wa, dir, ws := announcementGroupRig(t)
			s.background = func(f func()) { f() }
			giveClaude(t, dir, 2, echoQuestion)
			s.onMessage(wire.InMsg{Chat: ws.Announcement, ID: "Q", Text: text})
			sendQueued(t, s, ws.Announcement)
			if got := lastLine(wa); got != "text "+ws.Announcement+" *btw:* "+asked {
				t.Fatalf("reply %q", got)
			}
			if one, two := readQueue(t, dir, 1), readQueue(t, dir, 2); len(one)+len(two) != 0 {
				t.Fatalf("queued %+v and %+v", one, two)
			}
		})
	}

	t.Run("an Announcement with no dispatcher stays silent", func(t *testing.T) {
		s, wa, dir, ws := announcementGroupRig(t)
		s.background = func(f func()) { f() }
		giveClaude(t, dir, 2, echoQuestion)
		if _, err := workspaces.Update(dir, ws.ID, func(w *workspaces.Workspace) { w.DispatcherSession = 0 }); err != nil {
			t.Fatal(err)
		}
		s.onMessage(wire.InMsg{Chat: ws.Announcement, ID: "Q", Text: "/btw which branch?"})
		sendQueued(t, s, ws.Announcement)
		if len(wa.sentLines()) != 0 {
			t.Fatalf("answered %q", wa.sentLines())
		}
	})

	t.Run("a long answer is cut at the limit", func(t *testing.T) {
		s, wa, dir, g := helpRig(t, "Claude Code")
		giveClaude(t, dir, 1, `printf '{"result":"%05000d"}' 0`)
		s.onMessage(wire.InMsg{Chat: g, ID: "Q", Text: "/btw a long one"})
		sendQueued(t, s, g)
		text := strings.TrimPrefix(lastLine(wa), "text "+g+" ")
		if n := utf8.RuneCountInString(text); n != wire.MaxText || !strings.HasPrefix(text, "*btw:* 000") || !strings.HasSuffix(text, "0…") {
			t.Fatalf("%d characters that start with %.12q", n, text)
		}
	})

	t.Run("an answer that comes while WhatsApp is down waits for it", func(t *testing.T) {
		s, wa, dir, g := helpRig(t, "Claude Code")
		giveClaude(t, dir, 1, echoQuestion)
		setOffline := func(off bool) {
			wa.mu.Lock()
			defer wa.mu.Unlock()
			wa.offline = off
		}
		setOffline(true)
		s.onMessage(wire.InMsg{Chat: g, ID: "Q", Text: "/btw which branch?"})
		if did, _ := s.sendNext(time.Now()); did || len(wa.sentLines()) != 0 {
			t.Fatalf("sent with no link: %q", wa.sentLines())
		}
		// The answer is not there yet, so a ✅ now would be a lie.
		if got := quietReactions(t, wa, 1); !slices.Equal(got, []string{g + " Q 💭"}) {
			t.Fatalf("reactions while the answer waits %q", got)
		}
		setOffline(false)
		s.sendNext(time.Now())
		if got := lastLine(wa); got != "text "+g+" *btw:* which branch?" || len(wa.quotes) != 1 || wa.quotes[0].ID != "Q" {
			t.Fatalf("reply %q with quotes %+v", got, wa.quotes)
		}
		if got := quietReactions(t, wa, 2); !slices.Equal(got, []string{g + " Q 💭", g + " Q ✅"}) {
			t.Fatalf("reactions %q", got)
		}
	})

	for name, breakIt := range map[string]func(s *server, wa *fakeWA){
		"an answer WhatsApp keeps refusing": func(_ *server, wa *fakeWA) { wa.sendErr = errors.New("refused") },
		"an answer WhatsApp never confirms": func(s *server, wa *fakeWA) {
			wa.hang = true
			s.sendCtx = func() (context.Context, context.CancelFunc) {
				return context.WithTimeout(context.Background(), 20*time.Millisecond)
			}
		},
	} {
		t.Run(name+" leaves no mark", func(t *testing.T) {
			s, wa, dir, g := helpRig(t, "Claude Code")
			giveClaude(t, dir, 1, echoQuestion)
			s.onMessage(wire.InMsg{Chat: g, ID: "Q", Text: "/btw which branch?"})
			breakIt(s, wa)
			for range outboxTries {
				sendQueued(t, s, g)
			}
			if items, err := s.out.Items(g); err != nil || len(items) != 0 {
				t.Fatalf("still waiting: %+v, %v", items, err)
			}
			if got := quietReactions(t, wa, 2); !slices.Equal(got, []string{g + " Q 💭", g + " Q "}) {
				t.Fatalf("reactions %q", got)
			}
		})
	}

	t.Run("an answer the outbox cannot take leaves no mark", func(t *testing.T) {
		s, wa, dir, g := helpRig(t, "Claude Code")
		giveClaude(t, dir, 1, echoQuestion)
		fillOutbox(t, s, g)
		s.onMessage(wire.InMsg{Chat: g, ID: "Q", Text: "/btw which branch?"})
		if got := quietReactions(t, wa, 2); !slices.Equal(got, []string{g + " Q 💭", g + " Q "}) {
			t.Fatalf("reactions %q", got)
		}
		if _, err := os.Stat(filepath.Join(statedir.SessionDir(dir, 1), sideQuestionFile)); err != nil {
			t.Fatalf("the next daemon cannot tell the group: %v", err)
		}
	})

	t.Run("an answer that waits over a restart keeps its quote and its mark", func(t *testing.T) {
		s, wa, dir, g := helpRig(t, "Claude Code")
		giveClaude(t, dir, 1, echoQuestion)
		s.onMessage(wire.InMsg{Chat: g, ID: "Q", Text: "/btw which branch?"})
		again := newServer(dir, s.phone, wa, delivery.NewLimiter(60, 10, 60))
		again.tellLostSideQuestions()
		sendQueued(t, again, g)
		if got := wa.sentLines(); !slices.Equal(got, []string{"text " + g + " *btw:* which branch?"}) || len(wa.quotes) != 1 || wa.quotes[0].ID != "Q" {
			t.Fatalf("replies %q with quotes %+v", got, wa.quotes)
		}
		if got := quietReactions(t, wa, 2); !slices.Equal(got, []string{g + " Q 💭", g + " Q ✅"}) {
			t.Fatalf("reactions %q", got)
		}
	})

	t.Run("a question while one runs is refused", func(t *testing.T) {
		s, wa, dir, g := helpRig(t, "Claude Code")
		done := make(chan struct{}, 2)
		s.background = func(f func()) { go func() { f(); done <- struct{}{} }() }
		bin := giveClaude(t, dir, 1, `while [ ! -e "${0%/*}/go" ]; do /bin/sleep 0.01; done
`+echoQuestion)
		s.onMessage(wire.InMsg{Chat: g, ID: "Q1", Text: "/btw first"})
		s.onMessage(wire.InMsg{Chat: g, ID: "Q2", Text: "/btw second"})
		s.onMessage(wire.InMsg{Chat: g, ID: "S2", Text: "?"})
		sendQueued(t, s, g)
		refused := "text " + g + " /btw: still answering the last one; send this again after it."
		if got := wa.sentLines(); !slices.Equal(got, []string{refused, refused}) {
			t.Fatalf("while the first runs: %q", got)
		}
		if err := os.WriteFile(filepath.Join(bin, "go"), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		<-done
		sendQueued(t, s, g)
		if got := lastLine(wa); got != "text "+g+" *btw:* first" {
			t.Fatalf("the first got %q", got)
		}
		s.onMessage(wire.InMsg{Chat: g, ID: "Q3", Text: "/btw third"})
		<-done
		sendQueued(t, s, g)
		if got := lastLine(wa); got != "text "+g+" *btw:* third" {
			t.Fatalf("after the first ended: %q", got)
		}
	})
}

// A daemon that stops ends its running copy, or claude would work on for nobody. The question
// stays on record, so the next daemon can say that no answer came.
func TestSideQuestionWhenTheDaemonStops(t *testing.T) {
	s, wa, dir, g := helpRig(t, "Claude Code")
	s.background = func(f func()) { go f() }
	bin := giveClaude(t, dir, 1, `echo "$$" > "${0%/*}/pid.new"; /bin/mv "${0%/*}/pid.new" "${0%/*}/pid"
exec /bin/sleep 60`)
	s.onMessage(wire.InMsg{Chat: g, ID: "Q", Text: "/btw which branch?"})
	var pid int
	waitFor(t, "the copy to start", func() bool {
		data, err := os.ReadFile(filepath.Join(bin, "pid"))
		pid, _ = strconv.Atoi(strings.TrimSpace(string(data)))
		return err == nil
	})
	s.closeIntake()
	// The daemon's exit waits for posts, so the copy must be gone once they are done.
	s.posts.Wait()
	if err := syscall.Kill(pid, 0); err == nil {
		t.Fatalf("the copy, process %d, outlived the daemon", pid)
	}
	if items, err := s.out.Items(g); err != nil || len(items) != 0 || len(wa.sentLines()) != 0 {
		t.Fatalf("an answer while stopping: sent %q, waiting %+v, %v", wa.sentLines(), items, err)
	}
	if _, err := os.Stat(filepath.Join(statedir.SessionDir(dir, 1), sideQuestionFile)); err != nil {
		t.Fatalf("the next daemon cannot know of the question: %v", err)
	}
}

// A daemon that stops while a copy works cannot send its answer. The next one must say so, or the
// question would wait under its 💭 for good.
func TestSideQuestionLostInARestart(t *testing.T) {
	s, wa, dir, g := helpRig(t, "Claude Code")
	if err := statedir.WriteFile(filepath.Join(statedir.SessionDir(dir, 1), sideQuestionFile), g+"\nQ\n"); err != nil {
		t.Fatal(err)
	}
	// A file cut short names no message, so nobody can be told and it only goes away.
	liveSession(t, dir, 2, "")
	if err := statedir.WriteFile(filepath.Join(statedir.SessionDir(dir, 2), sideQuestionFile), g+"\n"); err != nil {
		t.Fatal(err)
	}
	s.tellLostSideQuestions()
	noQuestionOpen(t, dir, 1)
	noQuestionOpen(t, dir, 2)
	if queued := sendQueued(t, s, g); len(queued) != 1 {
		t.Fatalf("waiting: %+v", queued)
	}
	if got := wa.sentLines(); !slices.Equal(got, []string{"text " + g + " /btw: walkie restarted before the answer came; send the question again."}) {
		t.Fatalf("told %q", got)
	}
	if len(wa.quotes) != 0 {
		t.Fatalf("quoted a message whose text is not on record: %+v", wa.quotes)
	}
	if got := quietReactions(t, wa, 1); !slices.Equal(got, []string{g + " Q "}) {
		t.Fatalf("reactions %q", got)
	}
}

// With a full outbox the group cannot be told now, so the question stays on record for the next
// daemon.
func TestSideQuestionLostWithAFullOutbox(t *testing.T) {
	s, _, dir, g := helpRig(t, "Claude Code")
	record := filepath.Join(statedir.SessionDir(dir, 1), sideQuestionFile)
	if err := statedir.WriteFile(record, g+"\nQ\n"); err != nil {
		t.Fatal(err)
	}
	fillOutbox(t, s, g)
	s.tellLostSideQuestions()
	if _, err := os.Stat(record); err != nil {
		t.Fatalf("the question is forgotten: %v", err)
	}
}
