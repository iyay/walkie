package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
	"unicode/utf8"

	"walkie/internal/clienv"
	"walkie/internal/delivery"
	"walkie/internal/harnesskit"
	"walkie/internal/platform"
	"walkie/internal/statedir"
	"walkie/internal/watching"
	"walkie/internal/wire"
)

// loopRig is a detach loop with every outside thing replaced: the runs come from a script,
// the waits are written down and not slept, and the notices are collected.
type loopRig struct {
	c       *cli
	out     *bytes.Buffer
	errOut  *bytes.Buffer
	runs    int
	waits   []time.Duration
	notices []string
	// seen is what each run saw of the lease, so a test can tell it stayed between runs.
	seen []bool
}

// newLoopRig builds a rig over a started session and the outcomes its runs will give, one per
// run. A loop that asks for a run the script does not have fails the test.
func newLoopRig(t *testing.T, script ...watching.WatchOutcome) (*loopRig, watching.DetachSeams) {
	t.Helper()
	_, _, dir, _ := watchTestSession(t, "one")
	r := &loopRig{out: &bytes.Buffer{}, errOut: &bytes.Buffer{}}
	r.c = &cli{Env: clienv.Env{Dir: dir, Out: r.out, Err: r.errOut}}
	seams := watching.DetachSeams{
		Run: func(_ context.Context, n int) watching.WatchOutcome {
			r.seen = append(r.seen, clienv.Watched(&r.c.Env, n) && statedir.ReadPID(filepath.Join(r.c.SessionDir(n), "watch.pid")) == os.Getpid())
			if r.runs >= len(script) {
				t.Fatalf("the loop asked for run %d, the script has %d", r.runs+1, len(script))
			}
			r.runs++
			return script[r.runs-1]
		},
		Wait: func(_ context.Context, d time.Duration) {
			r.waits = append(r.waits, d)
			// The lease must still be there while the loop sleeps between runs.
			r.seen = append(r.seen, clienv.Watched(&r.c.Env, 1))
		},
		Notify: func(_ int, text string, _ bool) { r.notices = append(r.notices, text) },
	}
	return r, seams
}

var (
	stoppedRun = watching.WatchOutcome{Kind: watching.WatchStopped}
	ackedRun   = watching.WatchOutcome{Kind: watching.WatchAcked, Confirmed: []string{"item-1"}}
	emptyRun   = watching.WatchOutcome{Kind: watching.WatchNoItems}
	refusedRun = watching.WatchOutcome{Kind: watching.WatchRefused, Refused: []watching.WatchRefusal{{ID: "item-1", Reason: "codex is not installed"}}}
	claimedRun = watching.WatchOutcome{Kind: watching.WatchClaimed, Claimed: []string{"item-1"}}
)

func TestWatchDetachLoopRefusedThenAcceptedKeepsRunningQuietly(t *testing.T) {
	r, seams := newLoopRig(t, refusedRun, refusedRun, ackedRun, stoppedRun)
	if code := watching.DetachLoop(&r.c.Env, context.Background(), 1, seams); code != 0 {
		t.Fatalf("exit %d, want 0", code)
	}
	if want := []time.Duration{5 * time.Second, 30 * time.Second}; fmt.Sprint(r.waits) != fmt.Sprint(want) {
		t.Fatalf("waits %v, want %v", r.waits, want)
	}
	if len(r.notices) != 0 {
		t.Fatalf("a refusal that cleared must send no notice, got %q", r.notices)
	}
	if r.runs != 4 {
		t.Fatalf("runs %d, want 4: the loop must keep going after the retry worked", r.runs)
	}
}

// A refusal that goes on never ends the loop and never makes a notice by itself: the replies
// that were refused enough times are parked by the run, and that run reports them.
func TestWatchDetachLoopRefusalsKeepWaitingAtTheLongestPause(t *testing.T) {
	r, seams := newLoopRig(t, refusedRun, refusedRun, refusedRun, refusedRun, refusedRun, stoppedRun)
	if code := watching.DetachLoop(&r.c.Env, context.Background(), 1, seams); code != 0 {
		t.Fatalf("exit %d, want 0", code)
	}
	if want := []time.Duration{5 * time.Second, 30 * time.Second, 2 * time.Minute, 2 * time.Minute, 2 * time.Minute}; fmt.Sprint(r.waits) != fmt.Sprint(want) {
		t.Fatalf("waits %v, want %v", r.waits, want)
	}
	if len(r.notices) != 0 {
		t.Fatalf("notices %q, want none", r.notices)
	}
}

func TestWatchDetachLoopClaimedElsewhereWaitsAndNeverGivesUp(t *testing.T) {
	script := []watching.WatchOutcome{claimedRun, claimedRun, claimedRun, claimedRun, claimedRun, claimedRun, stoppedRun}
	r, seams := newLoopRig(t, script...)
	if code := watching.DetachLoop(&r.c.Env, context.Background(), 1, seams); code != 0 {
		t.Fatalf("exit %d, want 0", code)
	}
	if len(r.waits) != 6 {
		t.Fatalf("waits %v, want six: a claim has no limit", r.waits)
	}
	for _, d := range r.waits {
		if d != 5*time.Second {
			t.Fatalf("waits %v, want 5 s each", r.waits)
		}
	}
	if len(r.notices) != 0 {
		t.Fatalf("a reply claimed elsewhere must send no notice, got %q", r.notices)
	}
}

func TestWatchDetachLoopStopMarkExitsQuietly(t *testing.T) {
	r, seams := newLoopRig(t, ackedRun, emptyRun, stoppedRun)
	if code := watching.DetachLoop(&r.c.Env, context.Background(), 1, seams); code != 0 {
		t.Fatalf("exit %d, want 0", code)
	}
	if len(r.notices) != 0 {
		t.Fatalf("the stop mark sends no notice, got %q", r.notices)
	}
	if len(r.waits) != 0 {
		t.Fatalf("acked and empty runs run again at once, waits %v", r.waits)
	}
	if !strings.Contains(r.out.String(), "WATCHER STOPPED") {
		t.Fatalf("the log must say WATCHER STOPPED, got %q", r.out.String())
	}
}

func TestWatchDetachLoopIdleSendsOneNoticeAndExitsZero(t *testing.T) {
	r, seams := newLoopRig(t, watching.WatchOutcome{Kind: watching.WatchIdle})
	if code := watching.DetachLoop(&r.c.Env, context.Background(), 1, seams); code != 0 {
		t.Fatalf("exit %d, want 0", code)
	}
	if len(r.notices) != 1 {
		t.Fatalf("notices %q, want exactly one", r.notices)
	}
	if !strings.Contains(r.notices[0], "walkie watch 1 --detach") {
		t.Errorf("notice %q must name the command that starts the watcher again", r.notices[0])
	}
}

func TestWatchDetachLoopErrorSendsOneNoticeAndFails(t *testing.T) {
	line := "WATCHER ERROR: no answer from the walkie daemon: EOF"
	r, seams := newLoopRig(t, watching.WatchOutcome{Kind: watching.WatchError, ErrLine: line})
	if code := watching.DetachLoop(&r.c.Env, context.Background(), 1, seams); code == 0 {
		t.Fatal("a failed run must exit non-zero")
	}
	if len(r.notices) != 1 || !strings.Contains(r.notices[0], line) {
		t.Fatalf("notices %q, want one that carries %q", r.notices, line)
	}
	if !strings.Contains(r.errOut.String(), line) {
		t.Fatalf("the log must carry the error line, got %q", r.errOut.String())
	}
}

