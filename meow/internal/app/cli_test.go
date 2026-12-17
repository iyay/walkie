package app

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"walkie/internal/cmdline"
	"walkie/internal/platform"
	"walkie/internal/statedir"
)

// runTestCLI runs one command of the new walkie CLI against a state folder. No daemon is
// started and no signal is touched, so a test never reaches WhatsApp or the user's state.
func runTestCLI(t *testing.T, dir string, args ...string) (int, string, string) {
	t.Helper()
	t.Setenv("WALKIE_STATE", dir)
	var out, errOut bytes.Buffer
	code := cmdline.RunCLI(context.Background(), args, strings.NewReader(""), &out, &errOut)
	settleDaemon(t, dir)
	return code, out.String(), errOut.String()
}

// settleDaemon waits for the unread mark and the push a send leaves to the in-process daemon of
// this state folder, after its answer. A test then reads the phone and the push server as the
// user would a moment later.
func settleDaemon(t *testing.T, dir string) {
	t.Helper()
	s, ok := testServers.Load(dir)
	if !ok {
		return
	}
	settled := make(chan struct{})
	go func() { s.(*server).posts.Wait(); close(settled) }()
	select {
	case <-settled:
	case <-time.After(10 * time.Second):
		t.Fatal("the daemon's mark and push did not finish")
	}
}

// testServers maps a test daemon's state folder to its server, for runTestCLI to wait on.
var testServers sync.Map

// enterTestRepo makes a git repository named name and moves the test into it, so a start reads
// that folder as the project instead of whatever checkout the suite happens to run in.
func enterTestRepo(t *testing.T, name string) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), name)
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	gitRepo(t, dir)
	t.Chdir(dir)
}

func TestCLIDaemonStatusNeedsARunningDaemon(t *testing.T) {
	replaced := platform.OffState{Reason: platform.OffReplaced, Stopped: time.Now()}
	rows := []struct {
		name string
		mark func(dir string) error
		want string
	}{
		{"no mark", func(string) error { return nil }, "walkie daemon: not running\n"},
		{"the user's own off", func(dir string) error { return os.WriteFile(filepath.Join(dir, "meow-off"), nil, 0600) }, "walkie daemon: not running\n"},
		{"a mark with a reason", func(dir string) error { return platform.WriteOffMark(dir, replaced) }, "walkie daemon: not running (" + replaced.Line(time.Now()) + ")\n"},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			dir := t.TempDir()
			if err := row.mark(dir); err != nil {
				t.Fatal(err)
			}
			code, out, _ := runTestCLI(t, dir, "status")
			if code != 1 || out != row.want {
				t.Fatalf("status without a daemon: exit %d out %q, want 1 and %q", code, out, row.want)
			}
		})
	}
}

// Every command that would start the daemon prints the line of the off mark: today's line for
// the user's own off, the reason and the next step for a mark the daemon wrote.
func TestOffLinesOfCommandsNameTheReason(t *testing.T) {
	clearHarnessEnv(t)
	replaced := platform.OffState{Reason: platform.OffReplaced, Stopped: time.Now()}
	marks := []struct {
		name  string
		write func(dir string) error
		line  string
	}{
		{"the user's own off", func(dir string) error { return os.WriteFile(filepath.Join(dir, "meow-off"), nil, 0600) }, platform.ErrMeowOff.Error()},
		{"a mark with a reason", func(dir string) error { return platform.WriteOffMark(dir, replaced) }, replaced.Line(time.Now())},
	}
	commands := [][]string{
		{"start", "--harness", "Claude Code", "--harness-id", "c-1"},
		{"send", "1", "hello"},
		{"workspace", "init", "--dispatcher", "Claude Code"},
	}
	for _, mark := range marks {
		for _, args := range commands {
			t.Run(mark.name+" "+args[0], func(t *testing.T) {
				dir := t.TempDir()
				// A send needs a session with a group before it starts the daemon.
				if err := os.MkdirAll(filepath.Join(dir, "sessions", "1"), 0700); err != nil {
					t.Fatal(err)
				}
				if err := statedir.WriteFile(filepath.Join(dir, "sessions", "1", "group"), "g1@g.us"); err != nil {
					t.Fatal(err)
				}
				if err := mark.write(dir); err != nil {
					t.Fatal(err)
				}
				code, out, errOut := runTestCLI(t, dir, args...)
				if code != 1 || !strings.Contains(out+errOut, mark.line+"\n") {
					t.Fatalf("exit %d out %q err %q, want 1 and %q", code, out, errOut, mark.line)
				}
			})
		}
	}
}

