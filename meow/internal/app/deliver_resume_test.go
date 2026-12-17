package app

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"walkie/internal/clienv"
	"walkie/internal/lifecycle"
	"walkie/internal/queue"
	"walkie/internal/statedir"
	"walkie/internal/terminals"
)

// handOverRig is a paused Claude Code session #1 whose owner agent still runs in tmux pane %5,
// a daemon serving the test state folder, and a fake terminal that records what is typed.
type handOverRig struct {
	s     *server
	dir   string
	d     string
	typed []string
}

func newHandOverRig(t *testing.T, pane string) *handOverRig {
	t.Helper()
	return handOverRigServing(t, pane, true)
}

func handOverRigServing(t *testing.T, pane string, serve bool) *handOverRig {
	t.Helper()
	s, _, dir := newTestServer(t)
	if serve {
		serveTest(t, s, dir)
	}
	clearHarnessEnv(t)
	r := &handOverRig{s: s, dir: dir, d: filepath.Join(dir, "sessions", "1")}
	liveSession(t, dir, 1, makeGroup(t, s, "#1 • work"))
	at := time.Date(2026, 11, 3, 9, 0, 0, 0, time.UTC)
	useFakeProcs(t, map[int]fakeProc{
		9800002: {ppid: 9800003, command: "claude", start: lstart(at)},
		9800003: {ppid: 1, command: "-zsh", start: lstart(at)},
	})
	owner := `{"pid":9800002,"start":` + strconv.FormatInt(at.Unix(), 10) + "}\n"
	for name, data := range map[string]string{
		"harness": "Claude Code\n", "harness-id": "owner-conversation\n",
		"owner": owner, "harness-pid": owner, "pane": pane + "\n", "stop": "",
	} {
		statedir.WriteFile(filepath.Join(r.d, name), data)
	}
	old := terminals.RealTermRun
	terminals.RealTermRun = func(_ context.Context, argv []string, _ string) (string, error) {
		switch {
		case len(argv) > 2 && argv[1] == "-u" && argv[2] == "display-message":
			return "9800003\n", nil
		case len(argv) > 2 && argv[0] == "herdr" && argv[2] == "process-info":
			return `{"result":{"process_info":{"foreground_processes":[{"pid":9800002}]}}}`, nil
		case len(argv) > 2 && argv[1] == "-u" && argv[2] == "capture-pane":
			return claudeScreen(claudeDone, "❯ "+reset), nil
		}
		r.typed = append(r.typed, strings.Join(argv, " "))
		if argv[len(argv)-1] == "Enter" {
			// The owner runs the command: resume takes the pause away and its watcher locks.
			os.Remove(filepath.Join(r.d, "stop"))
			holdLock(t, filepath.Join(r.d, "watch.lock"))
		}
		return "", nil
	}
	oldLock := clienv.ResumeLockWait
	clienv.ResumeLockWait = 0
	t.Cleanup(func() { clienv.ResumeLockWait = oldLock })
	oldTimes := [5]time.Duration{deliverPanePoll, queue.DeliverMarkPoll, deliverDeadline, queue.DeliverSettle, queue.DeliverWatchWait}
	deliverPanePoll, queue.DeliverMarkPoll, deliverDeadline, queue.DeliverSettle, queue.DeliverWatchWait = 5*time.Millisecond, 5*time.Millisecond, 100*time.Millisecond, 10*time.Millisecond, 100*time.Millisecond
	t.Cleanup(func() {
		terminals.RealTermRun = old
		deliverPanePoll, queue.DeliverMarkPoll, deliverDeadline, queue.DeliverSettle, queue.DeliverWatchWait = oldTimes[0], oldTimes[1], oldTimes[2], oldTimes[3], oldTimes[4]
	})
	return r
}

