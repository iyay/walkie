package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"walkie/internal/delivery"
	"walkie/internal/launcher"
	"walkie/internal/outbound"
	"walkie/internal/statedir"
	"walkie/internal/wire"
)

// shellNow is the clock of these tests, so an age is exact.
var shellNow = time.Unix(1_800_000_000, 0)

// fakeShell stands in for bash and keeps what it was asked to run.
type fakeShell struct {
	mu     sync.Mutex
	ran    []launcher.ShellCommand
	limits []time.Duration
	result launcher.ShellResult
	err    error
	// hold makes each command run until it is cut or the test sends on it.
	hold chan struct{}
}

func (f *fakeShell) run(ctx context.Context, c launcher.ShellCommand) (launcher.ShellResult, error) {
	f.mu.Lock()
	f.ran = append(f.ran, c)
	end, _ := ctx.Deadline()
	f.limits = append(f.limits, time.Until(end).Round(time.Minute))
	got, err, hold := f.result, f.err, f.hold
	f.mu.Unlock()
	if hold != nil {
		select {
		case <-hold:
		case <-ctx.Done():
			got.Cut = context.Cause(ctx)
		}
	}
	return got, err
}

func (f *fakeShell) texts() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var all []string
	for _, c := range f.ran {
		all = append(all, c.Text)
	}
	return all
}

// shellRig is session 1 with commands allowed. Work in the background is done before onMessage
// returns, unless a test lets it run on.
func shellRig(t *testing.T) (*server, *fakeWA, *fakeShell, string, string) {
	t.Helper()
	s, wa, dir, g := helpRig(t, "Claude Code")
	f := &fakeShell{result: launcher.ShellResult{Output: []byte("ok\n"), Took: time.Second}}
	s.shell.run, s.shell.now = f.run, func() time.Time { return shellNow }
	allowShell(t, dir)
	for name, v := range map[string]string{"start-dir": "/Users/x/proj", "path": "/opt/bin:/bin"} {
		if err := statedir.WriteFile(filepath.Join(statedir.SessionDir(dir, 1), name), v+"\n"); err != nil {
			t.Fatal(err)
		}
	}
	return s, wa, f, dir, g
}

func allowShell(t *testing.T, dir string) {
	t.Helper()
	if err := statedir.WriteFile(filepath.Join(dir, "shell-on"), ""); err != nil {
		t.Fatal(err)
	}
}

const okReply = "*!* exit 0 · 1.0 s\n> ```ok```"

const inTerminal = "!: run this in a terminal. It can stop the daemon that runs your command."

