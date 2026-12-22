package app

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"walkie/internal/chatgroups"
	"walkie/internal/clienv"
	"walkie/internal/lifecycle"
	"walkie/internal/parking"
	"walkie/internal/phonestart"
	"walkie/internal/platform"
	"walkie/internal/statedir"
	"walkie/internal/workspaces"
)

// fakeTree answers from a table of "pid ppid command" lines and records what it signalled.
func fakeTree(lines map[int]struct {
	ppid    int
	command string
}, killed *[]int) platform.ProcessTree {
	return platform.ProcessTree{
		Look: func(pid int) (int, string, bool) {
			entry, ok := lines[pid]
			if !ok {
				return 0, "", false
			}
			return entry.ppid, entry.command, true
		},
		Kill: func(pid int) error { *killed = append(*killed, pid); return nil },
	}
}

func TestCloseAndGuardFindsTheNearestHarness(t *testing.T) {
	killed := []int{}
	tree := fakeTree(map[int]struct {
		ppid    int
		command string
	}{
		100: {90, "walkie exit"},
		90:  {80, "/bin/zsh -c ls"},
		80:  {70, "/Users/u/.local/bin/claude --dangerously-skip-permissions"},
		70:  {60, "/Users/u/.bun/bin/omp"},
		60:  {1, "zsh"},
	}, &killed)
	program, pid, ok := lifecycle.HarnessAncestor(100, tree)
	if !ok || program != "claude" || pid != 80 {
		t.Fatalf("ancestor: %q %d %v, want the nearest harness", program, pid, ok)
	}
	// omp and pi run under bun or node: the script path names the program then.
	if got := platform.ProgramOf("/Users/u/.bun/bin/bun /Users/u/.bun/bin/omp --resume"); got != "omp" {
		t.Fatalf("platform.ProgramOf gave %q", got)
	}
	if got := platform.ProgramOf("/Users/u/.bun/bin/bun /Users/u/.bun/bin/pi --session x"); got != "pi" {
		t.Fatalf("platform.ProgramOf gave %q", got)
	}
}

func TestCloseAndGuardNeverSignalsOutsideTheChain(t *testing.T) {
	// A chain that leaves the table, a self loop and pid 1 all answer no harness, so nothing
	// is ever signalled.
	for name, lines := range map[string]map[int]struct {
		ppid    int
		command string
	}{
		"broken chain": {100: {90, "walkie exit"}},
		"self loop":    {100: {100, "walkie exit"}},
		"orphan":       {100: {1, "walkie exit"}},
	} {
		killed := []int{}
		if program, pid, ok := lifecycle.HarnessAncestor(100, fakeTree(lines, &killed)); ok {
			t.Fatalf("%s: found %q at %d", name, program, pid)
		}
		if len(killed) != 0 {
			t.Fatalf("%s: killed %v", name, killed)
		}
	}
}

func TestCloseAndGuardExitRefusesBadInput(t *testing.T) {
	_, _, dir := newTestServer(t)
	// Arguments are a mistake; the walk never starts.
	if code, _, _ := runTestCLI(t, dir, "exit", "now"); code != 2 {
		t.Fatalf("exit now: exit %d, want 2", code)
	}
}

// exitRig is a daemon and a session bound to this harness, with the process chain replaced
// so nothing is signalled.
type exitRig struct {
	dir    string
	wa     *fakeWA
	killed *[]int
}

