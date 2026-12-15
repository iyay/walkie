package app

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"walkie/internal/lifecycle"
	"walkie/internal/platform"
)

// TestOpenCodeExitExecutableIdentity keeps the installed V2 executable recognizable and
// nothing else: the ancestor lookup normalizes the exact basename opencode.exe and leaves
// every other .exe alone.
func TestOpenCodeExitExecutableIdentity(t *testing.T) {
	real := "/Users/u/.bun/install/global/node_modules/@opencode/cli/bin/opencode.exe"
	for command, want := range map[string]string{
		real:                             "opencode",
		"opencode.exe":                   "opencode",
		"opencode.exe --version":         "opencode",
		"bun " + real:                    "opencode",
		"/opt/homebrew/bin/opencode":     "opencode",
		"/usr/local/bin/opencode-helper": "opencode-helper",
		"/usr/local/bin/myopencode.exe":  "myopencode.exe",
		"/usr/local/bin/codex.exe":       "codex.exe",
	} {
		if got := platform.ProgramOf(command); got != want {
			t.Errorf("platform.ProgramOf(%q) = %q, want %q", command, got, want)
		}
	}

	killed := []int{}
	tree := fakeTree(map[int]struct {
		ppid    int
		command string
	}{
		100: {ppid: 1, command: real},
	}, &killed)
	program, pid, ok := lifecycle.HarnessAncestor(100, tree)
	if !ok || program != "opencode" || pid != 100 {
		t.Fatalf("ancestor of the installed executable: %q %d %v, want opencode 100 true", program, pid, ok)
	}

	// A lookalike still answers no harness, and no run records a signal.
	killed = []int{}
	tree = fakeTree(map[int]struct {
		ppid    int
		command string
	}{
		100: {ppid: 1, command: "/usr/local/bin/myopencode.exe"},
	}, &killed)
	if program, pid, ok := lifecycle.HarnessAncestor(100, tree); ok || program != "" || pid != 0 {
		t.Fatalf("a lookalike executable must not name a harness: %q %d %v", program, pid, ok)
	}
}

// newOpenCodeExitRig is a daemon and a session bound to an OpenCode session id. The process
// chain names no harness, so only the paired flags can supply the identity.
func newOpenCodeExitRig(t *testing.T, id string) exitRig {
	t.Helper()
	stubOpenCodeModel(t)
	s, wa, dir := newTestServer(t)
	serveTest(t, s, dir)
	clearHarnessEnv(t)
	if code, out, errOut := runTestCLI(t, dir, "start", "--harness", "OpenCode", "--harness-id", id); code != 0 {
		t.Fatalf("start: exit %d (out %q err %q)", code, out, errOut)
	}
	killed := []int{}
	old := lifecycle.ExitTree
	lifecycle.ExitTree = func() platform.ProcessTree {
		return fakeTree(map[int]struct {
			ppid    int
			command string
		}{
			os.Getpid(): {ppid: 1000, command: "walkie exit"},
			1000:        {ppid: 1, command: "/bin/zsh"},
		}, &killed)
	}
	t.Cleanup(func() { lifecycle.ExitTree = old })
	return exitRig{dir: dir, wa: wa, killed: &killed}
}