func TestShellCommand(t *testing.T) {
	write := func(name, text string) func(*testing.T, *server, *fakeShell, string, string) {
		return func(t *testing.T, _ *server, _ *fakeShell, dir, _ string) {
			if err := statedir.WriteFile(filepath.Join(statedir.SessionDir(dir, 1), name), text); err != nil {
				t.Fatal(err)
			}
		}
	}
	ended := []string{"💭", "✅"}
	for _, c := range []struct {
		name   string
		msg    wire.InMsg
		before func(t *testing.T, s *server, f *fakeShell, dir, group string)
		ran    string // what bash got; empty means that nothing may run
		want   string // the whole reply; empty means that there is none
		marks  []string
		queued bool // the message goes on to the agent
	}{
		{name: "in a session group", msg: wire.InMsg{Text: "!git status"}, ran: "git status", want: okReply, marks: ended},
		{name: "while the session is paused", msg: wire.InMsg{Text: "!git status"}, before: write("stop", ""), ran: "git status", want: okReply, marks: ended},
		{name: "while a hold is open", msg: wire.InMsg{Text: "!git status"}, ran: "git status", want: okReply, marks: ended,
			before: func(_ *testing.T, s *server, _ *fakeShell, _, group string) {
				s.onMessage(wire.InMsg{Chat: group, ID: "H", Text: "/hold"})
			}},
		{name: "for Codex", msg: wire.InMsg{Text: "!git status"}, before: write("harness", "Codex\n"), ran: "git status", want: okReply, marks: ended},
		{name: "for OMP", msg: wire.InMsg{Text: "!git status"}, before: write("harness", "OMP\n"), ran: "git status", want: okReply, marks: ended},
		{name: "for pi", msg: wire.InMsg{Text: "!git status"}, before: write("harness", "pi\n"), ran: "git status", want: okReply, marks: ended},
		{name: "for OpenCode", msg: wire.InMsg{Text: "!git status"}, before: write("harness", "OpenCode\n"), ran: "git status", want: okReply, marks: ended},
		{name: "120 seconds late", msg: wire.InMsg{Text: "!git status", Time: shellNow.Unix() - 120}, ran: "git status", want: okReply, marks: ended},
		{name: "changed by the phone", msg: wire.InMsg{Text: "!echo “a”"}, ran: `echo "a"`, want: "*!* exit 0 · 1.0 s\nran: echo \"a\"\n> ```ok```", marks: ended},
		{name: "bash cannot start", msg: wire.InMsg{Text: "!git status"}, ran: "git status", want: "!: could not run it: no such shell", marks: []string{"💭", ""},
			before: func(_ *testing.T, _ *server, f *fakeShell, _, _ string) { f.err = errors.New("no such shell") }},

		{name: "with the switch off", msg: wire.InMsg{Text: "!git status"}, want: "!: off on this Mac. Turn it on in a terminal: walkie shell on",
			before: func(t *testing.T, _ *server, _ *fakeShell, dir, _ string) {
				if err := os.Remove(filepath.Join(dir, "shell-on")); err != nil {
					t.Fatal(err)
				}
			}},
		{name: "scheduled", msg: wire.InMsg{Text: "!git status", Written: shellNow.Unix() - 3600}, want: "!: a scheduled message cannot run a command."},
		{name: "121 seconds late", msg: wire.InMsg{Text: "!git status", Time: shellNow.Unix() - 121}, want: "!: this came 2 minutes late, so it did not run. Send it again."},
		{name: "a walkie command that can stop the daemon", msg: wire.InMsg{Text: "!walkie update"}, want: inTerminal},
		{name: "a walkie command that switches the daemon off", msg: wire.InMsg{Text: "!walkie daemon off"}, want: inTerminal},
		{name: "a walkie install", msg: wire.InMsg{Text: "!walkie install"}, want: inTerminal},
		{name: "a walkie command that logs out", msg: wire.InMsg{Text: "!walkie login off"}, want: inTerminal},
		{name: "a walkie daemon with no word", msg: wire.InMsg{Text: "!walkie daemon"}, want: inTerminal},
		{name: "a walkie command by its path", msg: wire.InMsg{Text: "!/Users/x/.local/bin/walkie update"}, want: inTerminal},
		{name: "walkie alone", msg: wire.InMsg{Text: "!walkie"}, ran: "walkie", want: okReply, marks: ended},
		{name: "another program that installs", msg: wire.InMsg{Text: "!npm install jq"}, ran: "npm install jq", want: okReply, marks: ended},
		{name: "a walkie command that reads the daemon", msg: wire.InMsg{Text: "!walkie daemon status"}, ran: "walkie daemon status", want: okReply, marks: ended},
		{name: "a walkie command that lists", msg: wire.InMsg{Text: "!walkie ls"}, ran: "walkie ls", want: okReply, marks: ended},
		{name: "an id that cannot be kept", msg: wire.InMsg{Text: "!git status"}, want: "!: walkie cannot save that this command was taken, so it did not run.",
			before: func(t *testing.T, _ *server, _ *fakeShell, dir, _ string) {
				if err := os.Mkdir(filepath.Join(statedir.SessionDir(dir, 1), shellSeenFile), 0o700); err != nil {
					t.Fatal(err)
				}
			}},
		{name: "from another member", msg: wire.InMsg{Text: "!git status", Other: true}},
		{name: "a forward goes to the agent", msg: wire.InMsg{Text: "!git status", Forwarded: true}, queued: true},
		{name: "a shout goes to the agent", msg: wire.InMsg{Text: "!!! stop that"}, queued: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			s, wa, f, dir, g := shellRig(t)
			if c.before != nil {
				c.before(t, s, f, dir, g)
			}
			sent := len(wa.sentLines())
			m := c.msg
			m.Chat, m.ID = g, "Q"
			if m.Time == 0 {
				m.Time = shellNow.Unix()
			}
			s.onMessage(m)
			sendQueued(t, s, g)
			var ran, want []string
			if ran = f.texts(); c.ran != "" {
				want = []string{c.ran}
			}
			if !slices.Equal(ran, want) {
				t.Fatalf("ran %q, want %q", ran, want)
			}
			want = nil
			if c.want != "" {
				want = []string{"text " + g + " " + c.want}
			}
			if got := wa.sentLines()[sent:]; !slices.Equal(got, want) {
				t.Fatalf("replies %q, want %q", got, want)
			}
			if got := len(readQueue(t, dir, 1)) == 1; got != c.queued {
				t.Fatalf("the agent got it: %v, want %v", got, c.queued)
			}
			want = nil
			for _, mark := range c.marks {
				want = append(want, g+" Q "+mark)
			}
			if got := quietReactions(t, wa, len(want)); !c.queued && !slices.Equal(got, want) {
				t.Fatalf("reactions %q, want %q", got, want)
			}
			if c.ran == "" {
				return
			}
			self, _ := wa.Self()
			if quote := (wire.QuoteRef{ID: "Q", Text: m.Text, Sender: self}); !slices.Equal(wa.quotes, []wire.QuoteRef{quote}) {
				t.Fatalf("quotes %+v, want %+v", wa.quotes, quote)
			}
			if got := f.ran[0]; got.Dir != "/Users/x/proj" || got.Path != "/opt/bin:/bin" || f.limits[0] != 10*time.Minute {
				t.Fatalf("ran in %q with PATH %q for at most %v", got.Dir, got.Path, f.limits[0])
			}
			// Once the reply is there, neither the command nor its output stays on disk.
			noFileHolds(t, dir, c.ran)
			noFileHolds(t, dir, "ok\\n")
		})
	}
}