func TestWatchDetachLoopHoldsOneLeaseForItsWholeLife(t *testing.T) {
	r, seams := newLoopRig(t, ackedRun, refusedRun, claimedRun, stoppedRun)
	if clienv.Watched(&r.c.Env, 1) {
		t.Fatal("no lease should exist before the loop starts")
	}
	if code := watching.DetachLoop(&r.c.Env, context.Background(), 1, seams); code != 0 {
		t.Fatalf("exit %d, want 0", code)
	}
	if len(r.seen) < 6 {
		t.Fatalf("expected a look at the lease in every run and every wait, got %v", r.seen)
	}
	for i, ok := range r.seen {
		if !ok {
			t.Fatalf("the lease or the watch.pid was missing at look %d (%v)", i, r.seen)
		}
	}
	// The loop is over, so nobody is watching any more.
	if clienv.Watched(&r.c.Env, 1) {
		t.Fatal("the lease must be cleared when the loop ends")
	}
	if _, err := os.Stat(filepath.Join(r.c.SessionDir(1), "watch.pid")); !os.IsNotExist(err) {
		t.Fatalf("watch.pid must be removed when the loop ends: %v", err)
	}
}

func TestWatchDetachLoopRefusedWhileAnotherWatcherHoldsTheLease(t *testing.T) {
	r, seams := newLoopRig(t, stoppedRun)
	// The test's parent process stands in for a live watcher that is not us.
	other := os.Getppid()
	start, _ := platform.ProcessStartIdentity(other)
	data, _ := json.Marshal(clienv.WatchLease{Pid: other, Start: start, Beat: time.Now().Unix()})
	if err := os.WriteFile(clienv.LeasePath(&r.c.Env, 1), append(data, '\n'), 0600); err != nil {
		t.Fatal(err)
	}
	if code := watching.DetachLoop(&r.c.Env, context.Background(), 1, seams); code == 0 {
		t.Fatal("a second watcher must be refused")
	}
	if r.runs != 0 || len(r.notices) != 0 {
		t.Fatalf("a refused loop must run nothing and send nothing: %d runs, %q", r.runs, r.notices)
	}
	if lease, err := clienv.ReadLease(&r.c.Env, 1); err != nil || lease.Pid != other {
		t.Fatalf("the other watcher's lease must stay: %+v %v", lease, err)
	}
}

