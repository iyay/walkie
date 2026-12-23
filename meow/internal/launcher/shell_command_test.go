package launcher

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
)

// systemPath holds bash and the small programs the test commands use.
const systemPath = "/usr/bin:/bin"

// stillRuns says whether a process whose id the command wrote to a file is there after a second.
func stillRuns(t *testing.T, pidFile string) bool {
	t.Helper()
	data, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil {
		t.Fatal(err)
	}
	// A killed child is gone only once the system has reaped it, a moment later.
	for end := time.Now().Add(time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		if syscall.Kill(pid, 0) != nil {
			return false
		}
	}
	return true
}

func TestRunShell(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, text, out string
		exit            int
	}{
		{name: "both streams in order", text: "echo one; echo two >&2; echo three", out: "one\ntwo\nthree\n"},
		{name: "another exit code", text: "echo no; exit 7", out: "no\n", exit: 7},
		{name: "killed by a signal", text: "kill -KILL $$", exit: 137},
		{name: "quotes, a substitution and new lines", text: "x=\"a  b\"\necho \"$x\" '$(no)' $(echo in)", out: "a  b $(no) in\n"},
		{name: "a leading dash is no flag of bash", text: "--version", out: "--version: command not found\n", exit: 127},
		{name: "stdin is empty", text: "cat; echo end", out: "end\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := RunShell(context.Background(), ShellCommand{Text: tc.text, Dir: t.TempDir(), Path: systemPath})
			if err != nil || got.Exit != tc.exit || got.Cut != nil {
				t.Fatalf("got exit %d, cut %v, error %v; want exit %d", got.Exit, got.Cut, err, tc.exit)
			}
			// bash names itself and the line before its own errors, and that part differs by version.
			if out := string(got.Output); out != tc.out && !(tc.exit == 127 && strings.HasSuffix(out, tc.out)) {
				t.Fatalf("output %q, want %q", out, tc.out)
			}
			if got.Took <= 0 {
				t.Fatalf("took %v", got.Took)
			}
		})
	}
}

func TestRunShellThatCannotStart(t *testing.T) {
	t.Parallel()
	broken := t.TempDir()
	if err := os.WriteFile(filepath.Join(broken, "bash"), []byte("\x00not a program"), 0o700); err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]ShellCommand{
		"the folder is unset":  {Text: "echo ran", Path: systemPath},
		"the folder is gone":   {Text: "echo ran", Path: systemPath, Dir: filepath.Join(broken, "gone")},
		"the folder is a file": {Text: "echo ran", Path: systemPath, Dir: filepath.Join(broken, "bash")},
		"bash does not start":  {Text: "echo ran", Path: broken, Dir: broken},
		"the text holds a NUL": {Text: "echo a\x00b", Path: systemPath, Dir: broken},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c.Started = func(int) { t.Error("the command was said to run") }
			if got, err := RunShell(context.Background(), c); err == nil {
				t.Fatalf("no error, output %q", got.Output)
			}
		})
	}
}

func TestRunShellFolderAndEnvironment(t *testing.T) {
	mine := []string{
		"CLAUDECODE", "CLAUDE_CODE_SESSION_ID", "CODEX_THREAD_ID", "CODEX_SESSION_ID", "PI_SESSION_ID",
		"WALKIE_ROLE", "WALKIE_HARNESS", "WALKIE_WORKSPACE",
	}
	for _, name := range mine {
		t.Setenv(name, "of-an-agent")
	}
	t.Setenv("KEPT", "yes")
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	got, err := RunShell(context.Background(), ShellCommand{Text: "pwd -P; env", Dir: dir, Path: systemPath})
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(string(got.Output), "\n")
	for _, want := range []string{dir, "KEPT=yes", "PATH=" + systemPath} {
		if !slices.Contains(lines, want) {
			t.Errorf("no line %q in\n%s", want, got.Output)
		}
	}
	if strings.Contains(string(got.Output), "of-an-agent") {
		t.Errorf("the command can act as an agent:\n%s", got.Output)
	}
}