// The daemon itself, run with a mark the daemon wrote, says why it stays down.
func TestDaemonWithAReasonMarkSaysWhy(t *testing.T) {
	dir := t.TempDir()
	outdated := platform.OffState{Reason: platform.OffOutdated, Stopped: time.Now()}
	if err := platform.WriteOffMark(dir, outdated); err != nil {
		t.Fatal(err)
	}
	old := cmdline.DaemonMain
	cmdline.DaemonMain = func(d, p string) error { t.Error("the daemon ran with the off mark set"); return nil }
	t.Cleanup(func() { cmdline.DaemonMain = old })
	code, _, errOut := runTestCLI(t, dir, "daemon", dir)
	if code != 0 || !strings.Contains(errOut, outdated.Line(time.Now())) {
		t.Fatalf("exit %d err %q, want 0 and %q", code, errOut, outdated.Line(time.Now()))
	}
}

func TestCLIDaemonStatusReadsTheLink(t *testing.T) {
	s, _, dir := newTestServer(t)
	serveTest(t, s, dir)
	code, out, errOut := runTestCLI(t, dir, "status")
	if code != 0 {
		t.Fatalf("status with a daemon: exit %d (%q %q)", code, out, errOut)
	}
	if !strings.Contains(out, "linked") {
		t.Fatalf("status should report the link, got %q", out)
	}
}

func TestCLIDaemonRefusesUnknownCommands(t *testing.T) {
	dir := t.TempDir()
	code, out, errOut := runTestCLI(t, dir, "frobnicate")
	if code != 2 {
		t.Fatalf("unknown command: exit %d, want 2 (out %q)", code, out)
	}
	if !strings.Contains(errOut, "usage: walkie") {
		t.Fatalf("unknown command should print the usage, got %q", errOut)
	}
	// No command at all is the same mistake, never a silent success.
	if code, _, _ := runTestCLI(t, dir); code != 2 {
		t.Fatalf("no command: exit %d, want 2", code)
	}
	// read-document is gone: the agent reads attachments itself. Whatever path an older skill
	// copy passes, it gets the same answer as any unknown command.
	media := filepath.Join(dir, "media", "a.txt")
	for _, args := range [][]string{{"read-document"}, {"read-document", media}, {"read-document", "/etc/hosts"}} {
		code, out, errOut := runTestCLI(t, dir, args...)
		if code != 2 || out != "" || !strings.Contains(errOut, "usage: walkie") {
			t.Fatalf("%q: exit %d out %q err %q, want the unknown command answer", args, code, out, errOut)
		}
	}
}

func TestCLIDaemonNeedsASetUpAccount(t *testing.T) {
	dir := t.TempDir()
	code, out, errOut := runTestCLI(t, dir, "daemon")
	if code != 2 {
		t.Fatalf("daemon without setup: exit %d, want 2 (out %q err %q)", code, out, errOut)
	}
	if !strings.Contains(errOut, "setup") {
		t.Fatalf("daemon without setup should point at setup, got %q", errOut)
	}
}

func TestCLIDaemonKeepsTheLegacyServeEntry(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "self"), []byte("62800000001"), 0600); err != nil {
		t.Fatal(err)
	}
	var started, phone string
	old := cmdline.DaemonMain
	cmdline.DaemonMain = func(d, p string) error { started, phone = d, p; return nil }
	t.Cleanup(func() { cmdline.DaemonMain = old })

	// The old launchd plist runs "<binary> serve <state> <phone>", so that spelling keeps working.
	code, out, errOut := runTestCLI(t, dir, "serve", dir, "62800000001")
	if code != 0 || started != dir || phone != "62800000001" {
		t.Fatalf("serve: exit %d, started %q phone %q (out %q err %q)", code, started, phone, out, errOut)
	}
	// The new spelling reads the account number from the setup file.
	started, phone = "", ""
	code, out, errOut = runTestCLI(t, dir, "daemon")
	if code != 0 || started != dir || phone != "62800000001" {
		t.Fatalf("daemon: exit %d, started %q phone %q (out %q err %q)", code, started, phone, out, errOut)
	}
}

