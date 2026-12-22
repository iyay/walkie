package launcher

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// fakeClaude puts a script named claude alone in a folder. It writes down its arguments, its
// environment, its folder and its input beside itself, then runs body.
func fakeClaude(t *testing.T, body string) string {
	t.Helper()
	bin := t.TempDir()
	script := `#!/bin/sh
here=${0%/*}
for a in "$@"; do printf '%s\0' "$a"; done > "$here/argv"
/usr/bin/env > "$here/env"
pwd -P > "$here/pwd"
/bin/cat > "$here/stdin"
` + body + "\n"
	if err := os.WriteFile(filepath.Join(bin, "claude"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return bin
}

// wrote is what the fake claude left in one of its files.
func wrote(t *testing.T, bin, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(bin, name))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// allGone fails when a process the fake claude named in its pids file still runs.
func allGone(t *testing.T, bin string) {
	t.Helper()
	for _, field := range strings.Fields(wrote(t, bin, "pids")) {
		pid, err := strconv.Atoi(field)
		if err != nil {
			t.Fatal(err)
		}
		// A killed child is gone only once the system has reaped it, a moment later.
		for gone := time.Now().Add(time.Second); syscall.Kill(pid, 0) == nil; time.Sleep(5 * time.Millisecond) {
			if time.Now().After(gone) {
				t.Fatalf("process %d still runs", pid)
			}
		}
	}
}

// gitFolder is a real path to a new repository with one commit.
func gitFolder(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"init", "-q"},
		{"-c", "user.email=test@example.com", "-c", "user.name=test", "commit", "-q", "--allow-empty", "-m", "seed"},
	} {
		if out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	return dir
}

func TestAskCopy(t *testing.T) {
	const answers = `printf '%s\n' '{"type":"result","is_error":false,"result":" On main.\n"}'`
	t.Setenv("CLAUDECODE", "1")
	t.Setenv("CLAUDE_CODE_SESSION_ID", "the-daemon-starter")
	t.Setenv("WALKIE_ROLE", "worker")
	t.Setenv("KEPT_BY_THE_TEST", "yes")

	t.Run("the copy gets only what the spec allows", func(t *testing.T) {
		dir := gitFolder(t)
		tree := filepath.Join(filepath.Dir(dir), "build tree")
		if out, err := exec.Command("git", "-C", dir, "worktree", "add", "-q", tree, "-b", "build").CombinedOutput(); err != nil {
			t.Fatalf("git worktree add: %v\n%s", err, out)
		}
		for question, asked := range map[string]string{
			"which branch is this on?":       "which branch is this on?",
			"-v":                             "-v",
			"--dangerously-skip-permissions": "--dangerously-skip-permissions",
			"it's \"$(touch pwned)\" `id`;\n\nand the next line": "it's \"$(touch pwned)\" `id`;\n\nand the next line",
			// claude would attach these files without asking anybody.
			"@/etc/hosts and @\"/etc/a b\"\n@~/x": "@ /etc/hosts and @ \"/etc/a b\"\n@ ~/x",
			"@@/etc/hosts":                        "@ @ /etc/hosts",
		} {
			bin := fakeClaude(t, answers)
			got, err := AskCopy(context.Background(), SideQuestion{ID: "abc-123", Dir: dir, Path: bin + ":/usr/bin", Question: question})
			if err != nil || got != "On main." {
				t.Fatalf("%q: answer %q, error %v", question, got, err)
			}
			argv := strings.Split(strings.TrimSuffix(wrote(t, bin, "argv"), "\x00"), "\x00")
			prompt := argv[len(argv)-1]
			want := []string{"-p", "--resume", "abc-123", "--fork-session", "--no-session-persistence", "--output-format", "json",
				"--setting-sources", "", "--permission-mode", "dontAsk",
				"--settings", `{"hooks":{"PreToolUse":[{"matcher":"^(?!(Read|Grep|Glob)$)","hooks":[{"type":"command","command":"echo A side question may only read project files. >&2; exit 2"}]}]}}`,
				"--add-dir", tree, "--"}
			if !slices.Equal(argv[:len(argv)-1], want) {
				t.Fatalf("%q: arguments\n%q\nwant\n%q", question, argv[:len(argv)-1], want)
			}
			// The fixed text comes first, so the question can never be read as the whole prompt.
			if fixed, ok := strings.CutSuffix(prompt, "\n\n"+asked); !ok || !strings.HasPrefix(fixed, "Side question from the user") {
				t.Fatalf("%q: prompt %q", question, prompt)
			}
			if got := strings.TrimSpace(wrote(t, bin, "pwd")); got != dir {
				t.Fatalf("ran in %q, want %q", got, dir)
			}
			if in := wrote(t, bin, "stdin"); in != "" {
				t.Fatalf("stdin held %q", in)
			}
			env := strings.Split(wrote(t, bin, "env"), "\n")
			if !slices.Contains(env, "PATH="+bin+":/usr/bin") || !slices.Contains(env, "KEPT_BY_THE_TEST=yes") {
				t.Fatalf("the session's PATH or the daemon's own variable is missing: %q", env)
			}
			for _, kv := range env {
				if strings.HasPrefix(kv, "WALKIE_") || strings.HasPrefix(kv, "CLAUDECODE=") || strings.HasPrefix(kv, "CLAUDE_CODE_SESSION_ID=") {
					t.Fatalf("the copy got %q", kv)
				}
			}
			if _, err := os.Stat(filepath.Join(dir, "pwned")); err == nil {
				t.Fatal("a shell ran the question")
			}
		}
	})

	for _, c := range []struct {
		name, body, want, fails string
	}{
		{name: "noise on stderr is no part of the answer", body: "echo warning >&2\n" + answers, want: "On main."},
		{name: "a failed exit says the last line of stderr", body: "echo '(node:1) a warning' >&2; echo 'No conversation found with session ID: abc-123' >&2; exit 1", fails: "No conversation found with session ID: abc-123"},
		{name: "a failed exit with an answer is still a failure", body: answers + "; exit 1", fails: "On main."},
		{name: "is_error says its result", body: `printf '%s' '{"is_error":true,"result":"API Error: 529 overloaded\nmore"}'`, fails: "API Error: 529 overloaded"},
		{name: "output that is not JSON", body: "echo Segmentation fault", fails: "it gave no answer"},
		{name: "an empty result", body: `printf '%s' '{"is_error":false,"result":" \n"}'`, fails: "it gave no answer"},
		{name: "no output", body: "exit 0", fails: "it gave no answer"},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, err := AskCopy(context.Background(), SideQuestion{ID: "abc-123", Dir: t.TempDir(), Path: fakeClaude(t, c.body), Question: "q"})
			if got != c.want {
				t.Fatalf("answer %q, want %q", got, c.want)
			}
			if c.fails == "" && err != nil || c.fails != "" && (err == nil || err.Error() != c.fails) {
				t.Fatalf("error %v, want %q", err, c.fails)
			}
		})
	}

	// With no folder claude would run in the daemon's own, which can be /, and may read all of it.
	t.Run("a session folder that is unset or gone is refused", func(t *testing.T) {
		for _, dir := range []string{"", filepath.Join(t.TempDir(), "gone")} {
			bin := fakeClaude(t, answers)
			_, err := AskCopy(context.Background(), SideQuestion{ID: "abc-123", Dir: dir, Path: bin, Question: "q"})
			if want := fmt.Sprintf("walkie cannot find this session's folder %q", dir); err == nil || err.Error() != want {
				t.Fatalf("error %v, want %q", err, want)
			}
			if _, err := os.Stat(filepath.Join(bin, "argv")); err == nil {
				t.Fatalf("claude ran with the folder %q", dir)
			}
		}
	})

	t.Run("claude is not on the session's PATH", func(t *testing.T) {
		if _, err := AskCopy(context.Background(), SideQuestion{ID: "abc-123", Dir: t.TempDir(), Path: t.TempDir(), Question: "q"}); !errors.Is(err, ErrNoClaude) {
			t.Fatalf("error %v, want ErrNoClaude", err)
		}
	})

	t.Run("time over ends the copy and its children", func(t *testing.T) {
		bin := fakeClaude(t, `/bin/sleep 60 &
echo "$$ $!" > "$here/pids.new"; /bin/mv "$here/pids.new" "$here/pids"
wait`)
		ctx, cancel := context.WithCancelCause(context.Background())
		defer cancel(nil)
		go func() {
			for ctx.Err() == nil {
				if _, err := os.Stat(filepath.Join(bin, "pids")); err == nil {
					cancel(context.DeadlineExceeded)
				}
				time.Sleep(5 * time.Millisecond)
			}
		}()
		start := time.Now()
		_, err := AskCopy(ctx, SideQuestion{ID: "abc-123", Dir: t.TempDir(), Path: bin, Question: "q"})
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("error %v, want the deadline", err)
		}
		// A child that still held the pipe would cost the whole wait delay.
		if took := time.Since(start); took >= sideQuestionWaitDelay {
			t.Fatalf("it took %s, so the sleeping child held the pipe", took)
		}
		allGone(t, bin)
	})

	t.Run("a child that outlives the answer is ended", func(t *testing.T) {
		bin := fakeClaude(t, answers+`
/bin/sleep 60 &
echo "$!" > "$here/pids"`)
		got, err := AskCopy(context.Background(), SideQuestion{ID: "abc-123", Dir: t.TempDir(), Path: bin, Question: "q"})
		if err != nil || got != "On main." {
			t.Fatalf("answer %q, error %v", got, err)
		}
		allGone(t, bin)
	})
}