func newExitRig(t *testing.T, id, command string) exitRig {
	t.Helper()
	s, wa, dir := newTestServer(t)
	serveTest(t, s, dir)
	t.Setenv("CLAUDE_CODE_SESSION_ID", id)
	t.Setenv("WALKIE_HARNESS", "Claude Code")
	startSession(t, dir, "work")
	if err := os.WriteFile(filepath.Join(dir, "sessions", "1", "harness-id"), []byte(id+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	killed := []int{}
	old := lifecycle.ExitTree
	lifecycle.ExitTree = func() platform.ProcessTree {
		return fakeTree(map[int]struct {
			ppid    int
			command string
		}{
			os.Getpid(): {ppid: 1000, command: "walkie exit"},
			1000:        {ppid: 1, command: command},
		}, &killed)
	}
	t.Cleanup(func() { lifecycle.ExitTree = old })
	return exitRig{dir: dir, wa: wa, killed: &killed}
}

// TestCloseAndGuardExitCleanup keeps close and exit apart: exit cleans the group before it
// ends the harness, and never ends it at all when the cleanup failed or the target is not
// this harness's own session.
func TestCloseAndGuardExitCleanup(t *testing.T) {
	t.Run("exit closes the binding even while paused", func(t *testing.T) {
		rig := newExitRig(t, "c-1", "claude --resume c-1")
		// A paused session is still this harness's: the number and binding stay.
		if err := os.WriteFile(filepath.Join(rig.dir, "sessions", "1", "stop"), nil, 0600); err != nil {
			t.Fatal(err)
		}
		code, out, errOut := runTestCLI(t, rig.dir, "exit")
		if code != 0 {
			t.Fatalf("exit: exit %d (out %q err %q)", code, out, errOut)
		}
		if len(parkedIDs(t, rig.dir)) != 1 || len(rig.wa.left) != 0 || !strings.Contains(out, "parked its group") {
			t.Fatalf("exit must park the group first: parked %v left %v", parkedIDs(t, rig.dir), rig.wa.left)
		}
		if len(*rig.killed) != 1 || (*rig.killed)[0] != 1000 {
			t.Fatalf("killed %v, want the harness", *rig.killed)
		}
		if !strings.Contains(out, "resume with: claude --resume c-1") {
			t.Fatalf("exit printed %q", out)
		}
		if _, err := os.Stat(filepath.Join(rig.dir, "sessions", "1")); !os.IsNotExist(err) {
			t.Fatalf("exit must forget the closed session: %v", err)
		}
	})

	t.Run("a failed cleanup never ends the harness", func(t *testing.T) {
		rig := newExitRig(t, "c-1", "claude --resume c-1")
		breakParkedList(t, rig.dir)
		rig.wa.leaveErr = true
		code, out, _ := runTestCLI(t, rig.dir, "exit")
		if code != 1 || !strings.Contains(out, "NOT CLOSED") {
			t.Fatalf("exit with a failed cleanup: exit %d (out %q)", code, out)
		}
		if len(*rig.killed) != 0 {
			t.Fatalf("a failed cleanup must not end the harness: killed %v", *rig.killed)
		}
		if _, err := os.Stat(filepath.Join(rig.dir, "sessions", "1")); err != nil {
			t.Fatalf("a failed exit must keep the session: %v", err)
		}
	})

	t.Run("refuses a foreign session", func(t *testing.T) {
		rig := newExitRig(t, "c-1", "claude --resume c-1")
		// The session belongs to another harness session, so this exit is not its.
		if err := os.WriteFile(filepath.Join(rig.dir, "sessions", "1", "harness-id"), []byte("other-1\n"), 0600); err != nil {
			t.Fatal(err)
		}
		if code, _, errOut := runTestCLI(t, rig.dir, "exit", "1"); code != 1 || !strings.Contains(errOut, "another harness") {
			t.Fatalf("exit of a foreign session: exit %d (%q)", code, errOut)
		}
		if len(*rig.killed) != 0 || len(rig.wa.left) != 0 {
			t.Fatalf("a foreign session must stay: left %v killed %v", rig.wa.left, *rig.killed)
		}
	})

	t.Run("refuses a foreign session without a known id", func(t *testing.T) {
		rig := newExitRig(t, "c-1", "claude --resume c-1")
		// This shell knows no harness id, so it cannot prove the session is its own, and it
		// must say that instead of blaming another harness.
		t.Setenv("CLAUDE_CODE_SESSION_ID", "")
		if code, _, errOut := runTestCLI(t, rig.dir, "exit", "1"); code != 1 || !strings.Contains(errOut, "no harness id") || !strings.Contains(errOut, "walkie close 1") {
			t.Fatalf("exit of a session it cannot own: exit %d (%q)", code, errOut)
		}
		if len(*rig.killed) != 0 || len(rig.wa.left) != 0 {
			t.Fatalf("a session it cannot own must stay: left %v killed %v", rig.wa.left, *rig.killed)
		}
	})

	t.Run("refuses an ambiguous binding", func(t *testing.T) {
		rig := newExitRig(t, "c-1", "claude --resume c-1")
		// A second session bound to the same harness id: exit cannot tell which one it owns.
		if err := os.MkdirAll(filepath.Join(rig.dir, "sessions", "2"), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(rig.dir, "sessions", "2", "harness-id"), []byte("c-1\n"), 0600); err != nil {
			t.Fatal(err)
		}
		if code, _, errOut := runTestCLI(t, rig.dir, "exit"); code != 1 || !strings.Contains(errOut, "two sessions") {
			t.Fatalf("ambiguous exit: exit %d (%q)", code, errOut)
		}
		if len(*rig.killed) != 0 || len(rig.wa.left) != 0 {
			t.Fatalf("an ambiguous exit must stay: left %v killed %v", rig.wa.left, *rig.killed)
		}
	})

	t.Run("no session keeps the old exit", func(t *testing.T) {
		// With nothing bound to this harness, exit still only ends the harness itself.
		s, wa, dir := newTestServer(t)
		_ = s
		clearHarnessEnv(t)
		t.Setenv("WALKIE_HARNESS", "Claude Code")
		killed := []int{}
		old := lifecycle.ExitTree
		lifecycle.ExitTree = func() platform.ProcessTree {
			return fakeTree(map[int]struct {
				ppid    int
				command string
			}{
				os.Getpid(): {ppid: 1000, command: "walkie exit"},
				1000:        {ppid: 1, command: "claude --resume"},
			}, &killed)
		}
		t.Cleanup(func() { lifecycle.ExitTree = old })
		code, out, _ := runTestCLI(t, dir, "exit")
		if code != 0 || len(killed) != 1 || !strings.Contains(out, "resume with: claude") {
			t.Fatalf("no-session exit: exit %d (out %q killed %v)", code, out, killed)
		}
		if len(wa.left) != 0 {
			t.Fatalf("a no-session exit left %v", wa.left)
		}
	})
}

// newCodexExitRig is exit's rig for a Codex session: the process chain names the codex
// executable and the session is bound to this thread's id, so exit can prove it owns one.
func newCodexExitRig(t *testing.T, id string) exitRig {
	t.Helper()
	s, wa, dir := newTestServer(t)
	serveTest(t, s, dir)
	clearHarnessEnv(t)
	t.Setenv("CODEX_THREAD_ID", id)
	t.Setenv("WALKIE_HARNESS", "Codex")
	startSession(t, dir, "work")
	if err := os.WriteFile(filepath.Join(dir, "sessions", "1", "harness-id"), []byte(id+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	killed := []int{}
	old := lifecycle.ExitTree
	lifecycle.ExitTree = func() platform.ProcessTree {
		return fakeTree(map[int]struct {
			ppid    int
			command string
		}{
			os.Getpid(): {ppid: 1000, command: "walkie exit"},
			// The installed Codex binary, so the chain is the one exit really meets.
			1000: {ppid: 1, command: "/opt/homebrew/bin/codex"},
		}, &killed)
	}
	t.Cleanup(func() { lifecycle.ExitTree = old })
	return exitRig{dir: dir, wa: wa, killed: &killed}
}

// Unsupported Codex sessions stay available until their CLI identity can be proved.
func TestCodexExitPreservesHarness(t *testing.T) {
	t.Run("an unsupported session stays open", func(t *testing.T) {
		rig := newCodexExitRig(t, "t-1")
		// A second session belongs to another harness session and must keep its group.
		other := filepath.Join(rig.dir, "sessions", "2")
		if err := os.MkdirAll(other, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(other, "harness-id"), []byte("other-1\n"), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(other, "group"), []byte("120363000000000002@g.us\n"), 0600); err != nil {
			t.Fatal(err)
		}
		code, out, errOut := runTestCLI(t, rig.dir, "exit")
		if code != 1 {
			t.Fatalf("exit: exit %d, want 1 (out %q err %q)", code, out, errOut)
		}
		if len(*rig.killed) != 0 {
			t.Fatalf("exit must never signal Codex: killed %v", *rig.killed)
		}
		if len(rig.wa.left) != 0 || len(rig.wa.deleted) != 0 || !newCLI(rig.dir).SessionExists(1) {
			t.Fatal("unsupported exit closed its session")
		}
		if got := readSessionFile(t, rig.dir, 2, "group"); strings.TrimSpace(got) != "120363000000000002@g.us" {
			t.Fatalf("exit touched another session's group: %q", got)
		}
		if errOut == "" || strings.Contains(out, "is closed") {
			t.Fatalf("refusal must precede cleanup: %q %q", out, errOut)
		}
	})

	t.Run("an unsupported paused binding stays open", func(t *testing.T) {
		rig := newCodexExitRig(t, "t-1")
		if err := os.WriteFile(filepath.Join(rig.dir, "sessions", "1", "stop"), nil, 0600); err != nil {
			t.Fatal(err)
		}
		code, out, _ := runTestCLI(t, rig.dir, "exit")
		if code != 1 || len(*rig.killed) != 0 || len(rig.wa.left) != 0 {
			t.Fatalf("paused exit: exit %d (out %q) killed %v left %v", code, out, *rig.killed, rig.wa.left)
		}
		if !newCLI(rig.dir).SessionExists(1) {
			t.Fatal("paused session lost")
		}
	})

	t.Run("no binding refuses automatic exit", func(t *testing.T) {
		// No session is bound to this Codex thread, so exit closes nothing and ends nothing.
		s, wa, dir := newTestServer(t)
		serveTest(t, s, dir)
		clearHarnessEnv(t)
		t.Setenv("CODEX_THREAD_ID", "t-2")
		t.Setenv("WALKIE_HARNESS", "Codex")
		killed := []int{}
		old := lifecycle.ExitTree
		lifecycle.ExitTree = func() platform.ProcessTree {
			return fakeTree(map[int]struct {
				ppid    int
				command string
			}{
				os.Getpid(): {ppid: 1000, command: "walkie exit"},
				1000:        {ppid: 1, command: "/opt/homebrew/bin/codex"},
			}, &killed)
		}
		t.Cleanup(func() { lifecycle.ExitTree = old })
		code, out, errOut := runTestCLI(t, dir, "exit")
		if code != 1 || len(killed) != 0 || len(wa.left) != 0 {
			t.Fatalf("no-session exit: exit %d (out %q) killed %v left %v", code, out, killed, wa.left)
		}
		if !strings.Contains(errOut, "no owned Walkie session") {
			t.Fatalf("no-session exit: %q %q", out, errOut)
		}
	})

	t.Run("a shell with both ids finds the session bound to the thread id", func(t *testing.T) {
		rig := newCodexExitRig(t, "t-1")
		// Start stored the thread id. A session id in the same shell must not hide it.
		t.Setenv("CODEX_SESSION_ID", "root-1")
		_, _, errOut := runTestCLI(t, rig.dir, "exit")
		if strings.Contains(errOut, "no owned Walkie session") {
			t.Fatalf("exit did not find the session bound to the thread id: %q", errOut)
		}
		if len(*rig.killed) != 0 {
			t.Fatalf("exit must never signal Codex: killed %v", *rig.killed)
		}
	})

	t.Run("a foreign binding stays untouched", func(t *testing.T) {
		rig := newCodexExitRig(t, "t-1")
		if err := os.WriteFile(filepath.Join(rig.dir, "sessions", "1", "harness-id"), []byte("other-1\n"), 0600); err != nil {
			t.Fatal(err)
		}
		if code, _, errOut := runTestCLI(t, rig.dir, "exit", "1"); code != 1 || !strings.Contains(errOut, "another harness") {
			t.Fatalf("exit of a foreign session: exit %d (%q)", code, errOut)
		}
		if len(*rig.killed) != 0 || len(rig.wa.left) != 0 {
			t.Fatalf("a foreign session must stay: left %v killed %v", rig.wa.left, *rig.killed)
		}
	})

	t.Run("an ambiguous binding stays untouched", func(t *testing.T) {
		rig := newCodexExitRig(t, "t-1")
		if err := os.MkdirAll(filepath.Join(rig.dir, "sessions", "2"), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(rig.dir, "sessions", "2", "harness-id"), []byte("t-1\n"), 0600); err != nil {
			t.Fatal(err)
		}
		if code, _, errOut := runTestCLI(t, rig.dir, "exit"); code != 1 || !strings.Contains(errOut, "two sessions") {
			t.Fatalf("ambiguous exit: exit %d (%q)", code, errOut)
		}
		if len(*rig.killed) != 0 || len(rig.wa.left) != 0 {
			t.Fatalf("an ambiguous exit must stay: left %v killed %v", rig.wa.left, *rig.killed)
		}
	})

}

// askDecision reads what the question guard printed.
func askDecision(t *testing.T, out string) (decision, reason string) {
	t.Helper()
	var answer struct {
		Hook struct {
			Decision string `json:"permissionDecision"`
			Reason   string `json:"permissionDecisionReason"`
		} `json:"hookSpecificOutput"`
	}
	if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &answer); err != nil {
		t.Fatalf("guard output %q: %v", out, err)
	}
	return answer.Hook.Decision, answer.Hook.Reason
}

// askGuard gives what the question guard prints for a question of conversation id.
func askGuard(t *testing.T, dir, id string) string {
	t.Helper()
	var buf strings.Builder
	env := &clienv.Env{Dir: dir, Out: &buf, Err: &buf}
	if code := lifecycle.AskGuard(env, strings.NewReader(`{"session_id":"`+id+`"}`)); code != 0 {
		t.Fatalf("guard: exit %d", code)
	}
	return buf.String()
}

func TestCloseAndGuardAsksOnWhatsAppWhileWatched(t *testing.T) {
	s, _, dir := newTestServer(t)
	serveTest(t, s, dir)
	clearHarnessEnv(t)
	t.Setenv("WALKIE_HARNESS", "Claude Code")
	t.Setenv("CLAUDE_CODE_SESSION_ID", "c-9")
	startSession(t, dir, "work")
	old := platform.ProcessCommand
	platform.ProcessCommand = func(pid int) string { return "walkie watch 1" }
	t.Cleanup(func() { platform.ProcessCommand = old })
	if err := statedir.WriteFile(filepath.Join(dir, "sessions", "1", "watch.pid"), "4242\n"); err != nil {
		t.Fatal(err)
	}

	code, _, _ := runTestCLI(t, dir, "ask-guard")
	if code != 0 {
		t.Fatalf("ask-guard: exit %d", code)
	}
	// The hook input names this session, and the guard refuses the terminal question.
	guard := func(payload string) (int, string) {
		var buf strings.Builder
		c := &cli{Env: clienv.Env{Dir: dir, In: strings.NewReader(payload), Out: &buf, Err: &buf}}
		return lifecycle.AskGuard(&c.Env, c.In), buf.String()
	}
	code, out := guard(`{"session_id":"c-9"}`)
	if code != 0 {
		t.Fatalf("guard: exit %d", code)
	}
	if decision, reason := askDecision(t, out); decision != "deny" || !strings.Contains(reason, "walkie send 1 --ask") {
		t.Fatalf("guard output %q", out)
	}

	// Any doubt lets the question through: no id, another id, a stopped session, a watcher
	// pid that is not the watcher.
	for name, payload := range map[string]string{
		"empty":      ``,
		"not json":   `{oops`,
		"no id":      `{"session_id":""}`,
		"another id": `{"session_id":"c-other"}`,
	} {
		if _, got := guard(payload); strings.TrimSpace(got) != "" {
			t.Fatalf("%s: guard refused a question it should let through: %q", name, got)
		}
	}
	if err := statedir.WriteFile(filepath.Join(dir, "sessions", "1", "stop"), ""); err != nil {
		t.Fatal(err)
	}
	if _, got := guard(`{"session_id":"c-9"}`); strings.TrimSpace(got) != "" {
		t.Fatalf("a stopped session must let the question through: %q", got)
	}
	lifecycle.RemoveFiles(filepath.Join(dir, "sessions", "1"), "stop")
	// A pid that is the old script, another session's watcher or something else is not this
	// session's watcher, so the question goes through.
	for _, command := range []string{
		"/usr/bin/sleep 300",
		"zsh /x/scripts/walkie-watch.sh 1",
		"walkie-watch.sh 1",
		"walkie watch 10",
	} {
		platform.ProcessCommand = func(pid int) string { return command }
		if _, got := guard(`{"session_id":"c-9"}`); strings.TrimSpace(got) != "" {
			t.Fatalf("%q must let the question through: %q", command, got)
		}
	}
	// The detached watcher and its child are this session's watcher, so the question is refused.
	for _, command := range []string{
		"/usr/local/bin/walkie watch 1",
		"walkie watch 1 --detach",
		"/usr/local/bin/walkie watch 1 --detach-child",
	} {
		platform.ProcessCommand = func(pid int) string { return command }
		if _, got := guard(`{"session_id":"c-9"}`); !strings.Contains(got, "walkie send 1 --ask") {
			t.Fatalf("%q must refuse the question: %q", command, got)
		}
	}
}

// launchedNotJoined makes this process look like an agent walkie opened for a phone group that
// has no session yet: a started worker on the workspace record, the group's open claim, and the
// launch variables the agent was given.
func launchedNotJoined(t *testing.T, dir string) {
	t.Helper()
	root := t.TempDir()
	w, err := workspaces.New(root, root, "dir")
	if err != nil {
		t.Fatal(err)
	}
	w.Workers = []workspaces.WorkerEntry{{Launch: "tok", Stage: "started"}}
	if err := workspaces.SaveIn(dir, w); err != nil {
		t.Fatal(err)
	}
	if err := chatgroups.SavePendingGroup(dir, chatgroups.PendingGroup{Group: adoptGroup, Workspace: w.ID, Launch: "tok"}); err != nil {
		t.Fatal(err)
	}
	for name, value := range map[string]string{"WALKIE_WORKSPACE": w.ID, "WALKIE_ROLE": "worker", "WALKIE_LAUNCH": "tok", "WALKIE_GROUP": adoptGroup} {
		t.Setenv(name, value)
	}
}

func TestAskGuardSendsAnAgentThatHasNotJoinedToItsStart(t *testing.T) {
	// Conversation c-1 holds session 1, so it did join, whatever the launch record says.
	_, dir := guardFixture(t, 1, "c-1")
	launchedNotJoined(t, dir)
	if decision, reason := askDecision(t, askGuard(t, dir, "new-1")); decision != "deny" || reason != phonestart.NotJoinedReason {
		t.Fatalf("the guard gave %q with %q, want a deny with the join reason", decision, reason)
	}
	if out := askGuard(t, dir, "c-1"); out != "" {
		t.Fatalf("the guard refused the question of a conversation that holds a session: %q", out)
	}
}

func TestAskGuardLetsAPausedWaiterThrough(t *testing.T) {
	for _, mark := range []string{"stop", "idle"} {
		t.Run(mark, func(t *testing.T) {
			r := newPausedWatchRig(t, "Claude Code")
			old := platform.ProcessCommand
			platform.ProcessCommand = func(int) string { return "walkie watch 1" }
			t.Cleanup(func() { platform.ProcessCommand = old })
			r.run(t)
			r.pause(t)
			if mark == "idle" {
				statedir.WriteFile(r.path("idle"), "")
				os.Remove(r.path("stop"))
			}
			r.stillRunning(t)
			var buf strings.Builder
			c := &cli{Env: clienv.Env{Dir: r.dir, Out: &buf, Err: &buf}}
			lifecycle.AskGuard(&c.Env, strings.NewReader(`{"session_id":"own-id"}`))
			if strings.Contains(buf.String(), "deny") {
				t.Fatalf("the guard refused a question for a paused session: %q", buf.String())
			}
		})
	}
}

// seedDelivery writes plain files under delivery/<n>, the way an open record, its claim file
// and a done record sit there.
func seedDelivery(t *testing.T, dir string, n string, names ...string) {
	t.Helper()
	for _, name := range names {
		path := filepath.Join(dir, "delivery", n, name)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("{}\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}
}

// deliveryNames lists what sits directly in the delivery folder.
func deliveryNames(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(dir, "delivery"))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

// A closed session's delivery records go with it, and only its own.
func TestCloseRemovesDeliveryRecords(t *testing.T) {
	setup := func(t *testing.T) (*fakeWA, string) {
		s, wa, dir := newTestServer(t)
		serveTest(t, s, dir)
		t.Setenv("WALKIE_HARNESS", "Claude Code")
		startSession(t, dir, "work")
		return wa, dir
	}

	t.Run("close removes the open records, claim files and done folder of that session only", func(t *testing.T) {
		_, dir := setup(t)
		seedDelivery(t, dir, "1", "q1.json", "q1.claim", "done/q0.json", "done/q0.claim")
		seedDelivery(t, dir, "2", "q9.json")
		if code, out, errOut := runTestCLI(t, dir, "close", "1"); code != 0 {
			t.Fatalf("close: exit %d (out %q err %q)", code, out, errOut)
		}
		if got := deliveryNames(t, dir); !slices.Equal(got, []string{"2"}) {
			t.Fatalf("delivery folder holds %v, want only 2", got)
		}
		if _, err := os.Stat(filepath.Join(dir, "delivery", "2", "q9.json")); err != nil {
			t.Fatalf("another session's record is gone: %v", err)
		}
	})

	t.Run("a close that cannot forget the session keeps its records", func(t *testing.T) {
		if os.Geteuid() == 0 {
			t.Skip("root removes anywhere")
		}
		_, dir := setup(t)
		seedDelivery(t, dir, "1", "q1.json", "q1.claim", "done/q0.json")
		if err := os.Chmod(filepath.Join(dir, "sessions"), 0500); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.Chmod(filepath.Join(dir, "sessions"), 0700) })
		code, out, _ := runTestCLI(t, dir, "close", "1")
		if code != 1 || !strings.Contains(out, "cannot forget the session") {
			t.Fatalf("close with an unremovable folder: exit %d (%q)", code, out)
		}
		for _, name := range []string{"q1.json", "q1.claim", "done/q0.json"} {
			if _, err := os.Stat(filepath.Join(dir, "delivery", "1", name)); err != nil {
				t.Fatalf("a failed close lost %s: %v", name, err)
			}
		}
		// No private leftover stays next to the restored folder.
		if got := deliveryNames(t, dir); !slices.Equal(got, []string{"1"}) {
			t.Fatalf("delivery folder holds %v, want only 1", got)
		}
	})

	t.Run("a close with no delivery folder still succeeds", func(t *testing.T) {
		_, dir := setup(t)
		if code, out, errOut := runTestCLI(t, dir, "close", "1"); code != 0 {
			t.Fatalf("close: exit %d (out %q err %q)", code, out, errOut)
		}
	})

	t.Run("a symlink in place of the folder is removed as a link", func(t *testing.T) {
		_, dir := setup(t)
		outside := t.TempDir()
		if err := os.WriteFile(filepath.Join(outside, "keep.json"), []byte("{}\n"), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(dir, "delivery"), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outside, filepath.Join(dir, "delivery", "1")); err != nil {
			t.Fatal(err)
		}
		if code, out, errOut := runTestCLI(t, dir, "close", "1"); code != 0 {
			t.Fatalf("close: exit %d (out %q err %q)", code, out, errOut)
		}
		if _, err := os.Lstat(filepath.Join(dir, "delivery", "1")); !os.IsNotExist(err) {
			t.Fatalf("the link stayed: %v", err)
		}
		if _, err := os.Stat(filepath.Join(outside, "keep.json")); err != nil {
			t.Fatalf("close followed the link and removed what it points to: %v", err)
		}
	})
}

// exit points to walkie close for a session of another harness session. From a scoped shell that
// close is refused for a session outside its workspace, so the hint would only send it round.
func TestExitDropsTheCloseHintOutsideTheScope(t *testing.T) {
	for _, tc := range []struct {
		name   string
		scoped bool
		n      string
		hint   bool
	}{
		{"outside the scope", true, "3", false},
		{"inside the scope", true, "2", true},
		{"an unscoped shell", false, "3", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, dir, a := scopedRig(t)
			// The rig's session 1 is this identity's dispatcher, so an unscoped shell has none.
			if tc.scoped {
				asDispatcherOf(t, a)
			}
			statedir.WriteFile(filepath.Join(dir, "sessions", tc.n, "harness"), "OMP\n")
			statedir.WriteFile(filepath.Join(dir, "sessions", tc.n, "harness-id"), "someone-else\n")
			code, out, errOut := runTestCLI(t, dir, "exit", tc.n)
			if code != 1 || !strings.Contains(errOut, "harness session") || strings.Contains(errOut, "run walkie close "+tc.n+" instead") != tc.hint {
				t.Fatalf("exit %d out %q err %q", code, out, errOut)
			}
		})
	}
}

// A close parks the group in place of leaving it, and unpins the session's pin on the way.
// When the daemon falls back to the old path, the line says the group was left.
func TestCloseParksItsGroup(t *testing.T) {
	t.Run("parks", func(t *testing.T) {
		s, wa, dir := newTestServer(t)
		serveTest(t, s, dir)
		t.Setenv("WALKIE_HARNESS", "Claude Code")
		startSession(t, dir, "done")
		group := strings.TrimSpace(readSessionFile(t, dir, 1, "group"))
		if err := os.WriteFile(filepath.Join(dir, "sessions", "1", "status-id"), []byte("PINNED1"), 0o600); err != nil {
			t.Fatal(err)
		}
		code, out, errOut := runTestCLI(t, dir, "close", "1")
		if code != 0 || !strings.Contains(out, "session #1: parked its group") {
			t.Fatalf("close: exit %d (%q %q)", code, out, errOut)
		}
		if ok, _ := parking.HasParked(dir, group); !ok || len(wa.left) != 0 || len(wa.deleted) != 0 {
			t.Fatalf("close must park, not leave: parked %v left %v deleted %v", ok, wa.left, wa.deleted)
		}
		if !slices.Contains(wa.calls, "unpin "+group+" PINNED1") {
			t.Fatalf("the session pin was not unpinned: %v", wa.calls)
		}
	})
	t.Run("parks with five groups parked", func(t *testing.T) {
		s, wa, dir := newTestServer(t)
		serveTest(t, s, dir)
		t.Setenv("WALKIE_HARNESS", "Claude Code")
		startSession(t, dir, "done")
		for i := 1; i <= 5; i++ {
			if err := addParked(dir, workspaces.ParkedGroup{ID: parkedTestID(i), Number: i, Parked: platform.LeaseNow()}); err != nil {
				t.Fatal(err)
			}
		}
		code, out, errOut := runTestCLI(t, dir, "close", "1")
		if code != 0 || !strings.Contains(out, "session #1: parked its group") || len(wa.left) != 0 || len(wa.deleted) != 0 {
			t.Fatalf("close with five parked: exit %d (%q %q) left %v deleted %v", code, out, errOut, wa.left, wa.deleted)
		}
	})
}

// parkedIDs lists the parked group ids, so a close test can see its group was parked.
func parkedIDs(t testing.TB, dir string) []string {
	t.Helper()
	list, err := parking.LoadParked(dir)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, g := range list {
		ids = append(ids, g.ID)
	}
	return ids
}

// breakParkedList makes every park fall back to a leave, so a test that fails the leave fails
// the whole close.
func breakParkedList(t testing.TB, dir string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, parking.ParkedGroupsFile), []byte("{broken"), 0o600); err != nil {
		t.Fatal(err)
	}
}