// A daemon that is not needed must exit 0, or launchd restarts it again and again. Every other
// start failure must stay non-zero so a real crash still gets a restart.
func TestDaemonNotNeededExitsZero(t *testing.T) {
	cases := []struct {
		name     string
		offMark  bool
		started  error
		wantExit int
		wantCall bool
	}{
		{"off mark present", true, errors.New("must not be reached"), 0, false},
		{"another daemon holds the lock", false, fmt.Errorf("%w /x", platform.ErrAnotherDaemon), 0, true},
		{"lock error that is not a held lock", false, errors.New("cannot take the daemon lock: no locks here"), 1, true},
		{"any other start failure", false, errors.New("store is broken"), 1, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "self"), []byte("62800000001"), 0600); err != nil {
				t.Fatal(err)
			}
			if tc.offMark {
				if err := os.WriteFile(filepath.Join(dir, "meow-off"), nil, 0600); err != nil {
					t.Fatal(err)
				}
			}
			called := false
			old := cmdline.DaemonMain
			cmdline.DaemonMain = func(d, p string) error { called = true; return tc.started }
			t.Cleanup(func() { cmdline.DaemonMain = old })

			code, _, errOut := runTestCLI(t, dir, "daemon")
			if code != tc.wantExit || called != tc.wantCall {
				t.Fatalf("exit %d, cmdline.DaemonMain called %v; want exit %d, called %v (err %q)", code, called, tc.wantExit, tc.wantCall, errOut)
			}
			if tc.wantExit == 0 && strings.TrimSpace(errOut) == "" {
				t.Fatal("a daemon that stays down should say why in one line")
			}
		})
	}
}