// Where the command runs when the rig above does not fit.
func TestShellCommandPlaces(t *testing.T) {
	t.Run("in the Announcement it runs in the folder of the dispatcher", func(t *testing.T) {
		s, wa, dir, ws := announcementGroupRig(t)
		s.background = func(f func()) { f() }
		f := &fakeShell{result: launcher.ShellResult{Output: []byte("ok\n"), Took: time.Second}}
		s.shell.run, s.shell.now = f.run, func() time.Time { return shellNow }
		allowShell(t, dir)
		if err := statedir.WriteFile(filepath.Join(statedir.SessionDir(dir, 2), "start-dir"), "/Users/x/lead\n"); err != nil {
			t.Fatal(err)
		}
		s.onMessage(wire.InMsg{Chat: ws.Announcement, ID: "Q", Text: "!ls", Time: shellNow.Unix()})
		sendQueued(t, s, ws.Announcement)
		if got := lastLine(wa); len(f.ran) != 1 || f.ran[0].Dir != "/Users/x/lead" || got != "text "+ws.Announcement+" "+okReply {
			t.Fatalf("ran %+v and said %q", f.ran, got)
		}
		if one, two := readQueue(t, dir, 1), readQueue(t, dir, 2); len(one)+len(two) != 0 {
			t.Fatalf("queued %+v and %+v", one, two)
		}
	})

	t.Run("a session whose folder is gone", func(t *testing.T) {
		s, wa, _, _, g := shellRig(t)
		s.shell.run = launcher.RunShell
		s.onMessage(wire.InMsg{Chat: g, ID: "Q", Text: "!ls", Time: shellNow.Unix()})
		sendQueued(t, s, g)
		if got := lastLine(wa); got != "text "+g+` !: could not run it: walkie cannot find this session's folder "/Users/x/proj"` {
			t.Fatalf("said %q", got)
		}
	})
}

