package app

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"walkie/internal/clienv"
	"walkie/internal/lifecycle"
	"walkie/internal/queue"
	"walkie/internal/wire"

	"walkie/internal/statedir"
	"walkie/internal/terminals"
)

// TestWakeSpotting checks which messages in a session's group wake it. Only a bare resume in
// a paused or idle session does; it is kept in the inbox and never reaches the agent's queue.
func TestWakeSpotting(t *testing.T) {
	photo := func(context.Context) ([]byte, error) { return []byte("jpg"), nil }
	cases := []struct {
		name string
		mark string // "stop", "idle" or "" for a watched session
		msg  wire.InMsg
		wake bool
	}{
		{"bare word, paused", "stop", wire.InMsg{Text: "resume"}, true},
		{"capitals, paused", "stop", wire.InMsg{Text: "RESUME"}, true},
		{"outer spaces, idle", "idle", wire.InMsg{Text: " resume \n"}, true},
		{"more words", "stop", wire.InMsg{Text: "resume dong"}, false},
		{"slash form", "stop", wire.InMsg{Text: "/Resume"}, true},
		{"slash and more words", "stop", wire.InMsg{Text: "/resume dong"}, false},
		{"two slashes", "stop", wire.InMsg{Text: "//resume"}, false},
		{"two lines", "stop", wire.InMsg{Text: "resume\nresume"}, false},
		{"zero-width space", "stop", wire.InMsg{Text: "\u200bresume"}, false},
		{"empty text", "stop", wire.InMsg{Text: ""}, false},
		{"forwarded", "stop", wire.InMsg{Text: "resume", Forwarded: true}, false},
		{"photo caption", "stop", wire.InMsg{Text: "resume", Image: photo}, false},
		{"watched session", "", wire.InMsg{Text: "resume"}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, _, dir := newTestServer(t)
			g := makeGroup(t, s, "#1 • work")
			liveSession(t, dir, 1, g)
			if tc.mark != "" {
				os.WriteFile(filepath.Join(dir, "sessions", "1", tc.mark), nil, 0o600)
			}
			var woke []int
			s.wake = func(n int) { woke = append(woke, n) }
			m := tc.msg
			m.Chat, m.ID = g, "IN1"
			s.onMessage(m)

			queued := readQueue(t, dir, 1)
			inbox, _ := os.ReadFile(filepath.Join(dir, "inbox.jsonl"))
			if tc.wake {
				if len(woke) != 1 || woke[0] != 1 {
					t.Fatalf("woke %v, want session 1 once", woke)
				}
				if len(queued) != 0 {
					t.Fatalf("a wake reached the agent's queue: %+v", queued)
				}
				if !strings.Contains(string(inbox), `"id":"IN1"`) {
					t.Fatalf("a wake is missing from the inbox: %q", inbox)
				}
				return
			}
			if len(woke) != 0 {
				t.Fatalf("%q woke session %v", tc.msg.Text, woke)
			}
			// Everything else is routed as before: text goes to the queue, an empty one nowhere.
			if want := strings.TrimSpace(tc.msg.Text) != ""; want != (len(queued) == 1) {
				t.Fatalf("queued %+v", queued)
			}
		})
	}
}

// TestWakeSpottingSkipsReactions keeps an emoji from ever waking a session.
func TestWakeSpottingSkipsReactions(t *testing.T) {
	s, _, dir := newTestServer(t)
	g := makeGroup(t, s, "#1 • work")
	liveSession(t, dir, 1, g)
	os.WriteFile(filepath.Join(dir, "sessions", "1", "stop"), nil, 0o600)
	woke := 0
	s.wake = func(int) { woke++ }
	s.onReaction(wire.InMsg{Chat: g, ID: "R1", Text: "resume", Target: "SENT1"})
	if woke != 0 {
		t.Fatal("a reaction woke the session")
	}
	if q := readQueue(t, dir, 1); len(q) != 1 || q[0].Kind != "REACTION" {
		t.Fatalf("the reaction was not queued as before: %+v", q)
	}
}