// walkie resume N from a terminal that is not the owner hands the resume to the daemon, which
// types it into the owner's pane, instead of starting a stray watcher in the caller.
func TestResumeFromANonOwnerHandsOverToTheOwnersPane(t *testing.T) {
	const tmux = `{"backend":"tmux","pane":"%5"}`
	t.Run("a plain terminal hands over", func(t *testing.T) {
		r := newHandOverRig(t, tmux)
		code, out, errOut := runTestCLI(t, r.dir, "resume", "1")
		if code != 0 || strings.TrimSpace(out) != "Handed to walkie; it types the resume into #1's pane when it is idle." {
			t.Fatalf("resume: exit %d (out %q err %q), want the hand-over line", code, out, errOut)
		}
		r.s.wakes.Wait()
		if len(r.typed) != 2 || !strings.HasSuffix(r.typed[0], "-- /walkie resume 1") {
			t.Fatalf("typed %q, want /walkie resume 1 once", r.typed)
		}
	})
	t.Run("another harness hands over too", func(t *testing.T) {
		r := newHandOverRig(t, tmux)
		code, out, errOut := runTestCLI(t, r.dir, "resume", "1", "--harness", "OMP", "--harness-id", "someone-else")
		if code != 0 || !strings.HasPrefix(strings.TrimSpace(out), "Handed to walkie;") {
			t.Fatalf("resume: exit %d (out %q err %q), want the hand-over line", code, out, errOut)
		}
		r.s.wakes.Wait()
	})
	// A paused watcher that still waits in the live owner wakes the usual way, whoever asks.
	// A caller of another harness must not try to take the session from it.
	for _, c := range []struct{ name, pane string }{
		{"another harness wakes the owner's held pause", tmux},
		{"another harness wakes the owner's held pause with no pane", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newHandOverRig(t, c.pane)
			at := time.Date(2026, 11, 3, 9, 0, 0, 0, time.UTC)
			useFakeProcs(t, map[int]fakeProc{
				9800002:     {ppid: 9800003, command: "claude", start: lstart(at)},
				9800003:     {ppid: 1, command: "-zsh", start: lstart(at)},
				os.Getpid(): {ppid: 9700001, command: "/tmp/walkie.test", start: lstart(at)},
				9700001:     {ppid: 9700002, command: "/bin/zsh -c walkie", start: lstart(at)},
				9700002:     {ppid: 1, command: harnessCommand("OMP"), start: lstart(at)},
			})
			holdLock(t, filepath.Join(r.d, "pause.lock"))
			code, out, errOut := runTestCLI(t, r.dir, "resume", "1", "--harness", "OMP", "--harness-id", "someone-else")
			if code != 0 || !strings.Contains(out, "the paused watcher took over") {
				t.Fatalf("resume: exit %d (out %q err %q), want the paused watcher to take over", code, out, errOut)
			}
			if got := strings.TrimSpace(statedir.SessionFile(r.d, "harness")) + " " + strings.TrimSpace(statedir.SessionFile(r.d, "harness-id")); got != "Claude Code owner-conversation" {
				t.Fatalf("the session now names %q, want its live owner", got)
			}
		})
	}
	t.Run("a pane walkie cannot read is refused", func(t *testing.T) {
		r := newHandOverRig(t, `{"backend":"herdr","pane":"p1"}`)
		code, out, errOut := runTestCLI(t, r.dir, "resume", "1")
		if code != 1 || !strings.Contains(errOut, "cannot be reached") || !strings.Contains(errOut, "/walkie resume 1") {
			t.Fatalf("resume: exit %d (out %q err %q), want the refusal that names the command", code, out, errOut)
		}
		if len(r.typed) != 0 {
			t.Fatalf("typed %q into a herdr pane", r.typed)
		}
	})
	t.Run("a second request while one waits is refused", func(t *testing.T) {
		r := newHandOverRig(t, tmux)
		r.s.wakings.Begin(1)
		code, out, errOut := runTestCLI(t, r.dir, "resume", "1")
		if code != 1 || !strings.Contains(errOut, "a resume for #1 already waits") {
			t.Fatalf("resume: exit %d (out %q err %q), want already waits", code, out, errOut)
		}
	})
	t.Run("a session with a live watcher is not typed into", func(t *testing.T) {
		r := newHandOverRig(t, tmux)
		os.Remove(filepath.Join(r.d, "stop"))
		holdLock(t, filepath.Join(r.d, "watch.lock"))
		code, out, errOut := runTestCLI(t, r.dir, "resume", "1")
		if code != 1 || !strings.Contains(errOut, "session #1 is already watched") {
			t.Fatalf("resume: exit %d (out %q err %q), want already watched", code, out, errOut)
		}
		if len(r.typed) != 0 {
			t.Fatalf("typed %q into a watched session", r.typed)
		}
	})
	t.Run("a watcher that died with no mark is delivered", func(t *testing.T) {
		r := newHandOverRig(t, tmux)
		os.Remove(filepath.Join(r.d, "stop"))
		code, out, errOut := runTestCLI(t, r.dir, "resume", "1")
		if code != 0 || !strings.HasPrefix(strings.TrimSpace(out), "Handed to walkie;") {
			t.Fatalf("resume: exit %d (out %q err %q), want the hand-over", code, out, errOut)
		}
		r.s.wakes.Wait()
		if len(r.typed) != 2 {
			t.Fatalf("typed %q, want the resume once", r.typed)
		}
	})
	t.Run("another session of the same harness hands over", func(t *testing.T) {
		r := newHandOverRig(t, tmux)
		code, out, errOut := runTestCLI(t, r.dir, "resume", "1", "--harness", "Claude Code", "--harness-id", "another-conversation")
		if code != 0 || !strings.HasPrefix(strings.TrimSpace(out), "Handed to walkie;") {
			t.Fatalf("resume: exit %d (out %q err %q), want the hand-over", code, out, errOut)
		}
		r.s.wakes.Wait()
	})
	t.Run("the owner's own process resumes in place, even with a drifted id", func(t *testing.T) {
		r := newHandOverRig(t, tmux)
		// This test process runs under the recorded claude, as the owner agent would.
		at := time.Date(2026, 11, 3, 9, 0, 0, 0, time.UTC)
		useFakeProcs(t, map[int]fakeProc{
			os.Getpid(): {ppid: 9800001, command: "/tmp/walkie.test", start: lstart(at)},
			9800001:     {ppid: 9800002, command: "/bin/zsh -c walkie resume 1", start: lstart(at)},
			9800002:     {ppid: 9800003, command: "/Users/u/.local/bin/claude", start: lstart(at)},
			9800003:     {ppid: 1, command: "-zsh", start: lstart(at)},
		})
		var ran []string
		old := lifecycle.ResumeExec
		lifecycle.ResumeExec = func(argv []string) error { ran = argv; return nil }
		t.Cleanup(func() { lifecycle.ResumeExec = old })
		code, out, errOut := runTestCLI(t, r.dir, "resume", "1", "--harness", "Claude Code", "--harness-id", "drifted-id")
		if strings.Contains(out, "Handed to walkie") || len(r.typed) != 0 {
			t.Fatalf("resume: exit %d (out %q err %q) typed %q; the owner must not hand over to itself", code, out, errOut, r.typed)
		}
		// The recorded process is the owner, so the resume belongs here: the pause goes and a
		// watcher starts in this session rather than being refused as still alive.
		if code != 0 || len(ran) == 0 {
			t.Fatalf("resume: exit %d (out %q err %q), want it resumed in place", code, out, errOut)
		}
		if _, err := os.Stat(filepath.Join(r.d, "stop")); !os.IsNotExist(err) {
			t.Fatalf("the pause mark stayed: %v", err)
		}
		if got := strings.TrimSpace(statedir.SessionFile(r.d, "harness-id")); got != "drifted-id" {
			t.Fatalf("harness id %q, want the id this process reports", got)
		}
	})
	t.Run("the daemon is off", func(t *testing.T) {
		r := handOverRigServing(t, tmux, false)
		code, out, errOut := runTestCLI(t, r.dir, "resume", "1")
		if code != 1 || !strings.Contains(errOut, "walkie daemon is not running") {
			t.Fatalf("resume: exit %d (out %q err %q), want the daemon-off refusal", code, out, errOut)
		}
	})
}