// The real lock is what launchd meets when an old daemon is still up, so the refusal has to
// come out of platform.DaemonLock as platform.ErrAnotherDaemon and end as exit 0.
func TestDaemonLockHeldByAnotherDaemonExitsZero(t *testing.T) {
	dir := t.TempDir()
	release, err := platform.DaemonLock(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	if _, err := platform.DaemonLock(dir); !errors.Is(err, platform.ErrAnotherDaemon) {
		t.Fatalf("a held lock gave %v, want platform.ErrAnotherDaemon", err)
	}
	code, out, errOut := runTestCLI(t, dir, "daemon", dir, "62800000001")
	if code != 0 {
		t.Fatalf("daemon with a held lock: exit %d (out %q err %q)", code, out, errOut)
	}
}

func TestCLIDaemonTakesTheFolderItIsGiven(t *testing.T) {
	// Two probed stores make the state folder ambiguous, but "daemon <dir> <phone>" names its own.
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("WALKIE_STATE", "")
	xdg := t.TempDir()
	t.Setenv("XDG_STATE_HOME", xdg)
	for _, dir := range []string{filepath.Join(home, ".local", "state", "walkie"), filepath.Join(xdg, "walkie")} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "self"), []byte("62800000001"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	named := filepath.Join(xdg, "walkie")
	var started, phone string
	old := cmdline.DaemonMain
	cmdline.DaemonMain = func(d, p string) error { started, phone = d, p; return nil }
	t.Cleanup(func() { cmdline.DaemonMain = old })

	// Without a named folder the two stores are a question for the user.
	if code := cmdline.RunCLI(context.Background(), []string{"daemon"}, strings.NewReader(""), io.Discard, io.Discard); code != 2 {
		t.Fatalf("daemon with two stores: exit %d, want 2", code)
	}
	if started != "" {
		t.Fatalf("an ambiguous state must start nothing, got %q", started)
	}
	// A named folder is used as given, ambiguity or not.
	code := cmdline.RunCLI(context.Background(), []string{"daemon", named, "62800000001"}, strings.NewReader(""), io.Discard, io.Discard)
	if code != 0 || started != named || phone != "62800000001" {
		t.Fatalf("daemon <dir>: exit %d, started %q phone %q", code, started, phone)
	}
}

func TestHarnessEventExitsZeroWhenTheStateFolderIsUnclear(t *testing.T) {
	// A harness hook must never fail the harness. An unclear state folder is still reported on
	// stderr, but harness-event exits 0 and prints nothing. Every other command keeps exit 2.
	run := func(t *testing.T, args ...string) (int, string, string) {
		t.Helper()
		var out, errOut strings.Builder
		code := cmdline.RunCLI(context.Background(), args, strings.NewReader(""), &out, &errOut)
		return code, out.String(), errOut.String()
	}

	t.Run("ambiguous state folder", func(t *testing.T) {
		home := t.TempDir()
		t.Setenv("HOME", home)
		t.Setenv("WALKIE_STATE", "")
		xdg := t.TempDir()
		t.Setenv("XDG_STATE_HOME", xdg)
		for _, dir := range []string{filepath.Join(home, ".local", "state", "walkie"), filepath.Join(xdg, "walkie")} {
			if err := os.MkdirAll(dir, 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "self"), []byte("62800000001"), 0600); err != nil {
				t.Fatal(err)
			}
		}
		code, out, errOut := run(t, "harness-event")
		if code != 0 || out != "" {
			t.Fatalf("harness-event: exit %d stdout %q, want 0 and empty", code, out)
		}
		if !strings.Contains(errOut, "several walkie state folders exist") {
			t.Fatalf("the error must stay on stderr, got %q", errOut)
		}
		if code, _, _ := run(t, "daemon"); code != 2 {
			t.Fatalf("another command in the same setup: exit %d, want 2", code)
		}
	})

	t.Run("failing cut restore", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "state")
		t.Setenv("WALKIE_STATE", dir)
		// Two cut restores beside one folder: nothing can tell which one the user meant.
		for _, suffix := range []string{"111", "222"} {
			restored := filepath.Join(filepath.Dir(dir), ".state.restore-"+suffix)
			for _, d := range []string{restored, restored + ".old"} {
				if err := os.MkdirAll(d, 0700); err != nil {
					t.Fatal(err)
				}
			}
		}
		code, out, errOut := run(t, "harness-event")
		if code != 0 || out != "" {
			t.Fatalf("harness-event: exit %d stdout %q, want 0 and empty", code, out)
		}
		if !strings.HasPrefix(errOut, "walkie: ") || !strings.Contains(errOut, ".restore-111") {
			t.Fatalf("the error must stay on stderr, got %q", errOut)
		}
		if code, _, _ := run(t, "daemon"); code != 2 {
			t.Fatalf("another command in the same setup: exit %d, want 2", code)
		}
	})
}

func TestExitHelpReportsPendingCodexAndManualOpenCodeExit(t *testing.T) {
	// Codex and OpenCode keep their terminal, so the help names the manual exit and the plugin
	// tool instead of promising that walkie ends every harness.
	lines := strings.Split(cmdline.UsageText, "\n")
	start := -1
	for i, line := range lines {
		if fields := strings.Fields(line); len(fields) > 0 && fields[0] == "exit" {
			start = i
			break
		}
	}
	if start < 0 {
		t.Fatal("usage has no exit line")
	}
	entry := lines[start]
	for _, line := range lines[start+1:] {
		if !strings.HasPrefix(line, "                           ") {
			break
		}
		entry += " " + strings.TrimSpace(line)
	}
	for _, want := range []string{"pending", "--status", "Ctrl+C", "walkie_exit", "--harness-id"} {
		if !strings.Contains(entry, want) {
			t.Fatalf("the exit help lacks %q: %q", want, entry)
		}
	}
}

// The help names the workspace commands, so a person can find the setup without the skill.
func TestCLIHelpWorkspaceCommands(t *testing.T) {
	for _, want := range []string{
		"workspace init --dispatcher <harness> [--backend <name>]",
		"workspace status",
	} {
		if !strings.Contains(cmdline.UsageText, want) {
			t.Errorf("usage is missing %q", want)
		}
	}
}