// wakeFixture is a paused session with a group, run by a given harness, whose resume child is
// a shell script the test picks. It records the command the daemon built.
type wakeFixture struct {
	s     *server
	wa    *fakeWA
	dir   string
	d     string
	group string
	bin   string // a folder on the recorded PATH that holds the harness program
	path  string // the recorded PATH: bin, then the system folders the scripts need
	cmds  []*exec.Cmd
}

func newWakeFixture(t *testing.T, harness, id, script string) *wakeFixture {
	t.Helper()
	s, wa, dir := newTestServer(t)
	f := &wakeFixture{s: s, wa: wa, dir: dir, d: filepath.Join(dir, "sessions", "1")}
	f.group = makeGroup(t, s, "#1 • work")
	liveSession(t, dir, 1, f.group)
	os.WriteFile(filepath.Join(f.d, "stop"), nil, 0o600)
	if harness != "" {
		os.WriteFile(filepath.Join(f.d, "harness"), []byte(harness+"\n"), 0o600)
	}
	if id != "" {
		os.WriteFile(filepath.Join(f.d, "harness-id"), []byte(id+"\n"), 0o600)
	}
	f.bin = t.TempDir()
	for _, prog := range []string{"codex", "opencode"} {
		os.WriteFile(filepath.Join(f.bin, prog), []byte("#!/bin/sh\n"), 0o700)
	}
	f.path = f.bin + ":/bin:/usr/bin"
	os.WriteFile(filepath.Join(f.d, "path"), []byte(f.path+"\n"), 0o600)
	s.wakeCmd = func(name string, args ...string) *exec.Cmd {
		// The script gets the daemon's arguments after its own, so a test can read them.
		cmd := exec.Command("/bin/sh", append([]string{"-c", script, name}, args...)...)
		cmd.Dir = f.d
		f.cmds = append(f.cmds, cmd)
		return cmd
	}
	return f
}

// wakeAndWait runs one wake to its end and returns the text it sent to the group.
func (f *wakeFixture) wakeAndWait(t *testing.T) []string {
	t.Helper()
	f.s.startWake(1)
	f.s.wakes.Wait()
	var out []string
	for _, line := range f.wa.sent {
		if strings.HasPrefix(line, "text "+f.group+" ") {
			out = append(out, strings.TrimPrefix(line, "text "+f.group+" "))
		}
	}
	return out
}

func codexBound(t *testing.T, f *wakeFixture, thread string) string {
	t.Helper()
	home := t.TempDir()
	os.WriteFile(filepath.Join(f.d, "codex-home"), []byte(home+"\n"), 0o600)
	os.MkdirAll(filepath.Join(home, "thread-writer-locks"), 0o700)
	return filepath.Join(home, "thread-writer-locks", thread+".lock")
}