// TestOpenCodeExitOwnedCleanup proves the invocation-scoped identity rules: only a matching
// OpenCode binding closes, every refusal happens before any mutation, and no OpenCode exit
// ever signals a process.
func TestOpenCodeExitOwnedCleanup(t *testing.T) {
	t.Run("closes the matching binding through the paired flags", func(t *testing.T) {
		rig := newOpenCodeExitRig(t, "ses_abc")
		// The plugin child may inherit another harness's environment; the flags still decide.
		t.Setenv("WALKIE_HARNESS", "Claude Code")
		t.Setenv("CLAUDECODE", "1")
		t.Setenv("CLAUDE_CODE_SESSION_ID", "c-1")
		code, out, errOut := runTestCLI(t, rig.dir, "exit", "--harness", "OpenCode", "--harness-id", "ses_abc")
		if code != 1 {
			t.Fatalf("exit: exit %d, want 1 (out %q err %q)", code, out, errOut)
		}
		if len(*rig.killed) != 0 {
			t.Fatalf("exit must never signal OpenCode: killed %v", *rig.killed)
		}
		if got := parkedIDs(t, rig.dir); len(got) != 1 || got[0] != "120363000000000001@g.us" || len(rig.wa.left) != 0 {
			t.Fatalf("exit must park only its own group: parked %v left %v", got, rig.wa.left)
		}
		if _, err := os.Stat(filepath.Join(rig.dir, "sessions", "1")); !os.IsNotExist(err) {
			t.Fatalf("exit must forget the closed session: %v", err)
		}
		if !strings.Contains(out, "resume with: opencode --session ses_abc") {
			t.Fatalf("exit printed %q", out)
		}
		if !strings.Contains(out, "session #1 is closed") || !strings.Contains(out, "OpenCode keeps running") || !strings.Contains(out, "Ctrl+C") {
			t.Fatalf("exit must say what closed and ask for a manual exit: %q", out)
		}
	})

	t.Run("closes a paused binding and an explicitly numbered one", func(t *testing.T) {
		rig := newOpenCodeExitRig(t, "ses_abc")
		if err := os.WriteFile(filepath.Join(rig.dir, "sessions", "1", "stop"), nil, 0600); err != nil {
			t.Fatal(err)
		}
		code, out, _ := runTestCLI(t, rig.dir, "exit", "1", "--harness", "OpenCode", "--harness-id", "ses_abc")
		if code != 1 || len(*rig.killed) != 0 || len(parkedIDs(t, rig.dir)) != 1 {
			t.Fatalf("paused exit: exit %d (out %q) killed %v parked %v", code, out, *rig.killed, parkedIDs(t, rig.dir))
		}
		if !strings.Contains(out, "session #1 is closed") || !strings.Contains(out, "Ctrl+C") {
			t.Fatalf("paused exit must say what closed and ask for a manual exit: %q", out)
		}
	})

	t.Run("nothing to close still asks for a manual exit", func(t *testing.T) {
		rig := newOpenCodeExitRig(t, "ses_abc")
		if code, out, errOut := runTestCLI(t, rig.dir, "exit", "--harness", "OpenCode", "--harness-id", "ses_other"); code != 1 || !strings.Contains(out, "nothing to close") || !strings.Contains(out, "Ctrl+C") {
			t.Fatalf("unbound identity: exit %d (out %q err %q)", code, out, errOut)
		}
		if len(*rig.killed) != 0 || len(rig.wa.left) != 0 {
			t.Fatalf("an unbound identity must close nothing: killed %v left %v", *rig.killed, rig.wa.left)
		}
	})

	t.Run("refuses a foreign explicit target", func(t *testing.T) {
		rig := newOpenCodeExitRig(t, "ses_abc")
		if code, _, errOut := runTestCLI(t, rig.dir, "exit", "1", "--harness", "OpenCode", "--harness-id", "ses_other"); code != 1 || !strings.Contains(errOut, "another harness session") || strings.Contains(errOut, "walkie close") {
			t.Fatalf("foreign target: exit %d (%q)", code, errOut)
		}
		if len(*rig.killed) != 0 || len(rig.wa.left) != 0 {
			t.Fatalf("a foreign target must stay: killed %v left %v", *rig.killed, rig.wa.left)
		}
	})

	t.Run("refuses an unbound explicit target", func(t *testing.T) {
		rig := newOpenCodeExitRig(t, "ses_abc")
		if err := os.Remove(filepath.Join(rig.dir, "sessions", "1", "harness-id")); err != nil {
			t.Fatal(err)
		}
		if code, _, errOut := runTestCLI(t, rig.dir, "exit", "1", "--harness", "OpenCode", "--harness-id", "ses_abc"); code != 1 || !strings.Contains(errOut, "not bound") || strings.Contains(errOut, "walkie close") {
			t.Fatalf("unbound target: exit %d (%q)", code, errOut)
		}
		if len(*rig.killed) != 0 || len(rig.wa.left) != 0 {
			t.Fatalf("an unbound target must stay: killed %v left %v", *rig.killed, rig.wa.left)
		}
	})

	t.Run("refuses an ambiguous binding", func(t *testing.T) {
		rig := newOpenCodeExitRig(t, "ses_abc")
		second := filepath.Join(rig.dir, "sessions", "2")
		if err := os.MkdirAll(second, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(second, "harness-id"), []byte("ses_abc\n"), 0600); err != nil {
			t.Fatal(err)
		}
		if code, _, errOut := runTestCLI(t, rig.dir, "exit", "--harness", "OpenCode", "--harness-id", "ses_abc"); code != 1 || !strings.Contains(errOut, "walkie_exit") || strings.Contains(errOut, "walkie close") {
			t.Fatalf("ambiguous exit: exit %d (%q)", code, errOut)
		}
		if len(*rig.killed) != 0 || len(rig.wa.left) != 0 {
			t.Fatalf("an ambiguous exit must stay: killed %v left %v", *rig.killed, rig.wa.left)
		}
	})

	t.Run("a failed cleanup keeps the session and OpenCode", func(t *testing.T) {
		rig := newOpenCodeExitRig(t, "ses_abc")
		breakParkedList(t, rig.dir)
		rig.wa.leaveErr = true
		code, out, _ := runTestCLI(t, rig.dir, "exit", "--harness", "OpenCode", "--harness-id", "ses_abc")
		if code != 1 || !strings.Contains(out, "NOT CLOSED") {
			t.Fatalf("exit with a failed cleanup: exit %d (out %q)", code, out)
		}
		if strings.Contains(out, "Ctrl+C") {
			t.Fatalf("a failed cleanup must not claim the session closed: %q", out)
		}
		if len(*rig.killed) != 0 {
			t.Fatalf("a failed cleanup must not signal OpenCode: killed %v", *rig.killed)
		}
		if _, err := os.Stat(filepath.Join(rig.dir, "sessions", "1")); err != nil {
			t.Fatalf("a failed exit must keep the session: %v", err)
		}
	})

	t.Run("rejects missing, malformed, duplicated and foreign identity flags", func(t *testing.T) {
		rig := newOpenCodeExitRig(t, "ses_abc")
		cases := map[string][]string{
			"only the name":        {"--harness", "OpenCode"},
			"only the id":          {"--harness-id", "ses_abc"},
			"malformed id":         {"--harness", "OpenCode", "--harness-id", "nope"},
			"another harness name": {"--harness", "Codex", "--harness-id", "ses_abc"},
			"duplicate harness":    {"--harness", "OpenCode", "--harness", "OpenCode", "--harness-id", "ses_abc"},
			"duplicate harness id": {"--harness", "OpenCode", "--harness-id", "ses_abc", "--harness-id", "ses_abc"},
		}
		for name, args := range cases {
			code, out, errOut := runTestCLI(t, rig.dir, append([]string{"exit"}, args...)...)
			if code != 2 || out != "" || errOut == "" {
				t.Fatalf("%s: exit %d (out %q err %q), want usage", name, code, out, errOut)
			}
		}
		if len(*rig.killed) != 0 || len(rig.wa.left) != 0 {
			t.Fatalf("bad flags must mutate nothing: killed %v left %v", *rig.killed, rig.wa.left)
		}
	})

	t.Run("a direct OpenCode exit names the plugin tool", func(t *testing.T) {
		// The walkie CLI runs under the OpenCode executable but names no session of its own.
		stubOpenCodeModel(t)
		s, wa, dir := newTestServer(t)
		serveTest(t, s, dir)
		clearHarnessEnv(t)
		if code, out, errOut := runTestCLI(t, dir, "start", "--harness", "OpenCode", "--harness-id", "ses_abc"); code != 0 {
			t.Fatalf("start: exit %d (out %q err %q)", code, out, errOut)
		}
		killed := []int{}
		old := lifecycle.ExitTree
		lifecycle.ExitTree = func() platform.ProcessTree {
			return fakeTree(map[int]struct {
				ppid    int
				command string
			}{
				os.Getpid(): {ppid: 1000, command: "walkie exit"},
				1000:        {ppid: 1, command: "/Users/u/.bun/install/global/node_modules/@opencode/cli/bin/opencode.exe"},
			}, &killed)
		}
		t.Cleanup(func() { lifecycle.ExitTree = old })
		code, _, errOut := runTestCLI(t, dir, "exit")
		if code != 1 || !strings.Contains(errOut, "walkie_exit") {
			t.Fatalf("direct OpenCode exit: exit %d (%q), want the plugin tool named", code, errOut)
		}
		if len(killed) != 0 || len(wa.left) != 0 {
			t.Fatalf("a direct OpenCode exit must close nothing: killed %v left %v", killed, wa.left)
		}
	})
}