// walkie pane-state reads a session's pane the way a delivery would and types nothing, so the
// idle rules can be checked against real panes.
func TestPaneStateReadsWithoutTyping(t *testing.T) {
	r := newHandOverRig(t, `{"backend":"tmux","pane":"%5"}`)
	code, out, errOut := runTestCLI(t, r.dir, "pane-state", "1")
	if code != 0 || strings.TrimSpace(out) != "idle" {
		t.Fatalf("pane-state: exit %d (out %q err %q), want idle", code, out, errOut)
	}
	statedir.WriteFile(filepath.Join(r.d, "pane"), `{"backend":"herdr","pane":"p1"}`+"\n")
	code, out, _ = runTestCLI(t, r.dir, "pane-state", "1")
	if code != 0 || !strings.HasPrefix(strings.TrimSpace(out), "busy: walkie cannot read a herdr pane") {
		t.Fatalf("pane-state on herdr: exit %d out %q, want busy with the reason", code, out)
	}
	if len(r.typed) != 0 {
		t.Fatalf("pane-state typed %q", r.typed)
	}
}

// A resume writes the seen stamp before it starts its watcher, and a watcher that hands an order
// over frees the lock at once, so the stamp is what proves the resume ran.
func TestTypedResumeCountsTheSeenStampResumeWrites(t *testing.T) {
	s, _, dir := newTestServer(t)
	d := filepath.Join(dir, "sessions", "1")
	if err := os.MkdirAll(d, 0700); err != nil {
		t.Fatal(err)
	}
	statedir.WriteFile(filepath.Join(d, "seen"), "1000\n")
	before := queue.SeenStamp(d)
	oldWait, oldPoll, oldSettle := queue.DeliverWatchWait, queue.DeliverMarkPoll, queue.DeliverSettle
	queue.DeliverWatchWait, queue.DeliverMarkPoll, queue.DeliverSettle = 100*time.Millisecond, time.Millisecond, 20*time.Millisecond
	t.Cleanup(func() {
		queue.DeliverWatchWait, queue.DeliverMarkPoll, queue.DeliverSettle = oldWait, oldPoll, oldSettle
	})
	time.Sleep(5 * time.Millisecond)
	statedir.WriteFile(filepath.Join(d, "seen"), "1001\n")
	if got := queue.TypedResumeOutcome(s.dir, 1, false, before); !strings.Contains(got, "watched again") {
		t.Fatalf("outcome %q, want the seen stamp to count", got)
	}
}