// holdLock takes an exclusive lock on path, the way a live Codex or watcher holds its lock.
func holdLock(t *testing.T, path string) {
	t.Helper()
	l, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Flock(int(l.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
}

const thread = "01a17245-d34e-7cd3-88cc-cf991372d2f7"

// TestWakeRunner checks every branch a wake can take. No branch says a session is watched
// unless a watcher holds it, and none leaves a session with no watcher and no pause.
func TestWakeRunner(t *testing.T) {
	oldTimeout, oldGrace, oldLock := lifecycle.WakeTimeout, lifecycle.WakeGrace, clienv.ResumeLockWait
	lifecycle.WakeTimeout, lifecycle.WakeGrace, clienv.ResumeLockWait = 300*time.Millisecond, 300*time.Millisecond, 50*time.Millisecond
	t.Cleanup(func() {
		lifecycle.WakeTimeout, lifecycle.WakeGrace, clienv.ResumeLockWait = oldTimeout, oldGrace, oldLock
	})

	cases := []struct {
		name    string
		harness string
		id      string
		script  string
		setup   func(t *testing.T, f *wakeFixture)
		reply   string // the text after the marker
		spawned bool
		paused  bool // a stop file is there after the wake
	}{
		{name: "Claude Code", harness: "Claude Code", id: "abc", reply: "Session #1 (Claude Code) cannot be reached from WhatsApp. Type /walkie resume 1 in its own terminal.", paused: true},
		{name: "omp", harness: "OMP", id: "abc", reply: "Session #1 (OMP) cannot be reached from WhatsApp. Type /skill:walkie resume 1 in its own terminal.", paused: true},
		{name: "pi", harness: "pi", id: "abc", reply: "Session #1 (pi) cannot be reached from WhatsApp. Type /skill:walkie resume 1 in its own terminal.", paused: true},
		{name: "no harness file", reply: "Session #1 has no harness walkie can wake. Type walkie resume 1 in its own terminal.", paused: true},
		{name: "Agent", harness: "Agent", reply: "Session #1 has no harness walkie can wake. Type walkie resume 1 in its own terminal.", paused: true},
		{name: "Codex with no binding", harness: "Codex", id: thread, reply: "Could not wake session #1: no Codex home on record", paused: true},
		{name: "Codex lock error", harness: "Codex", id: thread, paused: true,
			setup: func(t *testing.T, f *wakeFixture) { os.Mkdir(codexBound(t, f, thread), 0o700) },
			reply: "Could not wake session #1: the thread lock "},
		{name: "Codex stopped thread", harness: "Codex", id: thread, paused: true,
			setup: func(t *testing.T, f *wakeFixture) { codexBound(t, f, thread) },
			reply: "The Codex thread of session #1 has stopped."},
		{name: "program missing from PATH", harness: "OpenCode", id: "ses_abc", paused: true,
			setup: func(t *testing.T, f *wakeFixture) { os.Remove(filepath.Join(f.bin, "opencode")) },
			reply: "Could not wake session #1: opencode not found on the session's PATH"},
		{name: "Codex live thread wakes", harness: "Codex", id: thread, script: "rm stop; exit 0", spawned: true,
			setup: func(t *testing.T, f *wakeFixture) { holdLock(t, codexBound(t, f, thread)) },
			reply: "Session #1 is watched again."},
		{name: "OpenCode wakes", harness: "OpenCode", id: "ses_abc", script: "rm stop; exit 0", spawned: true,
			reply: "Session #1 is watched again."},
		{name: "failing child", harness: "OpenCode", id: "ses_abc", script: "echo; echo 'session #1 is still alive' >&2; echo later; exit 1", spawned: true, paused: true,
			reply: "Could not wake session #1: session #1 is still alive"},
		{name: "timeout with no watcher and no mark", harness: "OpenCode", id: "ses_abc", script: "rm stop; trap '' TERM; exec sleep 5", spawned: true, paused: true,
			reply: "Could not wake session #1: timed out"},
		{name: "timeout with the mark still there", harness: "OpenCode", id: "ses_abc", script: "sleep 5", spawned: true, paused: true,
			reply: "Could not wake session #1: timed out"},
		{name: "timeout with a watcher left", harness: "OpenCode", id: "ses_abc", script: "rm stop; sleep 5", spawned: true,
			setup: func(t *testing.T, f *wakeFixture) { holdLock(t, filepath.Join(f.d, "watch.lock")) },
			reply: "Session #1 is watched again."},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newWakeFixture(t, tc.harness, tc.id, tc.script)
			if tc.setup != nil {
				tc.setup(t, f)
			}
			began := time.Now()
			sent := f.wakeAndWait(t)
			// Every child here is done or killed in about 1 s. A wake that waits out a child's
			// 5 s sleep never sent SIGKILL.
			if took := time.Since(began); took > 3*time.Second {
				t.Fatalf("the wake took %v, so a child that ignores SIGTERM was never killed", took)
			}
			if len(sent) != 1 || !strings.HasPrefix(sent[0], "*walkie:* "+tc.reply) {
				t.Fatalf("sent %q, want one reply starting %q", sent, "*walkie:* "+tc.reply)
			}
			if got := len(f.cmds) > 0; got != tc.spawned {
				t.Fatalf("spawned %v, want %v", got, tc.spawned)
			}
			_, err := os.Stat(filepath.Join(f.d, "stop"))
			if paused := err == nil; paused != tc.paused {
				t.Fatalf("paused after the wake: %v, want %v", paused, tc.paused)
			}
		})
	}
}