func TestCLIHelpSessionReuse(t *testing.T) {
	// The help names both ways out of a reuse offer, so a person reading it can finish one.
	for _, want := range []string{
		"start [--harness <name>] [--harness-id <id>] [--model <model>] [--new] [label]",
		"resume [<n>] [--detach] [--offer <offer>]",
		"REUSE AVAILABLE",
		"exits 3",
	} {
		if !strings.Contains(cmdline.UsageText, want) {
			t.Errorf("usage is missing %q", want)
		}
	}
}

// TestSignalContextOnlyForWatchAndStart checks every command kind the seam knows: watch and
// start get a context that SIGINT and SIGTERM cancel, the rest do not. A guard handler stays
// on for the whole test, so a signal that nothing else catches cannot kill the test run.
func TestSignalContextOnlyForWatchAndStart(t *testing.T) {
	guard := make(chan os.Signal, 4)
	signal.Notify(guard, syscall.SIGINT, syscall.SIGTERM)
	defer signal.Stop(guard)

	cases := []struct {
		name   string
		sig    syscall.Signal
		cancel bool
	}{
		{"watch", syscall.SIGINT, true},
		{"watch", syscall.SIGTERM, true},
		{"start", syscall.SIGINT, true},
		{"start", syscall.SIGTERM, true},
		{"up", syscall.SIGINT, true},
		{"up", syscall.SIGTERM, true},
		{"install", syscall.SIGINT, false},
		{"send", syscall.SIGINT, false},
		{"setup", syscall.SIGTERM, false},
		{"status", syscall.SIGINT, false},
		{"daemon", syscall.SIGTERM, false},
		{"resume", syscall.SIGINT, false},
	}
	for _, tc := range cases {
		t.Run(tc.name+"/"+tc.sig.String(), func(t *testing.T) {
			ctx, stop := cmdline.CommandContext(context.Background(), tc.name)
			defer stop()
			if err := syscall.Kill(os.Getpid(), tc.sig); err != nil {
				t.Fatal(err)
			}
			select {
			case <-guard:
			case <-time.After(5 * time.Second):
				t.Fatal("the signal never reached the test process")
			}
			if !tc.cancel {
				// The command gets its parent back as it is. The parent here is never cancelled,
				// so its Done channel is nil and no signal can end it.
				if ctx.Done() != nil {
					t.Fatalf("%s got a context that a signal can cancel", tc.name)
				}
				return
			}
			select {
			case <-ctx.Done():
			case <-time.After(time.Second):
				t.Fatalf("%s context was not cancelled by %s", tc.name, tc.sig)
			}
		})
	}
}

// TestSignalContextHandsBackDefaultHandling runs a watch context in a child copy of the test
// binary. The child takes one SIGINT, sees its context done, then signals itself again. If the
// command released the handler, the second signal kills the child the default way.
func TestSignalContextHandsBackDefaultHandling(t *testing.T) {
	if os.Getenv("WALKIE_SIGNAL_CHILD") == "1" {
		ctx, stop := cmdline.CommandContext(context.Background(), "watch")
		defer stop()
		syscall.Kill(os.Getpid(), syscall.SIGINT)
		select {
		case <-ctx.Done():
		case <-time.After(5 * time.Second):
			os.Exit(3)
		}
		os.Stdout.WriteString("context-done\n")
		// Give the release a moment, then send the second signal. A live handler would
		// swallow it and the child would fall through to the exit below.
		time.Sleep(200 * time.Millisecond)
		syscall.Kill(os.Getpid(), syscall.SIGINT)
		time.Sleep(2 * time.Second)
		os.Exit(4)
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestSignalContextHandsBackDefaultHandling$")
	cmd.Env = append(os.Environ(), "WALKIE_SIGNAL_CHILD=1")
	var childOut bytes.Buffer
	cmd.Stdout = &childOut
	err := cmd.Run()
	if !strings.Contains(childOut.String(), "context-done") {
		t.Fatalf("the first signal never cancelled the watch context: %q", childOut.String())
	}
	var exit *exec.ExitError
	if !errors.As(err, &exit) {
		t.Fatalf("child should be killed by the second signal, got %v", err)
	}
	ws, ok := exit.Sys().(syscall.WaitStatus)
	if !ok || !ws.Signaled() || ws.Signal() != syscall.SIGINT {
		t.Fatalf("child was not killed by SIGINT: %v", exit)
	}
}