// A resume that writes the stamp and then fails to start its watcher leaves a pause mark, and
// that mark wins: the session is not watched.
func TestTypedResumeWithAFailedWatcherIsNotWatched(t *testing.T) {
	s, _, dir := newTestServer(t)
	d := filepath.Join(dir, "sessions", "1")
	if err := os.MkdirAll(d, 0700); err != nil {
		t.Fatal(err)
	}
	statedir.WriteFile(filepath.Join(d, "seen"), "1000\n")
	before := queue.SeenStamp(d)
	oldWait, oldPoll := queue.DeliverWatchWait, queue.DeliverMarkPoll
	queue.DeliverWatchWait, queue.DeliverMarkPoll = 50*time.Millisecond, time.Millisecond
	t.Cleanup(func() { queue.DeliverWatchWait, queue.DeliverMarkPoll = oldWait, oldPoll })
	time.Sleep(5 * time.Millisecond)
	statedir.WriteFile(filepath.Join(d, "seen"), "1001\n")
	statedir.WriteFile(filepath.Join(d, "stop"), "")
	if got := queue.TypedResumeOutcome(s.dir, 1, false, before); strings.Contains(got, "watched again") {
		t.Fatalf("outcome %q, want a paused session", got)
	}
}

// A watcher that already runs is seen at once, before the stamp is even written.
func TestTypedResumeSeesALiveWatcher(t *testing.T) {
	s, _, dir := newTestServer(t)
	d := filepath.Join(dir, "sessions", "1")
	if err := os.MkdirAll(d, 0700); err != nil {
		t.Fatal(err)
	}
	lock, err := os.OpenFile(filepath.Join(d, "watch.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		syscall.Flock(int(lock.Fd()), syscall.LOCK_UN)
		lock.Close()
	})
	oldWait, oldPoll, oldLockWait := queue.DeliverWatchWait, queue.DeliverMarkPoll, clienv.ResumeLockWait
	queue.DeliverWatchWait, queue.DeliverMarkPoll, clienv.ResumeLockWait = 100*time.Millisecond, time.Millisecond, 0
	t.Cleanup(func() {
		queue.DeliverWatchWait, queue.DeliverMarkPoll, clienv.ResumeLockWait = oldWait, oldPoll, oldLockWait
	})
	if got := queue.TypedResumeOutcome(s.dir, 1, false, queue.SeenStamp(d)); !strings.Contains(got, "watched again") {
		t.Fatalf("outcome %q, want the live watcher to count", got)
	}
}