// TestWakeRunnerCommand checks what the child is given: the recorded identity as plain
// arguments, the recorded PATH, the daemon's state folder, and none of the shell's harness.
func TestWakeRunnerCommand(t *testing.T) {
	for _, v := range []string{"WALKIE_HARNESS", "CODEX_THREAD_ID", "CODEX_SESSION_ID", "PI_SESSION_ID", "CLAUDECODE", "CLAUDE_CODE_SESSION_ID"} {
		t.Setenv(v, "leak")
	}
	// An id that looks like a flag must reach the child as one argument.
	f := newWakeFixture(t, "OpenCode", "-x --new", "exit 0")
	f.wakeAndWait(t)
	if len(f.cmds) != 1 {
		t.Fatalf("spawned %d children", len(f.cmds))
	}
	cmd := f.cmds[0]
	args := cmd.Args[4:]
	want := []string{"resume", "1", "--harness", "OpenCode", "--harness-id", "-x --new"}
	if strings.Join(args, "|") != strings.Join(want, "|") {
		t.Fatalf("child args %q, want %q", args, want)
	}
	env := strings.Join(cmd.Env, "\n")
	for _, v := range []string{"WALKIE_HARNESS=", "CODEX_THREAD_ID=", "CODEX_SESSION_ID=", "PI_SESSION_ID=", "CLAUDECODE=", "CLAUDE_CODE_SESSION_ID="} {
		if strings.Contains("\n"+env, "\n"+v) {
			t.Fatalf("the child got %s from the daemon's shell", v)
		}
	}
	if !strings.Contains("\n"+env+"\n", "\nPATH="+f.path+"\n") || !strings.Contains("\n"+env+"\n", "\nWALKIE_STATE="+f.dir+"\n") {
		t.Fatalf("the child env lacks the recorded PATH or the state folder:\n%s", env)
	}
}

// TestWakeRunnerPathFallback keeps the daemon's PATH for a session that never recorded one.
func TestWakeRunnerPathFallback(t *testing.T) {
	f := newWakeFixture(t, "OpenCode", "ses_abc", "exit 0")
	os.Remove(filepath.Join(f.d, "path"))
	t.Setenv("PATH", f.path)
	f.wakeAndWait(t)
	if len(f.cmds) != 1 || !strings.Contains("\n"+strings.Join(f.cmds[0].Env, "\n")+"\n", "\nPATH="+f.path+"\n") {
		t.Fatalf("a session with no path file did not keep the daemon's PATH")
	}
}

// TestWakeRunnerSendsTermFirst lets a child that ends on SIGTERM end there, before any SIGKILL.
func TestWakeRunnerSendsTermFirst(t *testing.T) {
	oldTimeout, oldGrace := lifecycle.WakeTimeout, lifecycle.WakeGrace
	lifecycle.WakeTimeout, lifecycle.WakeGrace = 200*time.Millisecond, 300*time.Millisecond
	t.Cleanup(func() { lifecycle.WakeTimeout, lifecycle.WakeGrace = oldTimeout, oldGrace })
	f := newWakeFixture(t, "OpenCode", "ses_abc", "trap 'echo term > got-term; exit 1' TERM; sleep 5 & wait")
	f.wakeAndWait(t)
	if b, _ := os.ReadFile(filepath.Join(f.d, "got-term")); strings.TrimSpace(string(b)) != "term" {
		t.Fatal("the child never got SIGTERM")
	}
}