// WhatsApp can deliver a message twice, and a command that ran twice can do harm twice.
func TestShellCommandRunsOnce(t *testing.T) {
	send := func(s *server, group, id, text string) {
		s.onMessage(wire.InMsg{Chat: group, ID: id, Text: text, Time: shellNow.Unix()})
	}
	t.Run("the same message again", func(t *testing.T) {
		s, wa, f, dir, g := shellRig(t)
		send(s, g, "Q", "!ls")
		send(s, g, "Q", "!ls")
		// The next daemon only has what is on disk.
		again := newServer(dir, s.phone, wa, delivery.NewLimiter(60, 10, 60))
		again.background = func(f func()) { f() }
		again.shell.run, again.shell.now = f.run, s.shell.now
		send(again, g, "Q", "!ls")
		// Over two minutes later it is no news to the user either.
		again.shell.now = func() time.Time { return shellNow.Add(time.Hour) }
		send(again, g, "Q", "!ls")
		sendQueued(t, again, g)
		if ran, said := f.texts(), wa.sentLines(); len(ran) != 1 || len(said) != 1 {
			t.Fatalf("ran %q and said %q, want both once", ran, said)
		}
	})
	t.Run("a refused message again", func(t *testing.T) {
		s, _, f, dir, g := shellRig(t)
		if err := os.Remove(filepath.Join(dir, "shell-on")); err != nil {
			t.Fatal(err)
		}
		send(s, g, "Q", "!ls")
		allowShell(t, dir)
		send(s, g, "Q", "!ls")
		if ran := f.texts(); len(ran) != 0 {
			t.Fatalf("ran %q after the user read that it did not", ran)
		}
	})
	t.Run("the last 50 are kept", func(t *testing.T) {
		s, _, f, dir, g := shellRig(t)
		for i := range 60 {
			send(s, g, fmt.Sprintf("Q%02d", i), "!ls")
		}
		send(s, g, "Q10", "!ls")
		if ran := f.texts(); len(ran) != 60 {
			t.Fatalf("%d runs, want 60", len(ran))
		}
		seen := strings.Fields(statedir.SessionFile(statedir.SessionDir(dir, 1), shellSeenFile))
		if len(seen) != 50 || seen[0] != "Q10" || seen[49] != "Q59" {
			t.Fatalf("%d ids kept: %q", len(seen), seen)
		}
	})
}

// runningRig is shellRig with "!sleep 60" running, sent at shellNow. wait returns once it and every
// other work in the background is done.
func runningRig(t *testing.T) (s *server, wa *fakeWA, f *fakeShell, dir, g string, wait func()) {
	t.Helper()
	s, wa, f, dir, g = shellRig(t)
	f.hold = make(chan struct{})
	var work sync.WaitGroup
	s.background = func(f func()) { work.Go(f) }
	// A command a test left running would hold the test's end.
	t.Cleanup(func() { s.shell.stop(1, shellNow.Unix()); work.Wait() })
	s.onMessage(wire.InMsg{Chat: g, ID: "Q", Text: "!sleep 60\nls", Time: shellNow.Unix()})
	waitFor(t, "command", func() bool { return len(f.texts()) == 1 })
	return s, wa, f, dir, g, work.Wait
}

func TestShellStop(t *testing.T) {
	const nothing = "!: nothing is running."
	stopped := "*!* stopped after 1.0 s\n> ```ok```"
	for _, c := range []struct {
		name    string
		msg     wire.InMsg
		off     bool
		stopped bool
	}{
		{name: "in any case", msg: wire.InMsg{Text: "!STOP", Time: shellNow.Unix() + 1}, stopped: true},
		{name: "in the same second", msg: wire.InMsg{Text: "!stop", Time: shellNow.Unix()}, stopped: true},
		{name: "with the switch off", msg: wire.InMsg{Text: "!stop", Time: shellNow.Unix() + 1}, off: true, stopped: true},
		{name: "one written before the command", msg: wire.InMsg{Text: "!stop", Time: shellNow.Unix() - 1}},
	} {
		t.Run(c.name, func(t *testing.T) {
			s, wa, _, dir, g, wait := runningRig(t)
			if c.off {
				if err := os.Remove(filepath.Join(dir, "shell-on")); err != nil {
					t.Fatal(err)
				}
			}
			// Later than two minutes after both, so the stop is a late one too.
			s.shell.now = func() time.Time { return shellNow.Add(time.Hour) }
			m := c.msg
			m.Chat, m.ID = g, "S"
			s.onMessage(m)
			want := nothing
			if c.stopped {
				want = stopped
				wait()
			}
			sendQueued(t, s, g)
			if got := wa.sentLines(); !slices.Equal(got, []string{"text " + g + " " + want}) {
				t.Fatalf("said %q, want %q", got, want)
			}
			if got := readQueue(t, dir, 1); len(got) != 0 {
				t.Fatalf("the agent got %+v", got)
			}
		})
	}
	t.Run("with nothing running", func(t *testing.T) {
		s, wa, f, _, g := shellRig(t)
		s.onMessage(wire.InMsg{Chat: g, ID: "S", Text: "!stop", Time: shellNow.Unix()})
		sendQueued(t, s, g)
		if got := lastLine(wa); got != "text "+g+" "+nothing || len(f.texts()) != 0 {
			t.Fatalf("said %q and ran %q", got, f.texts())
		}
	})
	t.Run("a second command waits for nobody", func(t *testing.T) {
		s, wa, f, dir, g, wait := runningRig(t)
		s.onMessage(wire.InMsg{Chat: g, ID: "Q2", Text: "!ls", Time: shellNow.Unix()})
		waitFor(t, "refusal", func() bool { return s.out.Count(g) == 1 })
		sendQueued(t, s, g)
		if got := lastLine(wa); got != "text "+g+` !: still running "sleep 60". Send !stop to end it.` {
			t.Fatalf("said %q", got)
		}
		f.hold <- struct{}{}
		wait()
		s.onMessage(wire.InMsg{Chat: g, ID: "Q3", Text: "!pwd", Time: shellNow.Unix()})
		waitFor(t, "next command", func() bool { return len(f.texts()) == 2 })
		f.hold <- struct{}{}
		wait()
		if got := f.texts(); got[1] != "pwd" || len(readQueue(t, dir, 1)) != 0 {
			t.Fatalf("ran %q", got)
		}
	})
}