// The stamp is read before the typing: the resume command writes it at once, and a stamp read
// after the typing may already be the new one, which would hide the very case the debt names.
//
// With a stop mark, walkie takes the mark away before it types: the user asked for the resume
// on WhatsApp, and an agent may answer the typed command with walkie up, which keeps a stop mark.
// A typing that fails puts the mark back.
func TestDeliverResumeCountsTheStampBeforeItTypes(t *testing.T) {
	for _, tc := range []struct {
		name      string
		stop      bool
		typeErr   error
		wantReply string
	}{
		// No mark: the watcher that died without one left the session unpaused.
		{"no mark", false, nil, "watched again"},
		{"stop mark", true, nil, "watched again"},
		{"stop mark, typing fails", true, errors.New("pane is gone"), "Could not wake"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newHandOverRig(t, `{"backend":"tmux","pane":"%5"}`)
			stop := filepath.Join(r.d, "stop")
			if !tc.stop {
				os.Remove(stop)
			}
			stopAtEnter := false
			oldRun := terminals.RealTermRun
			terminals.RealTermRun = func(_ context.Context, argv []string, _ string) (string, error) {
				switch {
				case len(argv) > 2 && argv[1] == "-u" && argv[2] == "display-message":
					return "9800003\n", nil
				case len(argv) > 2 && argv[1] == "-u" && argv[2] == "capture-pane":
					return claudeScreen(claudeDone, "❯ "+reset), nil
				}
				if tc.typeErr != nil {
					return "", tc.typeErr
				}
				r.typed = append(r.typed, strings.Join(argv, " "))
				if argv[len(argv)-1] == "Enter" {
					stopAtEnter = statedir.FileExists(stop)
					// The owner's resume runs at once and hands its queued order over, so no
					// lease or lock stays behind.
					statedir.WriteFile(filepath.Join(r.d, "seen"), strconv.FormatInt(time.Now().Unix(), 10)+"\n")
				}
				return "", nil
			}
			t.Cleanup(func() { terminals.RealTermRun = oldRun })
			reply, handled := r.s.deliverResume(1, r.d, "Claude Code")
			if !handled || !strings.Contains(reply, tc.wantReply) {
				t.Fatalf("reply %q handed %v, want %q", reply, handled, tc.wantReply)
			}
			if stopAtEnter {
				t.Fatal("the stop mark was still there when the resume was typed")
			}
			if tc.typeErr != nil && !statedir.FileExists(stop) {
				t.Fatal("a failed typing left the session without its stop mark")
			}
		})
	}
}

// A pause mark that goes away is confirmed one settle time later, and the cheap marks are read
// often enough that the wait past the settle stays small. The poll var is left at its default.
func TestTypedResumeConfirmsAfterSettle(t *testing.T) {
	s, _, dir := newTestServer(t)
	d := filepath.Join(dir, "sessions", "1")
	if err := os.MkdirAll(d, 0700); err != nil {
		t.Fatal(err)
	}
	statedir.WriteFile(filepath.Join(d, "stop"), "")
	oldWait, oldSettle := queue.DeliverWatchWait, queue.DeliverSettle
	queue.DeliverWatchWait, queue.DeliverSettle = 3*time.Second, 20*time.Millisecond
	t.Cleanup(func() { queue.DeliverWatchWait, queue.DeliverSettle = oldWait, oldSettle })
	go func() {
		time.Sleep(30 * time.Millisecond)
		os.Remove(filepath.Join(d, "stop"))
	}()
	start := time.Now()
	got := queue.TypedResumeOutcome(s.dir, 1, true, queue.SeenStamp(d))
	if !strings.Contains(got, "watched again") {
		t.Fatalf("outcome %q, want the gone mark to count", got)
	}
	if took := time.Since(start); took > 800*time.Millisecond {
		t.Fatalf("confirmed after %v, want about the mark poll plus the settle time", took)
	}
}