// TestWakeRunnerDropsASecondWake runs one wake per session at a time.
func TestWakeRunnerDropsASecondWake(t *testing.T) {
	f := newWakeFixture(t, "OpenCode", "ses_abc", "sleep 0.3; exit 0")
	f.s.startWake(1)
	f.s.startWake(1)
	f.s.wakes.Wait()
	if len(f.cmds) != 1 {
		t.Fatalf("two wakes at once spawned %d children", len(f.cmds))
	}
	if n := len(f.wakeAndWait(t)); n != 2 {
		t.Fatalf("a wake after the first ended sent %d replies in all, want 2", n)
	}
}

// TestWakeReplyEcho keeps the daemon's own reply from coming back to the agent as an order,
// keeps every reply line inside the phone limit, and sends no push.
func TestWakeReplyEcho(t *testing.T) {
	long := strings.Repeat("x", 300)
	f := newWakeFixture(t, "OpenCode", "ses_abc", "echo "+long+"; exit 1")
	sent := f.wakeAndWait(t)
	if len(sent) != 1 {
		t.Fatalf("sent %q", sent)
	}
	for _, line := range strings.Split(sent[0], "\n") {
		if n := len([]rune(line)); n > wire.MaxLine {
			t.Fatalf("a reply line has %d runes, over %d", n, wire.MaxLine)
		}
	}
	id := f.wa.ids[len(f.wa.ids)-1]
	f.s.onMessage(wire.InMsg{Chat: f.group, ID: id, Text: sent[0]})
	if q := readQueue(t, f.dir, 1); len(q) != 0 {
		t.Fatalf("the echo of a reply reached the agent: %+v", q)
	}
	if _, err := os.Stat(filepath.Join(f.dir, "notes")); !os.IsNotExist(err) {
		t.Fatal("a wake reply sent a push")
	}
}

// TestWakeSecondResumeMessage drops a resume message that comes in while a wake for the same
// session runs, even after the wake already took the pause away.
func TestWakeSecondResumeMessage(t *testing.T) {
	f := newWakeFixture(t, "OpenCode", "ses_abc", "rm stop; sleep 0.6; exit 0")
	f.s.onMessage(wire.InMsg{Chat: f.group, ID: "IN1", Text: "resume"})
	// Wait until the child has removed the stop file, as a real resume does at once.
	for i := 0; ; i++ {
		if _, err := os.Stat(filepath.Join(f.d, "stop")); os.IsNotExist(err) {
			break
		}
		// With the pause still there the second resume would count as a wake anyway, so the
		// test would prove nothing.
		if i == 50 {
			t.Fatal("the child never removed the stop file")
		}
		time.Sleep(10 * time.Millisecond)
	}
	f.s.onMessage(wire.InMsg{Chat: f.group, ID: "IN2", Text: "resume"})
	f.s.wakes.Wait()
	if q := readQueue(t, f.dir, 1); len(q) != 0 {
		t.Fatalf("a resume sent during a wake reached the agent: %+v", q)
	}
	if len(f.cmds) != 1 {
		t.Fatalf("two resume messages spawned %d children", len(f.cmds))
	}
}

