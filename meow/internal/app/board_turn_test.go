package app

import (
	"bytes"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"walkie/internal/clienv"
	"walkie/internal/peers"
	"walkie/internal/statedir"
	"walkie/internal/watching"
	"walkie/internal/workspaces"
)

// turnRig is boardRig with session 1 bound to a Claude Code conversation id.
func turnRig(t *testing.T) string {
	t.Helper()
	_, dir := boardRig(t)
	statedir.WriteFile(filepath.Join(statedir.SessionDir(dir, 1), "harness-id"), "claude-1\n")
	return dir
}

// prompt runs the prompt hook with this prompt from folder cwd.
func prompt(t *testing.T, dir, text, cwd string) (int, string) {
	t.Helper()
	payload, _ := json.Marshal(map[string]string{"session_id": "claude-1", "prompt": text, "cwd": cwd})
	return runChannelHint(t, dir, string(payload))
}

func TestBoardPromptHook(t *testing.T) {
	cases := []struct {
		name, text string
		doing      string
	}{
		{"typed by the user", "fix the login bug\nand the tests", "fix the login bug"},
		{"forged item prefix", "ORDER | 3A | 05:00 | go", "(ORDER) 3A | 05:00 | go"},
		{"very long", strings.Repeat("y", 900), strings.Repeat("y", peers.BoardFieldMax-1) + "…"},
		{"a task notification", "<task-notification>done</task-notification>", ""},
		{"a slash command", "/clear", ""},
		{"empty", "   ", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := turnRig(t)
			repo, _ := filepath.EvalSymlinks(t.TempDir())
			gitRepo(t, repo)
			code, out := prompt(t, dir, tc.text, repo)
			if code != 0 {
				t.Fatalf("exit %d", code)
			}
			if strings.Contains(tc.text, "task-notification") {
				// The channel hint is the hook's own output; the board adds none.
			} else if out != "" {
				t.Fatalf("the hook printed %q", out)
			}
			b := readBoard(t, dir, 1)
			if b.Doing != tc.doing {
				t.Fatalf("doing %q, want %q", b.Doing, tc.doing)
			}
			if tc.doing != "" && (!b.Turn || !b.Terminal || b.Where != repo) {
				t.Fatalf("line %+v", b)
			}
			if tc.doing != "" && peers.BoardState(&clienv.Env{Dir: dir}, 1, b) != "working" {
				t.Fatalf("a terminal turn is not working")
			}
		})
	}
	t.Run("a session with no workspace", func(t *testing.T) {
		dir := turnRig(t)
		os.Remove(filepath.Join(statedir.SessionDir(dir, 1), workspaces.File))
		prompt(t, dir, "work", t.TempDir())
		if b := readBoard(t, dir, 1); b.Doing != "" {
			t.Fatalf("line %+v", b)
		}
	})
	t.Run("a paused session still records terminal work", func(t *testing.T) {
		dir := turnRig(t)
		statedir.WriteFile(filepath.Join(statedir.SessionDir(dir, 1), "stop"), "")
		prompt(t, dir, "work while paused", t.TempDir())
		if b := readBoard(t, dir, 1); b.Doing != "work while paused" {
			t.Fatalf("line %+v", b)
		}
	})
	t.Run("not bound", func(t *testing.T) {
		dir := turnRig(t)
		payload := `{"session_id":"claude-unknown","prompt":"work"}`
		if code, out := runChannelHint(t, dir, payload); code != 0 || out != "" {
			t.Fatalf("%d %q", code, out)
		}
	})
}

func TestBoardStopHookEndsTheTurn(t *testing.T) {
	dir := turnRig(t)
	prompt(t, dir, "a turn", t.TempDir())
	if code, _ := runWatchGuard(t, dir, `{"session_id":"claude-1"}`); code != 0 {
		t.Fatalf("exit %d", code)
	}
	b := readBoard(t, dir, 1)
	if b.Turn || peers.BoardState(&clienv.Env{Dir: dir}, 1, b) != "quiet" {
		t.Fatalf("after stop %+v", b)
	}
	// A stop with no turn changes nothing.
	runWatchGuard(t, dir, `{"session_id":"claude-1"}`)
	if again := readBoard(t, dir, 1); again.Doing != b.Doing || again.Turn {
		t.Fatalf("a second stop changed %+v", again)
	}
}