// ownerResumeRig is the paused Claude Code session #1 resumed by its own owner process, with
// lifecycle.ResumeExec replaced so the test sees the watcher command line instead of becoming it.
func ownerResumeRig(t *testing.T) (*handOverRig, *[]string) {
	t.Helper()
	r := newHandOverRig(t, `{"backend":"tmux","pane":"%5"}`)
	at := time.Date(2026, 11, 3, 9, 0, 0, 0, time.UTC)
	useFakeProcs(t, map[int]fakeProc{
		os.Getpid(): {ppid: 9800001, command: "/tmp/walkie.test", start: lstart(at)},
		9800001:     {ppid: 9800002, command: "/bin/zsh -c walkie resume 1", start: lstart(at)},
		9800002:     {ppid: 9800003, command: "/Users/u/.local/bin/claude", start: lstart(at)},
		9800003:     {ppid: 1, command: "-zsh", start: lstart(at)},
	})
	var ran []string
	old := lifecycle.ResumeExec
	lifecycle.ResumeExec = func(argv []string) error { ran = argv; return nil }
	t.Cleanup(func() { lifecycle.ResumeExec = old })
	return r, &ran
}

// walkie resume N --stream starts the watcher as a stream, and every other call keeps the
// command line it had: a plain resume, resume all and a bad flag never start a stream.
func TestResumePassesStreamToTheWatcher(t *testing.T) {
	owner := []string{"--harness", "Claude Code", "--harness-id", "owner-conversation"}
	t.Run("resume with a number starts the usual watcher", func(t *testing.T) {
		r, ran := ownerResumeRig(t)
		code, out, errOut := runTestCLI(t, r.dir, append([]string{"resume", "1"}, owner...)...)
		if code != 0 || len(*ran) != 4 || (*ran)[1] != "watch" || (*ran)[2] != "1" || (*ran)[3] != "--resumed" {
			t.Fatalf("resume: exit %d (out %q err %q) ran %q, want watch 1 --resumed", code, out, errOut, *ran)
		}
	})
	t.Run("resume with --stream adds it next to --resumed and clears the pause", func(t *testing.T) {
		r, ran := ownerResumeRig(t)
		code, out, errOut := runTestCLI(t, r.dir, append([]string{"resume", "1", "--stream"}, owner...)...)
		if code != 0 || len(*ran) != 5 || (*ran)[1] != "watch" || (*ran)[2] != "1" || (*ran)[3] != "--resumed" || (*ran)[4] != "--stream" {
			t.Fatalf("resume: exit %d (out %q err %q) ran %q, want watch 1 --resumed --stream", code, out, errOut, *ran)
		}
		if _, err := os.Stat(filepath.Join(r.d, "stop")); !os.IsNotExist(err) {
			t.Fatalf("the pause mark stayed: %v", err)
		}
	})
	t.Run("resume with no number and --stream resumes this shell's session", func(t *testing.T) {
		r, ran := ownerResumeRig(t)
		code, out, errOut := runTestCLI(t, r.dir, append([]string{"resume", "--stream"}, owner...)...)
		if code != 0 || len(*ran) != 5 || (*ran)[2] != "1" || (*ran)[4] != "--stream" {
			t.Fatalf("resume: exit %d (out %q err %q) ran %q, want watch 1 --resumed --stream", code, out, errOut, *ran)
		}
	})
	refused := map[string][]string{
		"resume all with --stream":   {"resume", "all", "--stream"},
		"an unknown flag":            {"resume", "1", "--streams"},
		"--stream twice":             {"resume", "1", "--stream", "--stream"},
		"--stream with --detach":     {"resume", "1", "--stream", "--detach"},
		"--detach before --stream":   {"resume", "1", "--detach", "--stream"},
		"--stream before the number": {"resume", "--stream", "1"},
		"--stream with an offer":     {"resume", "1", "--stream", "--offer", "x"},
	}
	for name, args := range refused {
		t.Run("refused: "+name, func(t *testing.T) {
			r, ran := ownerResumeRig(t)
			code, out, errOut := runTestCLI(t, r.dir, args...)
			if code != 2 || len(*ran) != 0 || !strings.Contains(errOut, "usage: walkie resume") {
				t.Fatalf("resume %q: exit %d (out %q err %q) ran %q, want the usage error and no watcher", args, code, out, errOut, *ran)
			}
			// A refused call leaves the pause where it was.
			if _, err := os.Stat(filepath.Join(r.d, "stop")); err != nil {
				t.Fatalf("a refused resume cleared the pause: %v", err)
			}
		})
	}
}