func TestShellPush(t *testing.T) {
	for _, c := range []struct {
		name  string
		took  time.Duration
		exit  int
		quiet bool
		want  string
	}{
		{name: "after 29 seconds", took: 29 * time.Second},
		{name: "after 31 seconds", took: 31 * time.Second, exit: 7, want: "! exit 7 · 31 s"},
		{name: "after 31 seconds with notifications off", took: 31 * time.Second, quiet: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			s, _, f, dir, g := shellRig(t)
			n := pushTo(t, dir)
			f.result.Took, f.result.Exit = c.took, c.exit
			if c.quiet {
				if err := statedir.WriteFile(filepath.Join(statedir.SessionDir(dir, 1), outbound.NotifyOffFile), ""); err != nil {
					t.Fatal(err)
				}
			}
			s.onMessage(wire.InMsg{Chat: g, ID: "Q", Text: "!make test", Time: shellNow.Unix()})
			if got := n.got(); len(got) != 0 {
				t.Fatalf("pushed %+v before the reply was there", got)
			}
			s.sendNext(time.Now())
			s.posts.Wait()
			var got []string
			for _, p := range n.got() {
				got = append(got, p.body)
			}
			var want []string
			if c.want != "" {
				want = []string{c.want}
			}
			if !slices.Equal(got, want) {
				t.Fatalf("pushes %q, want %q", got, want)
			}
		})
	}
	// The user would wait for a result that no longer comes.
	t.Run("when the outbox does not take it", func(t *testing.T) {
		s, wa, _, dir, g := shellRig(t)
		n := pushTo(t, dir)
		for _, id := range []string{"A", "B"} {
			if _, err := s.out.Add(delivery.OutboxItem{ID: id, Kind: delivery.OutboxText, Req: wire.Request{Cmd: "send", To: g, Text: "an answer"}, Queued: shellNow}); err != nil {
				t.Fatal(err)
			}
		}
		// A folder in the place of this file makes the outbox refuse the result.
		sent := filepath.Join(statedir.SessionDir(dir, 1), "sent-ids")
		if err := errors.Join(os.Remove(sent), os.Mkdir(sent, 0o700)); err != nil {
			t.Fatal(err)
		}
		s.onMessage(wire.InMsg{Chat: g, ID: "Q", Text: "!make test", Time: shellNow.Unix()})
		if got := quietReactions(t, wa, 2); !slices.Equal(got, []string{g + " Q 💭", g + " Q "}) {
			t.Fatalf("reactions %q", got)
		}
		if got := n.got(); len(got) != 1 || got[0].body != "The result of a command could not be sent: the outbox did not take it" {
			t.Fatalf("pushes %+v", got)
		}
		if c := s.out.Count(g); c != 2 {
			t.Fatalf("%d of the 2 answers still wait", c)
		}
	})
}