// TestWakePausedWaiter checks the wake of a Claude Code, omp or pi session whose watcher waits
// paused. The reply says watched only once a watcher holds the session again.
func TestWakePausedWaiter(t *testing.T) {
	oldTimeout, oldGrace, oldLock := lifecycle.WakeTimeout, lifecycle.WakeGrace, clienv.ResumeLockWait
	lifecycle.WakeTimeout, lifecycle.WakeGrace, clienv.ResumeLockWait = 300*time.Millisecond, 300*time.Millisecond, 50*time.Millisecond
	t.Cleanup(func() {
		lifecycle.WakeTimeout, lifecycle.WakeGrace, clienv.ResumeLockWait = oldTimeout, oldGrace, oldLock
	})
	waiter := func(t *testing.T, f *wakeFixture) { holdLock(t, filepath.Join(f.d, "pause.lock")) }

	for _, harness := range []string{"Claude Code", "OMP", "pi"} {
		t.Run(harness+" spawns resume with the recorded identity", func(t *testing.T) {
			f := newWakeFixture(t, harness, "own-id", "rm stop; exit 0")
			// No harness program is on the recorded PATH: nothing new is started, so none is needed.
			f.path = "/bin:/usr/bin"
			os.WriteFile(filepath.Join(f.d, "path"), []byte(f.path+"\n"), 0o600)
			waiter(t, f)
			holdLock(t, filepath.Join(f.d, "watch.lock"))
			sent := f.wakeAndWait(t)
			if len(sent) != 1 || sent[0] != "*walkie:* Session #1 is watched again." {
				t.Fatalf("sent %q, want the watched-again reply", sent)
			}
			if len(f.cmds) != 1 {
				t.Fatalf("spawned %d children, want one resume", len(f.cmds))
			}
			want := []string{"resume", "1", "--harness", harness, "--harness-id", "own-id"}
			if got := f.cmds[0].Args[4:]; strings.Join(got, "|") != strings.Join(want, "|") {
				t.Fatalf("child args %q, want %q", got, want)
			}
		})
	}
	t.Run("waiter that never comes back times out and stays paused", func(t *testing.T) {
		f := newWakeFixture(t, "Claude Code", "own-id", "rm stop; exit 0")
		waiter(t, f)
		sent := f.wakeAndWait(t)
		if len(sent) != 1 || sent[0] != "*walkie:* Could not wake session #1: timed out" {
			t.Fatalf("sent %q, want the timed-out reply", sent)
		}
		if _, err := os.Stat(filepath.Join(f.d, "stop")); err != nil {
			t.Fatal("a wake that timed out left the session with no pause and no watcher")
		}
	})
	t.Run("a failing resume says why", func(t *testing.T) {
		f := newWakeFixture(t, "pi", "own-id", "echo 'session #1: cannot clear the pause' >&2; exit 1")
		waiter(t, f)
		sent := f.wakeAndWait(t)
		if len(sent) != 1 || sent[0] != "*walkie:* Could not wake session #1: session #1: cannot clear the pause" {
			t.Fatalf("sent %q, want the child's reason", sent)
		}
	})
}