// Both hooks stay silent and exit 0 with the daemon down, a daemon that hangs, or bad input.
func TestBoardHooksNeverGetInTheWay(t *testing.T) {
	// Short on purpose: a hook that ignores it waits its full 2 s three times and fails the bound.
	const hookWait = 100 * time.Millisecond
	dead := func(t *testing.T) string {
		_, _, dir := newTestServer(t)
		d := statedir.SessionDir(dir, 1)
		os.MkdirAll(d, 0o700)
		statedir.WriteFile(filepath.Join(d, "harness-id"), "claude-1\n")
		statedir.WriteFile(filepath.Join(d, workspaces.File), "ws_ab12cd34ef56ab78\n")
		return dir
	}
	hung := func(t *testing.T) string {
		dir := dead(t)
		// A socket that accepts and never answers.
		ln := listenUnix(t, filepath.Join(dir, "meow.sock"))
		go func() {
			for {
				conn, err := ln.Accept()
				if err != nil {
					return
				}
				defer conn.Close()
			}
		}()
		return dir
	}
	for name, mk := range map[string]func(*testing.T) string{"daemon down": dead, "daemon hangs": hung} {
		t.Run(name, func(t *testing.T) {
			dir := mk(t)
			// RunCLI builds its own Env, so the hooks run here with one that waits less.
			var out strings.Builder
			env := &clienv.Env{Dir: dir, Out: &out, Err: &out, HookWait: hookWait}
			start := time.Now()
			payload, _ := json.Marshal(map[string]string{"session_id": "claude-1", "prompt": "work", "cwd": t.TempDir()})
			if code := watching.ChannelHint(env, bytes.NewReader(payload)); code != 0 || out.String() != "" {
				t.Fatalf("prompt hook %d %q", code, out.String())
			}
			if code := watching.WatchGuard(env, strings.NewReader(`{"session_id":"claude-1"}`)); code != 0 {
				t.Fatalf("stop hook %d", code)
			}
			// The prompt hook asks once and the stop hook twice, each for at most hookWait.
			if took := time.Since(start); took > 3*hookWait+time.Second {
				t.Fatalf("the hooks waited %s", took)
			}
		})
	}
	t.Run("unreadable input", func(t *testing.T) {
		dir := dead(t)
		if code, out := runChannelHint(t, dir, "{not json"); code != 0 || out != "" {
			t.Fatalf("%d %q", code, out)
		}
		if code, out := runWatchGuard(t, dir, "{not json"); code != 0 || out != "" {
			t.Fatalf("%d %q", code, out)
		}
	})
}

func TestBoardDoingAndIdleFlags(t *testing.T) {
	_, dir := boardRig(t)
	if code, out, errOut := runTestCLI(t, dir, "board", "1", "--doing", "porting the parser"); code != 0 {
		t.Fatalf("--doing: %d %q %q", code, out, errOut)
	}
	b := readBoard(t, dir, 1)
	if b.Doing != "porting the parser" || !b.Turn || peers.BoardState(&clienv.Env{Dir: dir}, 1, b) != "working" {
		t.Fatalf("after --doing %+v", b)
	}
	if code, _, errOut := runTestCLI(t, dir, "board", "1", "--idle"); code != 0 {
		t.Fatalf("--idle: %d %q", code, errOut)
	}
	if b := readBoard(t, dir, 1); b.Turn {
		t.Fatalf("after --idle %+v", b)
	}
	// Session 2's harness is another process, so this one cannot set its line.
	if code, _, _ := runTestCLI(t, dir, "board", "2", "--doing", "posing"); code == 0 {
		t.Fatal("another caller set session 2's line")
	}
	if b := readBoard(t, dir, 2); b.Doing != "" {
		t.Fatalf("line %+v", b)
	}
}

// listenUnix opens a unix socket for a test and closes it when the test ends.
func listenUnix(t *testing.T, path string) net.Listener {
	t.Helper()
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	return ln
}

// Terminal work reaches the board while WhatsApp is not linked: it needs no send.
func TestBoardTurnWhileUnlinked(t *testing.T) {
	s, dir := boardRig(t)
	s.wa.(*fakeWA).user = ""
	if code, _, errOut := runTestCLI(t, dir, "board", "1", "--doing", "offline work"); code != 0 {
		t.Fatalf("--doing while unlinked: %d %q", code, errOut)
	}
	if b := readBoard(t, dir, 1); b.Doing != "offline work" {
		t.Fatalf("line %+v", b)
	}
}