func TestRunShellKeepsTheEndOfALongOutput(t *testing.T) {
	t.Parallel()
	got, err := RunShell(context.Background(), ShellCommand{Text: "seq 1 100000", Dir: t.TempDir(), Path: systemPath})
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Output) > 64<<10 || !strings.HasSuffix(string(got.Output), "\n99999\n100000\n") {
		t.Fatalf("%d bytes, ending %q", len(got.Output), got.Output[max(0, len(got.Output)-20):])
	}
	if kept := strings.Count(string(got.Output), "\n"); got.Dropped+kept != 100000 {
		t.Fatalf("%d lines dropped and %d kept, want 100000 in all", got.Dropped, kept)
	}
}

func TestRunShellEndsTheWholeGroup(t *testing.T) {
	t.Parallel()
	errStopped := errors.New("stopped")
	for _, tc := range []struct {
		name, text, out string
		cut             bool
		left            bool // the child in the pid file lives on
		grace           time.Duration
	}{
		{name: "a child left behind", text: "sleep 30 & echo $! > pid; echo done", out: "done\n"},
		{name: "a child outside the group holds the output", text: "set -m; sleep 30 & echo $! > pid; echo done", out: "done\n", left: true},
		{name: "cut, and it obeys", text: "echo before; sleep 30 & echo $! > pid; echo ready > ready; wait", out: "before\n", cut: true, grace: time.Minute},
		{name: "cut, and a child cleans up first", text: "(trap 'sleep 0.1; echo cleaned; exit' TERM; echo ready > ready; while :; do sleep 0.02; done) 2> noise & echo $! > pid; wait", out: "cleaned\n", cut: true, grace: time.Minute},
		{name: "cut, and it ignores SIGTERM", text: "trap '' TERM; echo $$ > pid; echo before; echo ready > ready; while :; do sleep 0.02; done", out: "before\n", cut: true, grace: 50 * time.Millisecond},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			ctx, stop := context.WithCancelCause(context.Background())
			defer stop(nil)
			if tc.cut {
				go func() {
					for !fileThere(filepath.Join(dir, "ready")) {
						time.Sleep(5 * time.Millisecond)
					}
					stop(errStopped)
				}()
			}
			asked, began := false, time.Now()
			got, err := RunShell(ctx, ShellCommand{
				Text: tc.text, Dir: dir, Path: systemPath, outputWait: 100 * time.Millisecond,
				Grace: func() <-chan time.Time { asked = true; return time.After(tc.grace) },
			})
			if err != nil {
				t.Fatal(err)
			}
			if tc.cut && !errors.Is(got.Cut, errStopped) || !tc.cut && got.Cut != nil || asked != tc.cut {
				t.Fatalf("cut %v, a grace was asked for: %v", got.Cut, asked)
			}
			if string(got.Output) != tc.out {
				t.Fatalf("output %q, want %q", got.Output, tc.out)
			}
			// The child that left the group holds the output open for longer than this.
			if all := time.Since(began); got.Took > 5*time.Second || all > 5*time.Second {
				t.Fatalf("took %v, and %v with the output", got.Took, all)
			}
			pidFile := filepath.Join(dir, "pid")
			if !tc.left {
				if stillRuns(t, pidFile) {
					t.Fatal("a process of the command still runs")
				}
				return
			}
			data, _ := os.ReadFile(pidFile)
			if pid, err := strconv.Atoi(strings.TrimSpace(string(data))); err != nil || syscall.Kill(pid, syscall.SIGKILL) != nil {
				t.Fatalf("the child outside the group is gone (pid file %q)", data)
			}
		})
	}
}

func fileThere(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func TestRunShellNamesItsProcess(t *testing.T) {
	t.Parallel()
	pid := 0
	got, err := RunShell(context.Background(), ShellCommand{Text: "echo $$", Dir: t.TempDir(), Path: systemPath, Started: func(p int) { pid = p }})
	if err != nil || strings.TrimSpace(string(got.Output)) != strconv.Itoa(pid) {
		t.Fatalf("told %d, bash says %q, error %v", pid, got.Output, err)
	}
}