// With no paused watcher left, a resume for a Claude Code, omp or pi session is typed into the
// owner's own pane, and only once its styled screen reads idle. A busy pane is waited for.
func TestWakeDeliversResumeToTheOwnersIdlePane(t *testing.T) {
	oldLock := clienv.ResumeLockWait
	clienv.ResumeLockWait = 0
	t.Cleanup(func() { clienv.ResumeLockWait = oldLock })
	old := [5]time.Duration{deliverPanePoll, queue.DeliverMarkPoll, deliverDeadline, queue.DeliverSettle, queue.DeliverWatchWait}
	deliverPanePoll, queue.DeliverMarkPoll, deliverDeadline, queue.DeliverSettle, queue.DeliverWatchWait = 5*time.Millisecond, 5*time.Millisecond, 150*time.Millisecond, 20*time.Millisecond, 100*time.Millisecond
	t.Cleanup(func() {
		deliverPanePoll, queue.DeliverMarkPoll, deliverDeadline, queue.DeliverSettle, queue.DeliverWatchWait = old[0], old[1], old[2], old[3], old[4]
	})
	at := time.Date(2026, 11, 3, 9, 0, 0, 0, time.UTC)
	claudeIdle := claudeScreen(claudeDone, "❯\u00a0"+reset+faint+"lanjut"+reset)
	claudeBusy := claudeScreen([]string{"✽ Bootstrapping… (11s · ↓ 589 tokens)"}, reset+grey+"❯\u00a0"+reset)
	omp := ompScreen(ompDone, "❯", ompIdle)
	ompBusy := ompScreen(ompDone, "❯", " "+faint+"⠸ 1h"+reset)
	const busyLine = "Session #1 is busy; walkie will type the resume when it is idle."
	cases := []struct {
		name, harness, panePID, backend string
		screens                         []string // one per read; the last repeats
		comesBack, resumedByHand        bool
		comesBackThenFails              bool
		typed                           string
		lines                           []string
	}{
		{name: "an idle Claude Code pane", harness: "Claude Code", screens: []string{claudeIdle}, comesBack: true,
			typed: "/walkie resume 1", lines: []string{"Session #1 is watched again."}},
		{name: "a busy omp pane is waited for", harness: "OMP", screens: []string{ompBusy, ompBusy, omp}, comesBack: true,
			typed: "/skill:walkie resume 1", lines: []string{busyLine, "Session #1 is watched again."}},
		{name: "pi like omp", harness: "pi", screens: []string{omp}, comesBack: true,
			typed: "/skill:walkie resume 1", lines: []string{"Session #1 is watched again."}},
		{name: "busy until the deadline", harness: "Claude Code", screens: []string{claudeBusy},
			lines: []string{busyLine, "Session #1 stayed busy for 10 minutes; type /walkie resume 1 in its own terminal."}},
		{name: "resumed by hand while waiting", harness: "Claude Code", screens: []string{claudeBusy}, resumedByHand: true,
			lines: []string{busyLine}},
		{name: "typed but the watcher did not stay", harness: "Claude Code", screens: []string{claudeIdle}, comesBackThenFails: true,
			typed: "/walkie resume 1", lines: []string{"Typed resume into session #1's pane, but it is not watched yet."}},
		{name: "a pane running something else", harness: "Claude Code", panePID: "9800009", screens: []string{claudeIdle},
			lines: []string{"Session #1 (Claude Code) cannot be reached from WhatsApp. Type /walkie resume 1 in its own terminal."}},
		{name: "a herdr pane", harness: "OMP", backend: "herdr", screens: []string{omp},
			lines: []string{"Session #1 (OMP) cannot be reached from WhatsApp. Type /skill:walkie resume 1 in its own terminal."}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newWakeFixture(t, tc.harness, "abc", "exit 0")
			useFakeProcs(t, map[int]fakeProc{
				9800002: {ppid: 9800003, command: "claude", start: lstart(at)},
				9800003: {ppid: 1, command: "-zsh", start: lstart(at)},
				9800009: {ppid: 1, command: "vim", start: lstart(at)},
			})
			panePID, backend := tc.panePID, tc.backend
			if panePID == "" {
				panePID = "9800003"
			}
			if backend == "" {
				backend = "tmux"
			}
			statedir.WriteFile(filepath.Join(f.d, "harness-pid"), `{"pid":9800002,"start":`+strconv.FormatInt(at.Unix(), 10)+"}\n")
			statedir.WriteFile(filepath.Join(f.d, "pane"), `{"backend":"`+backend+`","pane":"%5"}`+"\n")
			var typed []string
			reads := 0
			stop := filepath.Join(f.d, "stop")
			oldRun := terminals.RealTermRun
			terminals.RealTermRun = func(_ context.Context, argv []string, _ string) (string, error) {
				switch {
				case len(argv) > 2 && argv[1] == "-u" && argv[2] == "display-message":
					return panePID + "\n", nil
				case len(argv) > 2 && argv[0] == "herdr" && argv[2] == "process-info":
					return `{"result":{"process_info":{"foreground_processes":[{"pid":9800002}]}}}`, nil
				case len(argv) > 2 && argv[1] == "-u" && argv[2] == "capture-pane":
					shown := tc.screens[min(reads, len(tc.screens)-1)]
					reads++
					if tc.resumedByHand && reads == 2 {
						// The user resumed it in the terminal: the pause is gone and a watcher locks.
						// It lands in the last read before the deadline, as on a slow machine.
						os.Remove(stop)
						holdLock(t, filepath.Join(f.d, "watch.lock"))
						time.Sleep(deliverDeadline)
					}
					return shown, nil
				case len(argv) > 2 && argv[1] == "-u" && argv[2] == "send-keys":
					typed = append(typed, strings.Join(argv, " "))
					if argv[len(argv)-1] == "Enter" {
						if tc.comesBack || tc.comesBackThenFails {
							// A real resume clears the pause and writes the seen stamp at once.
							os.Remove(stop)
							statedir.WriteFile(filepath.Join(f.d, "seen"), strconv.FormatInt(time.Now().UnixNano(), 10)+"\n")
						}
						if tc.comesBackThenFails {
							go func() { time.Sleep(5 * time.Millisecond); statedir.WriteFile(stop, "") }()
						}
					}
					return "", nil
				}
				return "", errors.New("unexpected call " + strings.Join(argv, " "))
			}
			t.Cleanup(func() { terminals.RealTermRun = oldRun })
			sent := f.wakeAndWait(t)
			var want []string
			for _, l := range tc.lines {
				want = append(want, "*walkie:* "+l)
			}
			if strings.Join(sent, "\n") != strings.Join(want, "\n") {
				t.Fatalf("group got %q, want %q", sent, want)
			}
			got := strings.Join(typed, "\n")
			if tc.typed == "" && got != "" {
				t.Fatalf("typed %q into a pane walkie may not use", got)
			}
			if tc.typed != "" && (len(typed) != 2 || !strings.HasSuffix(typed[0], "-- "+tc.typed)) {
				t.Fatalf("typed %q, want %q once", typed, tc.typed)
			}
			if len(f.cmds) != 0 {
				t.Fatalf("spawned %d resume children; a session with no waiter has none", len(f.cmds))
			}
		})
	}
}