func TestWatchDetachNoticeGoesToTheGroupAndOnePush(t *testing.T) {
	noPushEnv(t)
	ntfy := newNoticeServer(t)
	_, wa, dir, group := sendTestSession(t)
	topicState(t, dir, "walkie-abc")
	if err := os.WriteFile(filepath.Join(dir, "ntfy-url"), []byte(ntfy.URL+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	c := &cli{Env: clienv.Env{Dir: dir, Out: &out, Err: &out}}
	text := "Reply item-1 may already be with Codex.\nCheck it, then run: walkie replies 1 accepted item-1"
	if !watching.SendNotice(&c.Env, 1, text, true) {
		t.Fatalf("the notice was not sent: %q", out.String())
	}
	want := "text " + group + " *Claude Code:*\n\n" + text
	if len(wa.sent) != 1 || wa.sent[0] != want {
		t.Fatalf("group got %q, want %q", wa.sent, want)
	}
	if !strings.Contains(readSessionFile(t, dir, 1, "sent-ids"), wa.ids[0]) {
		t.Fatalf("the notice id %q must be in sent-ids", wa.ids)
	}
	settleDaemon(t, dir)
	pushes := ntfy.got()
	if len(pushes) != 1 || pushes[0].body != "Reply item-1 may already be with Codex." {
		t.Fatalf("pushes %+v, want one that shows the first line", pushes)
	}
	// A notice that cannot reach the group says so and reports failure.
	os.Remove(filepath.Join(dir, "sessions", "1", "group"))
	if watching.SendNotice(&c.Env, 1, "x", true) {
		t.Fatal("a session with no group cannot take a notice")
	}
}

// noticeSetup starts a session with a working daemon and a push server, and gives back a cli
// that sends through them.
func noticeSetup(t *testing.T) (*cli, *fakeWA, *noticeServer, string) {
	t.Helper()
	noPushEnv(t)
	ntfy := newNoticeServer(t)
	_, wa, dir, _ := sendTestSession(t)
	topicState(t, dir, "walkie-abc")
	if err := os.WriteFile(filepath.Join(dir, "ntfy-url"), []byte(ntfy.URL+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	return &cli{Env: clienv.Env{Dir: dir, Out: io.Discard, Err: io.Discard}}, wa, ntfy, dir
}

func TestWatchDetachNoticeStillPushesWhenTheGroupSendFails(t *testing.T) {
	text := "WATCHER ERROR: the harness stopped answering"
	cases := map[string]func(t *testing.T, c *cli, dir string){
		"daemon socket gone": func(t *testing.T, c *cli, dir string) {
			if err := os.Remove(filepath.Join(dir, "meow.sock")); err != nil {
				t.Fatal(err)
			}
		},
		"daemon answers not ok": func(t *testing.T, c *cli, dir string) {
			// The daemon only sends to groups it knows, so this one is refused.
			other := filepath.Join(dir, "sessions", "1", "group")
			if err := os.WriteFile(other, []byte("999999999999999999@g.us\n"), 0600); err != nil {
				t.Fatal(err)
			}
		},
		"session has no group": func(t *testing.T, c *cli, dir string) {
			if err := os.Remove(filepath.Join(dir, "sessions", "1", "group")); err != nil {
				t.Fatal(err)
			}
		},
	}
	for name, breakIt := range cases {
		t.Run(name, func(t *testing.T) {
			c, wa, ntfy, dir := noticeSetup(t)
			breakIt(t, c, dir)
			if watching.SendNotice(&c.Env, 1, text, true) {
				t.Fatal("a notice the group did not take must report failure")
			}
			if len(wa.sent) != 0 {
				t.Fatalf("nothing may reach the group: %q", wa.sent)
			}
			pushes := ntfy.got()
			if len(pushes) != 1 || pushes[0].body != text {
				t.Fatalf("pushes %+v, want exactly one with the notice text", pushes)
			}
			// The daemon may be off on purpose, so a notice never starts it.
			if _, err := os.Stat(filepath.Join(dir, "meow.sock")); name == "daemon socket gone" && err == nil {
				t.Fatal("SendNotice started a daemon")
			}
		})
	}
}

func TestWatchDetachNoticeSendsNoPushWhenNtfyIsOff(t *testing.T) {
	c, _, ntfy, dir := noticeSetup(t)
	topicState(t, dir, "off")
	if err := os.Remove(filepath.Join(dir, "meow.sock")); err != nil {
		t.Fatal(err)
	}
	if watching.SendNotice(&c.Env, 1, "WATCHER ERROR: x", true) {
		t.Fatal("a notice with no daemon must report failure")
	}
	if got := ntfy.got(); len(got) != 0 {
		t.Fatalf("ntfy is off, but %+v went out", got)
	}
}

func TestWatchDetachNoticeTextsFitAPhoneLine(t *testing.T) {
	long := strings.Repeat("a long reason ", 30)
	c := &cli{}
	cases := map[string]string{
		"refused":   watching.RefusedNotice(&c.Env, 1, "Codex", []watching.WatchRefusal{{ID: strings.Repeat("9", 32), Reason: long}, {ID: "two", Reason: "multi\nline\treason"}}),
		"uncertain": watching.UncertainNotice(&c.Env, 1, "Codex", []string{strings.Repeat("8", 32), "two"}),
		"held":      watching.HeldNotice(&c.Env, 1, []string{strings.Repeat("7", 32), "two"}),
		"error":     watching.ErrorNotice(&c.Env, 1, "WATCHER ERROR: "+long),
		"idle":      watching.IdleNotice(&c.Env, 1),
	}
	for name, text := range cases {
		if k := longLine(text); k > 0 {
			t.Errorf("%s notice has line %d over %d characters:\n%s", name, k, wire.MaxLine, text)
		}
	}
	if strings.Contains(cases["refused"], "multi\nline") {
		t.Errorf("a reason with line breaks must become one line:\n%s", cases["refused"])
	}
}

func TestWatchDetachRefusesAStdoutHarness(t *testing.T) {
	_, _, dir, _ := watchTestSession(t, "one")
	started := false
	old := watching.DetachCmd
	watching.DetachCmd = func(string, int) *exec.Cmd { started = true; return exec.Command("true") }
	t.Cleanup(func() { watching.DetachCmd = old })
	code, out, errOut := runTestCLI(t, dir, "watch", "1", "--detach")
	if code == 0 || started {
		t.Fatalf("a stdout session must be refused before anything starts: exit %d started %v", code, started)
	}
	if !strings.Contains(errOut, "--detach") || strings.Contains(out, "started") {
		t.Fatalf("out %q err %q", out, errOut)
	}
	if _, err := os.Stat(filepath.Join(dir, "sessions", "1", "watch.log")); !os.IsNotExist(err) {
		t.Fatalf("a refused start must leave no log: %v", err)
	}
}

// TestWatchDetachResumeOwnership checks who may start the resumed watcher: a live lease
// keeps the session, while a stale lease and a pid reused by another program do not.
func TestWatchDetachResumeOwnership(t *testing.T) {
	dir := codexTestSession(t)
	stop := filepath.Join(dir, "sessions", "1", "stop")
	if err := os.WriteFile(stop, nil, 0600); err != nil {
		t.Fatal(err)
	}
	started := 0
	old := watching.DetachCmd
	watching.DetachCmd = func(string, int) *exec.Cmd { started++; return exec.Command("true") }
	t.Cleanup(func() { watching.DetachCmd = old })

	// A live watcher owns the session, so a resume must not clear its pause for a second one.
	other := os.Getppid()
	start, _ := platform.ProcessStartIdentity(other)
	lease, _ := json.Marshal(clienv.WatchLease{Pid: other, Start: start, Beat: time.Now().Unix()})
	if err := os.WriteFile(filepath.Join(dir, "sessions", "1", "watch.lease"), append(lease, '\n'), 0600); err != nil {
		t.Fatal(err)
	}
	code, out, errOut := runTestCLI(t, dir, "resume", "1", "--detach")
	if code != 1 || started != 0 || !strings.Contains(errOut, "already has a watcher") {
		t.Fatalf("resume while watched: exit %d started %d (out %q err %q)", code, started, out, errOut)
	}
	if _, err := os.Stat(stop); err != nil {
		t.Fatalf("a refused resume must keep the pause: %v", err)
	}

	// A stale lease and a pid file naming another program are no watcher: the resume goes,
	// and nothing is signalled.
	if err := os.WriteFile(filepath.Join(dir, "sessions", "1", "watch.lease"), []byte(`{"pid":999999,"beat":`+strconv.FormatInt(time.Now().Unix(), 10)+`}`+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "sessions", "1", "watch.pid"), []byte(strconv.Itoa(other)), 0600); err != nil {
		t.Fatal(err)
	}
	code, out, errOut = runTestCLI(t, dir, "resume", "1", "--detach")
	if code != 0 || started != 1 {
		t.Fatalf("resume after a stale lease: exit %d started %d (out %q err %q)", code, started, out, errOut)
	}
	if _, err := os.Stat(stop); !os.IsNotExist(err) {
		t.Fatalf("a resumed session must lose its pause: %v", err)
	}
}

func TestWatchDetachRefusesAStoppedSession(t *testing.T) {
	// A paused session stays paused: a detached watcher would see the mark and quit at once,
	// so the start points at resume instead of printing "started" for a watcher that never runs.
	dir := codexTestSession(t)
	if err := os.WriteFile(filepath.Join(dir, "sessions", "1", "stop"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	started := false
	old := watching.DetachCmd
	watching.DetachCmd = func(string, int) *exec.Cmd { started = true; return exec.Command("true") }
	t.Cleanup(func() { watching.DetachCmd = old })
	code, out, errOut := runTestCLI(t, dir, "watch", "1", "--detach")
	if code == 0 || started {
		t.Fatalf("a paused session must be refused before anything starts: exit %d started %v", code, started)
	}
	if !strings.Contains(errOut, "session #1 is paused") || !strings.Contains(errOut, "walkie resume 1") || strings.Contains(out, "started") {
		t.Fatalf("out %q err %q", out, errOut)
	}
}

func TestWatchDetachRefusedWhenAWatcherAlreadyHoldsTheSession(t *testing.T) {
	dir := codexTestSession(t)
	other := os.Getppid()
	start, _ := platform.ProcessStartIdentity(other)
	data, _ := json.Marshal(clienv.WatchLease{Pid: other, Start: start, Beat: time.Now().Unix()})
	if err := os.WriteFile(filepath.Join(dir, "sessions", "1", "watch.lease"), append(data, '\n'), 0600); err != nil {
		t.Fatal(err)
	}
	started := false
	old := watching.DetachCmd
	watching.DetachCmd = func(string, int) *exec.Cmd { started = true; return exec.Command("true") }
	t.Cleanup(func() { watching.DetachCmd = old })
	code, _, errOut := runTestCLI(t, dir, "watch", "1", "--detach")
	if code == 0 || started {
		t.Fatalf("a watched session must refuse a second watcher: exit %d started %v (%q)", code, started, errOut)
	}
}

// helperExe makes the detached start run this test binary as a harmless stand-in.
func helperExe(t *testing.T) {
	t.Helper()
	old := watching.DetachCmd
	watching.DetachCmd = func(string, int) *exec.Cmd {
		cmd := exec.Command(os.Args[0], "-test.run=^TestWatchDetachChildProcess$")
		cmd.Env = append(os.Environ(), "WALKIE_DETACH_HELPER=1")
		return cmd
	}
	t.Cleanup(func() { watching.DetachCmd = old })
}

// TestWatchDetachChildProcess is the stand-in child. In a normal run it does nothing.
func TestWatchDetachChildProcess(t *testing.T) {
	if os.Getenv("WALKIE_DETACH_HELPER") != "1" {
		return
	}
	group, _ := syscall.Getpgid(0)
	fmt.Fprintf(os.Stdout, "helper out pgid=%d pid=%d\n", group, os.Getpid())
	fmt.Fprintln(os.Stderr, "helper err line")
}

func TestWatchDetachStartsTheChildInItsOwnSessionWithALog(t *testing.T) {
	helperExe(t)
	dir := codexTestSession(t)
	logPath := filepath.Join(dir, "sessions", "1", "watch.log")
	if err := os.WriteFile(logPath, []byte("older line\n"), 0600); err != nil {
		t.Fatal(err)
	}
	code, out, errOut := runTestCLI(t, dir, "watch", "1", "--detach")
	if code != 0 {
		t.Fatalf("exit %d (%q %q)", code, out, errOut)
	}
	var pid int
	if _, err := fmt.Sscanf(out, "started %d\n", &pid); err != nil || pid <= 0 {
		t.Fatalf("out %q, want %q", out, "started <pid>")
	}
	// The child ends by itself. Wait for its last line, then for the process to be gone.
	deadline := time.Now().Add(15 * time.Second)
	var logged string
	for time.Now().Before(deadline) {
		data, _ := os.ReadFile(logPath)
		logged = string(data)
		if strings.Contains(logged, "helper err line") && strings.Contains(logged, "helper out") {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	for time.Now().Before(deadline) && statedir.ProcessAlive(pid) {
		time.Sleep(20 * time.Millisecond)
	}
	if statedir.ProcessAlive(pid) {
		syscall.Kill(pid, syscall.SIGKILL)
		t.Fatalf("the stand-in child %d did not end", pid)
	}
	if !strings.HasPrefix(logged, "older line\n") {
		t.Errorf("the log must be appended to, not cut: %q", logged)
	}
	if !strings.Contains(logged, "helper out") || !strings.Contains(logged, "helper err line") {
		t.Fatalf("both stdout and stderr must land in watch.log: %q", logged)
	}
	// Starting a new session makes the child the leader of a process group of its own, so its
	// group id is its pid. A child that only shared our terminal session would keep our group.
	if want := fmt.Sprintf("pgid=%d pid=%d", pid, pid); !strings.Contains(logged, want) {
		t.Fatalf("the child must run in a new session of its own (%s): %q", want, logged)
	}
}

func TestWatchDetachChildRunsTheLoopAndEndsOnTheStopMark(t *testing.T) {
	fasterWatch(t)
	dir := codexTestSession(t)
	if err := os.WriteFile(filepath.Join(dir, "sessions", "1", "stop"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	code, out, errOut := runTestCLI(t, dir, "watch", "1", "--detach-child")
	if code != 0 {
		t.Fatalf("exit %d (%q %q)", code, out, errOut)
	}
	if !strings.Contains(out, "WATCHER STOPPED") {
		t.Fatalf("out %q must say WATCHER STOPPED", out)
	}
	c := &cli{Env: clienv.Env{Dir: dir}}
	if clienv.Watched(&c.Env, 1) {
		t.Fatal("the lease must be cleared after the child ends")
	}
	if got := queuedIDs(t, dir); len(got) != 1 {
		t.Fatalf("a stop must hand nothing over and keep the queue, got %v", got)
	}
}

func TestWatchDetachFlagsAreChecked(t *testing.T) {
	_, _, dir, _ := watchTestSession(t, "one")
	for _, args := range [][]string{
		{"watch", "--detach"},
		{"watch", "1", "--detach", "--once"},
		{"watch", "1", "--detach", "--detach-child"},
	} {
		if code, _, errOut := runTestCLI(t, dir, args...); code != 2 || !strings.Contains(errOut, "usage: walkie watch") {
			t.Errorf("%v: exit %d err %q, want a usage error", args, code, errOut)
		}
	}
}

var retryFailureRun = watching.WatchOutcome{Kind: watching.WatchError, Retry: true, ErrLine: "WATCHER ERROR: no answer from the walkie daemon: EOF"}

func TestWatchDetachLoopRetriesWalkieSideFailuresQuietly(t *testing.T) {
	r, seams := newLoopRig(t, retryFailureRun, retryFailureRun, retryFailureRun, ackedRun, retryFailureRun, stoppedRun)
	if code := watching.DetachLoop(&r.c.Env, context.Background(), 1, seams); code != 0 {
		t.Fatalf("exit %d, want 0: the watcher must outlive the failures (errors %q)", code, r.errOut.String())
	}
	if want := secs(1, 2, 4, 1); !reflect.DeepEqual(r.waits, want) {
		t.Errorf("waits %v, want %v: they double and a batch that gets through starts them over", r.waits, want)
	}
	if len(r.notices) != 0 {
		t.Errorf("notices %q, want none for a short failure", r.notices)
	}
	for i, ok := range r.seen {
		if !ok {
			t.Fatalf("the lease or the watch.pid was missing at look %d (%v)", i, r.seen)
		}
	}
}

// Eight failures take the fake clock to 2 minutes: one alarm with one push, then one
// "connected again" message in the group and no more push.
func TestWatchDetachLoopAlarmsOnceAndSaysWhenBack(t *testing.T) {
	_, wa, dir, _ := watchTestSession(t, "one")
	ntfy := pushTo(t, dir)
	wa.sent, wa.ids = nil, nil
	rig := newRetryRig(t)
	script := []watching.WatchOutcome{}
	for i := 0; i < 8; i++ {
		script = append(script, retryFailureRun)
	}
	script = append(script, ackedRun, retryFailureRun, stoppedRun)
	runs := 0
	seams := watching.DetachSeams{
		Run: func(ctx context.Context, _ int) watching.WatchOutcome {
			if runs >= len(script) {
				t.Fatalf("the loop asked for run %d, the script has %d", runs+1, len(script))
			}
			runs++
			// Run 9 is a wait that gets a keepalive: the daemon answered, so the group must
			// hear that the watcher is back before this wait ends.
			if runs == 9 {
				watching.ReachedFrom(ctx)()
				if n := countContaining(wa.sent, "connected again"); n != 1 {
					t.Errorf("group messages %q: %d say connected again before the batch ended, want one", wa.sent, n)
				}
			}
			return script[runs-1]
		},
		Wait:   func(_ context.Context, d time.Duration) { rig.pause(d) },
		Notify: func(int, string, bool) { t.Error("a retry must use its own notices, not the ending notice") },
	}
	c := &cli{Env: clienv.Env{Dir: dir, Out: io.Discard, Err: io.Discard}}
	if code := watching.DetachLoop(&c.Env, context.Background(), 1, seams); code != 0 {
		t.Fatalf("exit %d, want 0", code)
	}
	if want := secs(1, 2, 4, 8, 16, 32, 57, 60, 1); !reflect.DeepEqual(rig.waits(), want) {
		t.Errorf("waits %v, want %v", rig.waits(), want)
	}
	if pushes := ntfy.got(); len(pushes) != 1 || pushes[0].priority != "high" {
		t.Errorf("pushes %+v, want exactly one loud push", pushes)
	}
	if n := countContaining(wa.sent, "cannot reach the walkie daemon"); n != 1 {
		t.Errorf("group messages %q: %d are the alarm, want one", wa.sent, n)
	}
	if n := countContaining(wa.sent, "connected again"); n != 1 {
		t.Errorf("group messages %q: %d say connected again, want one", wa.sent, n)
	}
}

// The user turned the daemon off: the detached watcher ends with the daemon-off line, as a
// notice that is no emergency, and does not wait for a daemon that stays off.
func TestWatchDetachLoopEndsWithTheDaemonOffLine(t *testing.T) {
	r, seams := newLoopRig(t, retryFailureRun)
	os.WriteFile(filepath.Join(r.c.Dir, "meow-off"), nil, 0600)
	var emergencies []bool
	seams.Notify = func(_ int, text string, emergency bool) {
		r.notices = append(r.notices, text)
		emergencies = append(emergencies, emergency)
	}
	if code := watching.DetachLoop(&r.c.Env, context.Background(), 1, seams); code != 3 {
		t.Fatalf("exit %d, want 3", code)
	}
	if !strings.Contains(r.errOut.String(), offLine) {
		t.Errorf("log %q, want the line %q", r.errOut.String(), offLine)
	}
	if len(r.notices) != 1 || !strings.Contains(r.notices[0], platform.ErrMeowOff.Error()) || emergencies[0] {
		t.Errorf("notices %q emergency %v, want one that carries the daemon-off text and is no emergency", r.notices, emergencies)
	}
	if len(r.waits) != 0 {
		t.Errorf("waits %v, want none", r.waits)
	}
}

// parkRig is the real detach loop over a real queue, with a stand-in harness. Only the waits
// and the notices are replaced, so a test sees what the loop really does with a reply that
// needs a person.
type parkRig struct {
	s   *server
	wa  *fakeWA
	c   *cli
	dir string
	out *bytes.Buffer
	// calls is every reply the harness was asked to take, in order.
	calls   []delivery.Routed
	waits   []time.Duration
	notices []string
	// emergency is the flag each notice went out with.
	emergency []bool
	runs      int
	// stopAfter is the number of real runs before the stand-in answers "stopped".
	stopAfter int
	// before runs ahead of each real run, with the run's number, so a test can act between runs.
	before func(run int)
}

// harnessScript answers each handoff by its reply id and how many times that reply was tried.
type harnessScript func(item delivery.Routed, try int) (delivery.Admission, error)

// newParkRig starts a session with item-1 in its queue and builds a detach loop whose harness
// answers like the script.
func newParkRig(t *testing.T, answer harnessScript) (*parkRig, watching.DetachSeams) {
	t.Helper()
	oldPoll := watching.WatchPoll
	watching.WatchPoll = 5 * time.Millisecond
	t.Cleanup(func() { watching.WatchPoll = oldPoll })
	s, wa, dir, _ := watchTestSession(t, "one")
	r := &parkRig{s: s, wa: wa, dir: dir, out: &bytes.Buffer{}, stopAfter: 1}
	r.c = &cli{Env: clienv.Env{Dir: dir, Out: r.out, Err: r.out}}
	tries := map[string]int{}
	harness := scriptedAdapter(func(_ context.Context, item delivery.Routed, rec delivery.Record) (delivery.Admission, error) {
		item.Text = rec.Text
		r.calls = append(r.calls, item)
		tries[item.ID]++
		return answer(item, tries[item.ID])
	})
	real := watching.DetachRun(&r.c.Env, func(int) harnesskit.Adapter { return harness })
	seams := watching.DetachSeams{
		Run: func(ctx context.Context, n int) watching.WatchOutcome {
			r.runs++
			if r.before != nil {
				r.before(r.runs)
			}
			if r.runs > r.stopAfter {
				return watching.WatchOutcome{Kind: watching.WatchStopped}
			}
			// The daemon may not have seen the last wait close yet and refuse the new one. That
			// is its timing, not something under test, so ask again before the loop sees it.
			for {
				o := real(ctx, n)
				if !o.Retry || ctx.Err() != nil {
					return o
				}
				time.Sleep(time.Millisecond)
			}
		},
		Wait: func(_ context.Context, d time.Duration) { r.waits = append(r.waits, d) },
		Notify: func(_ int, text string, emergency bool) {
			r.notices = append(r.notices, text)
			r.emergency = append(r.emergency, emergency)
		},
	}
	return r, seams
}

// scriptedAdapter turns a function into a harness.
type scriptedAdapter func(context.Context, delivery.Routed, delivery.Record) (delivery.Admission, error)

func (f scriptedAdapter) Admit(ctx context.Context, item delivery.Routed, rec delivery.Record) (delivery.Admission, error) {
	return f(ctx, item, rec)
}

// queueReply puts one more reply in the session's queue.
func (r *parkRig) queueReply(id, text string) {
	r.s.q.Append(r.s.dir, delivery.Routed{N: 1, Kind: "ORDER", ID: id, Time: time.Now().Unix(), Text: text})
}

// state is where one reply's delivery record stands.
func (r *parkRig) state(t *testing.T, id string) delivery.Admission {
	t.Helper()
	rec, err := delivery.NewStore(r.dir).Load(1, id)
	if err != nil {
		t.Fatalf("no record for %s: %v", id, err)
	}
	return rec.State
}

// run starts the loop and fails the test when it does not end by itself.
func (r *parkRig) run(t *testing.T, seams watching.DetachSeams) int {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return watching.DetachLoop(&r.c.Env, ctx, 1, seams)
}

func TestDetachLoopParksUncertainReplyAndDeliversTheNext(t *testing.T) {
	r, seams := newParkRig(t, func(item delivery.Routed, _ int) (delivery.Admission, error) {
		if item.ID == "item-1" {
			return delivery.AdmissionUncertain, nil
		}
		return delivery.AdmissionConfirmed, nil
	})
	r.queueReply("item-2", "two")
	r.stopAfter = 2
	// A reply that comes after the problem one must still get through.
	r.before = func(run int) {
		if run == 2 {
			r.queueReply("item-3", "three")
		}
	}
	if code := r.run(t, seams); code != 0 {
		t.Fatalf("exit %d, want 0 (log %q)", code, r.out.String())
	}
	if r.runs != 3 {
		t.Fatalf("runs %d, want 3: an uncertain reply must not stop the loop (log %q)", r.runs, r.out.String())
	}
	for id, want := range map[string]delivery.Admission{"item-1": delivery.AdmissionUncertain, "item-2": delivery.AdmissionConfirmed, "item-3": delivery.AdmissionConfirmed} {
		if got := r.state(t, id); got != want {
			t.Errorf("%s is %s, want %s", id, got, want)
		}
	}
	if ids := queuedIDs(t, r.dir); len(ids) != 0 {
		t.Errorf("the queue still holds %v: a parked reply must not keep the batch", ids)
	}
	if len(r.notices) != 1 || !strings.Contains(r.notices[0], "walkie replies 1 accepted item-1") {
		t.Fatalf("notices %q, want exactly one that names item-1 and accepted", r.notices)
	}
	if !r.emergency[0] {
		t.Errorf("an uncertain reply is an emergency push")
	}
	if strings.Contains(r.out.String(), "WATCHER STOPPED: a reply") {
		t.Errorf("the log %q says the watcher stopped on a reply", r.out.String())
	}
}

func TestDetachNoticesSayTheWatcherStaysOn(t *testing.T) {
	c := &cli{}
	cases := map[string]string{
		"uncertain": watching.UncertainNotice(&c.Env, 1, "Codex", []string{"item-1"}),
		"refused":   watching.RefusedNotice(&c.Env, 1, "Codex", []watching.WatchRefusal{{ID: "item-1", Reason: "no"}}),
		"held":      watching.HeldNotice(&c.Env, 1, []string{"item-1"}),
	}
	for name, text := range cases {
		if !strings.Contains(strings.ToLower(text), "stays on") {
			t.Errorf("%s notice %q must say the watcher stays on", name, text)
		}
		if strings.Contains(text, "stopped.") || strings.Contains(text, "I stopped") {
			t.Errorf("%s notice %q must not say the watcher stopped", name, text)
		}
	}
	if !strings.Contains(cases["uncertain"], "walkie replies 1 retry item-1") {
		t.Errorf("uncertain notice %q must offer retry as well as accepted", cases["uncertain"])
	}
	if !strings.Contains(cases["refused"], "walkie replies 1 retry item-1") || strings.Contains(cases["refused"], "accepted") {
		t.Errorf("refused notice %q must offer retry and never accepted", cases["refused"])
	}
}

func TestDetachLoopParksAReplyRefusedFourTimes(t *testing.T) {
	r, seams := newParkRig(t, func(item delivery.Routed, _ int) (delivery.Admission, error) {
		if item.ID == "item-1" {
			return delivery.AdmissionQueued, errors.New("codex is not installed")
		}
		return delivery.AdmissionConfirmed, nil
	})
	r.queueReply("item-2", "two")
	r.stopAfter = 5
	r.before = func(run int) {
		switch run {
		case 4:
			if len(r.notices) != 0 {
				t.Errorf("notices %q before the fourth refusal, want none", r.notices)
			}
		case 5:
			// A reply that comes after the parked one must still get through.
			r.queueReply("item-3", "three")
		}
	}
	if code := r.run(t, seams); code != 0 {
		t.Fatalf("exit %d, want 0 (log %q)", code, r.out.String())
	}
	if want := []time.Duration{5 * time.Second, 30 * time.Second, 2 * time.Minute}; fmt.Sprint(r.waits) != fmt.Sprint(want) {
		t.Fatalf("waits %v, want %v", r.waits, want)
	}
	if got := r.state(t, "item-1"); got != delivery.AdmissionRefused {
		t.Errorf("item-1 is %s, want refused", got)
	}
	if got := r.state(t, "item-3"); got != delivery.AdmissionConfirmed {
		t.Errorf("item-3 is %s: a parked reply held back the one after it", got)
	}
	if ids := queuedIDs(t, r.dir); len(ids) != 0 {
		t.Errorf("the queue still holds %v", ids)
	}
	if len(r.notices) != 1 {
		t.Fatalf("notices %q, want exactly one", r.notices)
	}
	n := r.notices[0]
	if !strings.Contains(n, "item-1") || !strings.Contains(n, "codex is not installed") || !strings.Contains(n, "walkie replies 1 retry item-1") {
		t.Errorf("notice %q must name the id, the reason and retry", n)
	}
	if strings.Contains(n, "accepted") || !r.emergency[0] {
		t.Errorf("notice %q (emergency %v): never offer accepted, and push as an emergency", n, r.emergency)
	}
	tries := 0
	for _, c := range r.calls {
		if c.ID == "item-1" {
			tries++
		}
	}
	if tries != 4 {
		t.Errorf("item-1 was tried %d times, want 4", tries)
	}
}

func TestDetachLoopParksAHeldReplyInItsRerouteRecord(t *testing.T) {
	var r *parkRig
	r, seams := newParkRig(t, func(item delivery.Routed, _ int) (delivery.Admission, error) {
		if item.ID != "item-1" {
			return delivery.AdmissionConfirmed, nil
		}
		// What the Codex adapter does for a stopped thread: keep the whole item in its own record.
		_, err := delivery.NewRerouteStore(r.dir).Hold(item, delivery.RerouteOrigin{Session: 1, Thread: "t-1", Home: "/h"})
		return delivery.AdmissionHeld, err
	})
	r.queueReply("item-2", "two")
	r.stopAfter = 1
	if code := r.run(t, seams); code != 0 {
		t.Fatalf("exit %d, want 0 (log %q)", code, r.out.String())
	}
	if r.runs != 2 {
		t.Fatalf("runs %d, want 2: a held reply must not stop the loop (log %q)", r.runs, r.out.String())
	}
	if got := r.state(t, "item-2"); got != delivery.AdmissionConfirmed {
		t.Errorf("item-2 is %s, want confirmed", got)
	}
	if ids := queuedIDs(t, r.dir); len(ids) != 0 {
		t.Errorf("the queue still holds %v: the held reply must not keep the batch", ids)
	}
	if len(r.notices) != 1 || !strings.Contains(r.notices[0], "item-1") || !strings.Contains(r.notices[0], "walkie reroute list") || r.emergency[0] {
		t.Fatalf("notices %q (emergency %v), want one naming item-1 that follows the push setting", r.notices, r.emergency)
	}
	// With the queue empty, walkie reroute still has everything it needs.
	code, out, _ := runTestCLI(t, r.dir, "reroute", "list")
	if code != 0 || !strings.Contains(out, "item-1 · held") || !strings.Contains(out, "one") {
		t.Fatalf("reroute list: exit %d, out %q, want the held reply with its text", code, out)
	}
	// A retry of a held reply goes back to the user's choice, not to the harness.
	if code, out, _ := runTestCLI(t, r.dir, "replies", "1", "retry", "item-1"); code != 0 || !strings.Contains(out, "held for another session") {
		t.Fatalf("replies retry: exit %d, out %q", code, out)
	}
	if got := r.state(t, "item-1"); got != delivery.AdmissionHeld {
		t.Errorf("item-1 is %s after a retry, want it still held", got)
	}
}

// A parked reply whose batch was not dropped (the ack was lost, or another reply was still
// being handed over) comes back on the next wait. It must be skipped with no new notice and
// no new handoff, and the replies around it must still go through.
func TestDetachLoopSkipsParkedRepliesThatComeBack(t *testing.T) {
	for _, state := range []delivery.Admission{delivery.AdmissionUncertain, delivery.AdmissionRefused, delivery.AdmissionHeld} {
		t.Run(string(state), func(t *testing.T) {
			r, seams := newParkRig(t, func(delivery.Routed, int) (delivery.Admission, error) { return delivery.AdmissionConfirmed, nil })
			r.queueReply("item-2", "two")
			store := delivery.NewStore(r.dir)
			if err := store.Begin(delivery.Record{Session: 1, Source: "item-1", Harness: "Claude Code", Text: "one"}); err != nil {
				t.Fatal(err)
			}
			// The detached watcher parked this reply earlier, and its record says so.
			if err := store.Park(1, "item-1", state, "parked earlier"); err != nil {
				t.Fatal(err)
			}
			if code := r.run(t, seams); code != 0 {
				t.Fatalf("exit %d, want 0 (log %q)", code, r.out.String())
			}
			if len(r.notices) != 0 {
				t.Errorf("notices %q, want none for a reply parked earlier", r.notices)
			}
			if len(r.calls) != 1 || r.calls[0].ID != "item-2" {
				t.Errorf("handoffs %v, want only item-2", r.calls)
			}
			if got := r.state(t, "item-1"); got != state {
				t.Errorf("item-1 is %s, want it left %s", got, state)
			}
			if ids := queuedIDs(t, r.dir); len(ids) != 0 {
				t.Errorf("the queue still holds %v", ids)
			}
		})
	}
}

// A reply parked while another reply of its batch is still claimed gets its notice in that
// run, even though the batch comes back; the run after it sends nothing more.
func TestDetachLoopNoticesAParkedReplyOnceWhenTheBatchComesBack(t *testing.T) {
	r, seams := newParkRig(t, func(item delivery.Routed, _ int) (delivery.Admission, error) {
		if item.ID == "item-1" {
			return delivery.AdmissionUncertain, nil
		}
		return delivery.AdmissionConfirmed, nil
	})
	r.queueReply("item-2", "two")
	release, err := delivery.NewStore(r.dir).Claim(1, "item-2")
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	r.stopAfter = 2
	r.before = func(run int) {
		if run == 2 {
			release()
		}
	}
	if code := r.run(t, seams); code != 0 {
		t.Fatalf("exit %d, want 0 (log %q)", code, r.out.String())
	}
	if len(r.notices) != 1 {
		t.Fatalf("notices %q, want exactly one across both runs", r.notices)
	}
	if fmt.Sprint(r.waits) != fmt.Sprint([]time.Duration{watching.ClaimedWait}) {
		t.Errorf("waits %v, want one wait for the claimed reply", r.waits)
	}
	if got := r.state(t, "item-2"); got != delivery.AdmissionConfirmed {
		t.Errorf("item-2 is %s, want confirmed once the claim is gone", got)
	}
	if ids := queuedIDs(t, r.dir); len(ids) != 0 {
		t.Errorf("the queue still holds %v", ids)
	}
	if len(r.calls) != 2 {
		t.Errorf("handoffs %v, want item-1 once and item-2 once", r.calls)
	}
}

func TestDetachLoopHandsOverARetriedReplyFromItsStoredTextBeforeTheNextWait(t *testing.T) {
	r, seams := newParkRig(t, func(item delivery.Routed, try int) (delivery.Admission, error) {
		if item.ID == "item-1" && try == 1 {
			return delivery.AdmissionUncertain, nil
		}
		return delivery.AdmissionConfirmed, nil
	})
	r.stopAfter = 2
	r.before = func(run int) {
		if run != 2 {
			return
		}
		if code, out, errOut := runTestCLI(t, r.dir, "replies", "1", "retry", "item-1"); code != 0 {
			t.Fatalf("replies retry: exit %d, out %q, err %q", code, out, errOut)
		}
		// Something to wait for, so the run can end once the retried reply is handed over.
		r.queueReply("item-2", "two")
	}
	if code := r.run(t, seams); code != 0 {
		t.Fatalf("exit %d, want 0 (log %q)", code, r.out.String())
	}
	var order []string
	for _, c := range r.calls {
		order = append(order, c.ID)
	}
	if want := []string{"item-1", "item-1", "item-2"}; !reflect.DeepEqual(order, want) {
		t.Fatalf("handoffs %v, want %v: the retried reply goes before the next wait", order, want)
	}
	again := r.calls[1]
	if again.Text != "one" || again.Kind != "ORDER" {
		t.Errorf("the retried reply reached the harness as %+v, want its stored text and kind", again)
	}
	if got := r.state(t, "item-1"); got != delivery.AdmissionConfirmed {
		t.Errorf("item-1 is %s, want confirmed", got)
	}
	if len(r.notices) != 1 {
		t.Errorf("notices %q, want only the one from when it was parked", r.notices)
	}
}

func TestDetachLoopHandsNothingOverForAnAcceptedReply(t *testing.T) {
	r, seams := newParkRig(t, func(item delivery.Routed, _ int) (delivery.Admission, error) {
		if item.ID == "item-1" {
			return delivery.AdmissionUncertain, nil
		}
		return delivery.AdmissionConfirmed, nil
	})
	r.stopAfter = 2
	r.before = func(run int) {
		if run != 2 {
			return
		}
		if code, _, _ := runTestCLI(t, r.dir, "replies", "1", "accepted", "item-1"); code != 0 {
			t.Fatalf("replies accepted: exit %d", code)
		}
		r.queueReply("item-2", "two")
	}
	if code := r.run(t, seams); code != 0 {
		t.Fatalf("exit %d, want 0 (log %q)", code, r.out.String())
	}
	var order []string
	for _, c := range r.calls {
		order = append(order, c.ID)
	}
	if want := []string{"item-1", "item-2"}; !reflect.DeepEqual(order, want) {
		t.Fatalf("handoffs %v, want %v: accepted must hand nothing over", order, want)
	}
}

// A retry gives the reply a fresh count: one more refusal waits and tries again, it does not
// park the reply a second time.
func TestDetachLoopRetriedRefusedReplyGetsFourFreshTries(t *testing.T) {
	r, seams := newParkRig(t, func(item delivery.Routed, try int) (delivery.Admission, error) {
		if item.ID == "item-1" && try != 6 {
			return delivery.AdmissionQueued, errors.New("codex is not installed")
		}
		return delivery.AdmissionConfirmed, nil
	})
	r.stopAfter = 6
	r.before = func(run int) {
		switch run {
		case 5:
			if got := r.state(t, "item-1"); got != delivery.AdmissionRefused {
				t.Fatalf("item-1 is %s before the retry, want refused", got)
			}
			if code, _, _ := runTestCLI(t, r.dir, "replies", "1", "retry", "item-1"); code != 0 {
				t.Fatalf("replies retry: exit %d", code)
			}
			// The refused retry ends this run, so this reply waits for the next one.
			r.queueReply("item-2", "two")
		case 6:
			if got := r.state(t, "item-1"); got != delivery.AdmissionQueued {
				t.Fatalf("item-1 is %s after one more refusal, want queued: the count starts over", got)
			}
			if len(r.notices) != 1 {
				t.Fatalf("notices %q after one more refusal, want still the one", r.notices)
			}
			r.queueReply("item-3", "three")
		}
	}
	if code := r.run(t, seams); code != 0 {
		t.Fatalf("exit %d, want 0 (log %q)", code, r.out.String())
	}
	// The first batch's three refusals wait, then the refused retry waits the first backoff
	// again: parking it started the count over.
	if want := []time.Duration{5 * time.Second, 30 * time.Second, 2 * time.Minute, 5 * time.Second}; fmt.Sprint(r.waits) != fmt.Sprint(want) {
		t.Errorf("waits %v, want %v", r.waits, want)
	}
	if got := r.state(t, "item-1"); got != delivery.AdmissionConfirmed {
		t.Errorf("item-1 is %s, want confirmed on the sixth try", got)
	}
}

// An older watcher, or a foreground run, can leave a reply uncertain or refused with its queue
// item still in the queue and no parked mark. The detached loop drops that item, so it must
// set the reply aside first, tell the user once, and let walkie replies retry hand it over.
func TestDetachLoopParksAnUnparkedWaitingReplyBeforeDroppingItsQueueItem(t *testing.T) {
	for _, state := range []delivery.Admission{delivery.AdmissionUncertain, delivery.AdmissionRefused} {
		t.Run(string(state), func(t *testing.T) {
			r, seams := newParkRig(t, func(delivery.Routed, int) (delivery.Admission, error) { return delivery.AdmissionConfirmed, nil })
			store := delivery.NewStore(r.dir)
			if err := store.Begin(delivery.Record{Session: 1, Source: "item-1", Harness: "Claude Code", Text: "one"}); err != nil {
				t.Fatal(err)
			}
			if err := store.Mark(1, "item-1", state, "left by an older watcher"); err != nil {
				t.Fatal(err)
			}
			r.stopAfter = 2
			r.before = func(run int) {
				if run != 2 {
					return
				}
				rec, err := store.Load(1, "item-1")
				if err != nil {
					t.Fatal(err)
				}
				if !rec.Parked || rec.State != state {
					t.Fatalf("item-1 is %s (parked %v) after the first run, want %s and parked", rec.State, rec.Parked, state)
				}
				if len(r.notices) != 1 || !strings.Contains(r.notices[0], "item-1") || !strings.Contains(r.notices[0], "walkie replies 1 retry item-1") || !r.emergency[0] {
					t.Fatalf("notices %q (emergency %v), want one emergency notice naming item-1 and its retry", r.notices, r.emergency)
				}
				if len(r.calls) != 0 {
					t.Fatalf("handoffs %v, want none: a reply that waits for a person is not sent again by itself", r.calls)
				}
				if code, out, errOut := runTestCLI(t, r.dir, "replies", "1", "retry", "item-1"); code != 0 {
					t.Fatalf("replies retry: exit %d, out %q, err %q", code, out, errOut)
				}
				// Something to wait for, so the run can end once the retried reply is handed over.
				r.queueReply("item-2", "two")
			}
			if code := r.run(t, seams); code != 0 {
				t.Fatalf("exit %d, want 0 (log %q)", code, r.out.String())
			}
			var order []string
			for _, c := range r.calls {
				order = append(order, c.ID)
			}
			if want := []string{"item-1", "item-2"}; !reflect.DeepEqual(order, want) {
				t.Fatalf("handoffs %v, want %v: the retry must reach the harness", order, want)
			}
			if r.calls[0].Text != "one" {
				t.Errorf("the retried reply reached the harness as %q, want its stored text", r.calls[0].Text)
			}
			if got := r.state(t, "item-1"); got != delivery.AdmissionConfirmed {
				t.Errorf("item-1 is %s, want confirmed", got)
			}
			if len(r.notices) != 1 {
				t.Errorf("notices %q, want only the one from when it was set aside", r.notices)
			}
		})
	}
}

// A reply that was set aside once and runs again must not be set aside twice: the second run
// sees the parked mark and says nothing more.
func TestDetachLoopSetsAnUnparkedReplyAsideOnlyOnce(t *testing.T) {
	r, seams := newParkRig(t, func(delivery.Routed, int) (delivery.Admission, error) { return delivery.AdmissionConfirmed, nil })
	store := delivery.NewStore(r.dir)
	if err := store.Begin(delivery.Record{Session: 1, Source: "item-1", Harness: "Claude Code", Text: "one"}); err != nil {
		t.Fatal(err)
	}
	if err := store.Mark(1, "item-1", delivery.AdmissionUncertain, "left by an older watcher"); err != nil {
		t.Fatal(err)
	}
	r.stopAfter = 2
	r.before = func(run int) {
		if run == 2 {
			// The same item comes back, as it does when an ack is lost.
			r.queueReply("item-1", "one")
		}
	}
	if code := r.run(t, seams); code != 0 {
		t.Fatalf("exit %d, want 0 (log %q)", code, r.out.String())
	}
	if len(r.notices) != 1 {
		t.Errorf("notices %q, want exactly one", r.notices)
	}
	if len(r.calls) != 0 {
		t.Errorf("handoffs %v, want none", r.calls)
	}
}

// A retried reply the harness refuses again backs off and is tried again with no new message,
// because a parked reply has no queue item to wake the wait. The refusals are counted per
// reply, so it is parked again on its fourth refusal, with a new notice.
func TestDetachLoopRefusedRetryBacksOffAndParksAgainAtFour(t *testing.T) {
	r, seams := newParkRig(t, func(item delivery.Routed, try int) (delivery.Admission, error) {
		if item.ID == "item-1" && try > 1 {
			return delivery.AdmissionQueued, errors.New("codex is not installed")
		}
		if item.ID == "item-1" {
			return delivery.AdmissionUncertain, nil
		}
		return delivery.AdmissionConfirmed, nil
	})
	// Run 1 parks item-1, runs 2 to 5 are its four refused retries, run 6 stops.
	r.stopAfter = 5
	r.before = func(run int) {
		if run == 2 {
			if code, _, _ := runTestCLI(t, r.dir, "replies", "1", "retry", "item-1"); code != 0 {
				t.Fatalf("replies retry: exit %d", code)
			}
		}
	}
	if code := r.run(t, seams); code != 0 {
		t.Fatalf("exit %d, want 0 (log %q)", code, r.out.String())
	}
	tries := 0
	for _, c := range r.calls {
		if c.ID == "item-1" {
			tries++
		}
	}
	if tries != 5 {
		t.Errorf("item-1 was handed over %d times, want 5: once, then four retries with no new message", tries)
	}
	if want := []time.Duration{5 * time.Second, 30 * time.Second, 2 * time.Minute}; fmt.Sprint(r.waits) != fmt.Sprint(want) {
		t.Errorf("waits %v, want %v: each refused retry waits before the next try", r.waits, want)
	}
	rec, err := delivery.NewStore(r.dir).Load(1, "item-1")
	if err != nil {
		t.Fatal(err)
	}
	if rec.State != delivery.AdmissionRefused || !rec.Parked || rec.Refusals != 4 {
		t.Errorf("item-1 is %s (parked %v, refusals %d), want refused, parked, 4 refusals", rec.State, rec.Parked, rec.Refusals)
	}
	if len(r.notices) != 2 || !strings.Contains(r.notices[1], "could not hand a reply") {
		t.Errorf("notices %q, want the uncertain one, then one refused notice at the fourth refusal", r.notices)
	}
}

// The foreground watcher (Claude Code, omp) never parks: it keeps the batch until the agent
// has settled every reply, so nothing the agent has not seen is dropped.
func TestWatchForegroundNeverAcksABatchWithAnUnconfirmedReply(t *testing.T) {
	cases := []struct {
		name string
		// prior is the state of item-1's record before the watcher starts; empty means none.
		prior  delivery.Admission
		answer func(delivery.Routed) (delivery.Admission, error)
		kind   watching.WatchKind
	}{
		{"uncertain now", "", func(item delivery.Routed) (delivery.Admission, error) {
			if item.ID == "item-1" {
				return delivery.AdmissionUncertain, nil
			}
			return delivery.AdmissionConfirmed, nil
		}, watching.WatchUncertain},
		{"refused now", "", func(item delivery.Routed) (delivery.Admission, error) {
			if item.ID == "item-1" {
				return delivery.AdmissionQueued, errors.New("no")
			}
			return delivery.AdmissionConfirmed, nil
		}, watching.WatchRefused},
		{"parked as refused earlier", delivery.AdmissionRefused, func(delivery.Routed) (delivery.Admission, error) { return delivery.AdmissionConfirmed, nil }, watching.WatchRefused},
		{"parked as uncertain earlier", delivery.AdmissionUncertain, func(delivery.Routed) (delivery.Admission, error) { return delivery.AdmissionConfirmed, nil }, watching.WatchUncertain},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r, _ := newParkRig(t, func(delivery.Routed, int) (delivery.Admission, error) { return delivery.AdmissionConfirmed, nil })
			r.queueReply("item-2", "two")
			if tc.prior != "" {
				store := delivery.NewStore(r.dir)
				if err := store.Begin(delivery.Record{Session: 1, Source: "item-1", Harness: "Claude Code", Text: "one"}); err != nil {
					t.Fatal(err)
				}
				if err := store.Mark(1, "item-1", tc.prior, "parked earlier"); err != nil {
					t.Fatal(err)
				}
			}
			harness := scriptedAdapter(func(_ context.Context, item delivery.Routed, _ delivery.Record) (delivery.Admission, error) {
				return tc.answer(item)
			})
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			o := watching.WatchRunWith(&r.c.Env, ctx, 1, false, func(int) harnesskit.Adapter { return harness })
			if o.Kind != tc.kind {
				t.Fatalf("outcome %+v, want kind %s", o, tc.kind)
			}
			if ids := queuedIDs(t, r.dir); len(ids) != 2 {
				t.Fatalf("the queue holds %v, want both replies kept", ids)
			}
		})
	}
}

// A queued record that was not parked still has its item in the queue. The queue hands it
// over, as the reply it really is; the store must not hand it over a second way.
func TestDetachLoopLeavesAQueuedRecordToItsQueueItem(t *testing.T) {
	r, seams := newParkRig(t, func(delivery.Routed, int) (delivery.Admission, error) { return delivery.AdmissionConfirmed, nil })
	if err := delivery.NewStore(r.dir).Begin(delivery.Record{Session: 1, Source: "item-1", Harness: "Claude Code", Text: "one"}); err != nil {
		t.Fatal(err)
	}
	if code := r.run(t, seams); code != 0 {
		t.Fatalf("exit %d, want 0 (log %q)", code, r.out.String())
	}
	if len(r.calls) != 1 || r.calls[0].Kind != "ORDER" {
		t.Fatalf("handoffs %+v, want one, made from the queue item (kind ORDER)", r.calls)
	}
}

func TestDetachLoopTakeoverDelivery(t *testing.T) {
	// Replies of a session the old thread left behind follow the session to its new thread
	// and home. A waiting reply goes there once; accepted, uncertain and refused replies stay
	// exactly as they were, so nothing is handed over twice and nothing is lost.
	r := newTakeoverRig(t)
	r.endWatcher()
	store := delivery.NewStore(r.dir)
	for _, rec := range []delivery.Record{
		{Source: "item-q", State: delivery.AdmissionQueued, Parked: true},
		{Source: "item-a", State: delivery.AdmissionConfirmed},
		{Source: "item-u", State: delivery.AdmissionUncertain, Parked: true},
		{Source: "item-r", State: delivery.AdmissionRefused, Parked: true},
	} {
		rec.Session, rec.Harness, rec.HarnessID, rec.Text, rec.At = 1, "Codex", "thread-1", "text of "+rec.Source, time.Now()
		rec.Item = &delivery.Routed{N: 1, Kind: "REFERENCE", ID: rec.Source, Time: time.Now().Unix()}
		if err := store.Save(rec); err != nil {
			t.Fatal(err)
		}
	}
	if code, out, errOut := runTestCLI(t, r.dir, "resume", "1"); code != 0 {
		t.Fatalf("resume: exit %d (%q %q)", code, out, errOut)
	}
	bin := t.TempDir()
	calls := filepath.Join(bin, "calls")
	script := "#!/bin/sh\nprintf '%s|%s\\n' \"$CODEX_HOME\" \"$3\" >> '" + calls + "'\n"
	if err := os.WriteFile(filepath.Join(bin, "codex"), []byte(script), 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	// The watcher's own shell may have any home; the new binding decides.
	t.Setenv("CODEX_HOME", t.TempDir())
	c := &cli{Env: clienv.Env{Dir: r.dir, Out: io.Discard, Err: io.Discard}}
	if o, ended := watching.HandOverRetried(&c.Env, context.Background(), 1, func(n int) harnesskit.Adapter { return watching.AdapterFor(&c.Env, n) }); ended || len(o.Confirmed) != 1 {
		t.Fatalf("hand over: ended %v outcome %+v", ended, o)
	}
	data, _ := os.ReadFile(calls)
	if got, want := string(data), r.newHome+"|thread-2\n"; got != want {
		t.Fatalf("codex ran %q, want once with %q", got, want)
	}
	for source, want := range map[string]delivery.Admission{"item-q": delivery.AdmissionConfirmed, "item-a": delivery.AdmissionConfirmed, "item-u": delivery.AdmissionUncertain, "item-r": delivery.AdmissionRefused} {
		rec, err := store.Load(1, source)
		if err != nil || rec.State != want {
			t.Fatalf("%s: state %q (%v), want %q", source, rec.State, err, want)
		}
		if source != "item-q" && source != "item-a" && !rec.Parked {
			t.Fatalf("%s is no longer parked, so a retry could not reach it", source)
		}
	}
}

// longLine is the first line over wire.MaxLine, 0 when all of them fit.
func longLine(text string) int {
	for i, line := range strings.Split(text, "\n") {
		if utf8.RuneCountInString(line) > wire.MaxLine {
			return i + 1
		}
	}
	return 0
}

// Walkie's own notice does not say the link is down: it fails the plain way and pushes only
// the notice text, the one push it pushed before a send could tell the link was down.
func TestWatchDetachNoticeOnALinkDownGroupPushesOnlyTheNotice(t *testing.T) {
	for _, emergency := range []bool{true, false} {
		_, n, dir := linkDownRig(t)
		var out bytes.Buffer
		c := &cli{Env: clienv.Env{Dir: dir, Out: &out, Err: &out}}
		text := "WATCHER ERROR: link dropped"
		if watching.SendNotice(&c.Env, 1, text, emergency) {
			t.Fatalf("emergency %v: a notice the daemon refused must report failure", emergency)
		}
		if strings.Contains(out.String(), "unavailable or unlinked") {
			t.Fatalf("emergency %v: the notice printed the send's unavailable line: %q", emergency, out.String())
		}
		pushes := n.got()
		if len(pushes) != 1 || pushes[0].body != text || strings.Contains(pushes[0].body, "WhatsApp is unavailable") {
			t.Fatalf("emergency %v: pushes %+v, want exactly one with the notice text", emergency, pushes)
		}
	}
}