// Codex and OpenCode only come back through a detached watcher, which has no stream, so
// --stream is refused for them and the session stays as it was.
func TestResumeStreamIsRefusedForADetachOnlyHarness(t *testing.T) {
	for _, harness := range []string{"Codex", "OpenCode"} {
		t.Run(harness, func(t *testing.T) {
			r, ran := ownerResumeRig(t)
			statedir.WriteFile(filepath.Join(r.d, "harness"), harness+"\n")
			code, out, errOut := runTestCLI(t, r.dir, "resume", "1", "--stream")
			if code != 2 || len(*ran) != 0 || !strings.Contains(errOut, "usage: walkie resume") {
				t.Fatalf("resume: exit %d (out %q err %q) ran %q, want the usage error and no watcher", code, out, errOut, *ran)
			}
			if _, err := os.Stat(filepath.Join(r.d, "stop")); err != nil {
				t.Fatalf("a refused resume cleared the pause: %v", err)
			}
		})
	}
}

// One claude may own two sessions on purpose (walkie start --new). Both record its process and
// its pane, and a resume handed over for either is still typed into that pane.
func TestOneProcessWithTwoSessionsKeepsItsPane(t *testing.T) {
	const tmux = `{"backend":"tmux","pane":"%5"}`
	r := newHandOverRig(t, tmux)
	// The claude that owns session #1 starts a second session in its own shell.
	at := time.Date(2026, 11, 3, 9, 0, 0, 0, time.UTC)
	useFakeProcs(t, map[int]fakeProc{
		os.Getpid(): {ppid: 9800001, command: "/tmp/walkie.test", start: lstart(at)},
		9800001:     {ppid: 9800002, command: "/bin/zsh -c walkie start --new", start: lstart(at)},
		9800002:     {ppid: 9800003, command: "claude", start: lstart(at)},
		9800003:     {ppid: 1, command: "-zsh", start: lstart(at)},
	})
	paneEnv(t, nil)
	code, out, errOut := runTestCLI(t, r.dir, "start", "--new", "--harness", "Claude Code", "--harness-id", "owner-conversation")
	if code != 0 || strings.TrimSpace(out) != "2" {
		t.Fatalf("start --new: exit %d (out %q err %q), want session 2", code, out, errOut)
	}
	d2 := filepath.Join(r.dir, "sessions", "2")
	if a, b := statedir.SessionFile(r.d, "harness-pid"), statedir.SessionFile(d2, "harness-pid"); a != b {
		t.Fatalf("harness-pid %q and %q, want one process for both", a, b)
	}
	// The pane env is empty in tests, so the pane is written the way a tmux start would.
	statedir.WriteFile(filepath.Join(d2, "pane"), tmux+"\n")
	statedir.WriteFile(filepath.Join(d2, "stop"), "")
	for _, d := range []string{r.d, d2} {
		if _, owned := terminals.PaneOwned(context.Background(), terminals.RealTermRun, d); !owned {
			t.Fatalf("the pane check failed for %s", d)
		}
	}
	if _, handled := r.s.deliverResume(2, d2, "Claude Code"); !handled || len(r.typed) == 0 || !strings.HasSuffix(r.typed[0], "-- /walkie resume 2") {
		t.Fatalf("handled %v typed %q, want /walkie resume 2 typed into the shared pane", handled, r.typed)
	}
}