// A reply longer than the phone limit keeps its end: the cause of a failure usually sits after a
// long prefix, not at its start.
func TestWakeReplyKeepsTheEndOfALongLine(t *testing.T) {
	nc := newCatchFixture(t)
	const cause = "no such file or directory"
	nc.s.wakeReply(1, "/new: could not start a new agent: "+strings.Repeat("x", 200)+": "+cause)
	if len(nc.wa.sent) == 0 {
		t.Fatal("no reply was sent")
	}
	line := strings.TrimPrefix(nc.wa.sent[len(nc.wa.sent)-1], "text "+nc.group+" ")
	if n := len([]rune(line)); n > wire.MaxLine {
		t.Fatalf("reply line has %d runes, over %d", n, wire.MaxLine)
	}
	if !strings.HasSuffix(line, cause) {
		t.Fatalf("the cause was cut away: %q", line)
	}
}

// Styled screens rebuilt from live captures of 2026-11-03, with the text made up. The escape
// codes are the ones the panes really drew: faint (2) for Claude Code's prompt suggestion and
// for omp's rules and status, grey (38;5;8) for a busy Claude Code prompt.
const (
	esc   = "\x1b["
	faint = esc + "2m"
	reset = esc + "0m"
	grey  = esc + "38;5;8m"
	rule  = "────────────────────────────────────────"
)

func screen(lines ...string) string { return strings.Join(lines, "\r\n") + "\r\n" }

var claudeFooter = []string{rule, "   Opus 5.5  main  533.4k  medium", "  ⏵⏵ bypass permissions on · 1 shell"}

func claudeScreen(above []string, prompt string, below ...string) string {
	lines := append(append([]string{}, above...), rule, prompt)
	if len(below) == 0 {
		below = claudeFooter
	}
	return screen(append(lines, below...)...)
}

func ompScreen(above []string, prompt, status string) string {
	lines := append(append([]string{}, above...), faint+rule+reset, prompt, faint+rule+reset, status)
	return screen(lines...)
}

var (
	claudeDone = []string{"⏺ All set.", "✻ Churned for 15s · done 4:58 PM"}
	ompDone    = []string{faint + "※ recap: the watcher runs again." + reset}
	ompIdle    = " " + faint + "π" + reset + " · " + faint + "◉ DeepSeek" + reset + " · $0.03"
)
