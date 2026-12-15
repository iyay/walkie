package app

import (
	"maps"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"walkie/internal/clienv"
	"walkie/internal/statedir"
	"walkie/internal/watching"
)

// claudeHookRig is boardRig with session 1 run by Claude Code as claude-1. The process running
// the hooks has a Claude Code above it, 9600002, whose own entry in Claude's list names entry
// (none when empty). Session 1's recorded process is 9600003, the shell above that Claude, so the
// daemon takes this process for session 1 while its Claude runs a conversation of its own.
func claudeHookRig(t *testing.T, entry string) string {
	t.Helper()
	_, dir := boardRig(t)
	d := statedir.SessionDir(dir, 1)
	statedir.WriteFile(filepath.Join(d, "harness"), "Claude Code\n")
	statedir.WriteFile(filepath.Join(d, "harness-id"), "claude-1\n")
	statedir.WriteFile(filepath.Join(d, "harness-pid"), `{"pid":9600003,"start":`+strconv.FormatInt(boardAt.Unix(), 10)+"}\n")
	useFakeProcs(t, map[int]fakeProc{
		os.Getpid(): {ppid: 9600002, command: "/tmp/walkie.test", start: lstart(boardAt)},
		9600002:     {ppid: 9600003, command: "claude", start: lstart(boardAt)},
		9600003:     {ppid: 1, command: "-zsh", start: lstart(boardAt)},
	})
	useClaudeList(t)
	claimClock(t, nil)
	if entry != "" {
		claudeEntry(t, 9600002, entry, boardAt)
	}
	return dir
}

// A Claude Code process in another conversation ends a turn with claude-1's id. It is not
// session 1's agent, so session 1's board line keeps its turn and the hook says nothing. With
// its own id in the list, or no entry, the stop ends the turn as before.
func TestClaudeStopHookFromAnotherConversationKeepsTheBoard(t *testing.T) {
	for _, tc := range []struct {
		entry string
		ends  bool
	}{{"other-conv", false}, {"claude-1", true}, {"", true}} {
		t.Run("entry "+tc.entry, func(t *testing.T) {
			dir := claudeHookRig(t, tc.entry)
			prompt(t, dir, "a turn", t.TempDir())
			if b := readBoard(t, dir, 1); !b.Turn {
				t.Fatalf("the prompt started no turn: %+v", b)
			}
			code, out := runWatchGuard(t, dir, `{"session_id":"claude-1","hook_event_name":"Stop"}`)
			if code != 0 || (!tc.ends && out != "") {
				t.Fatalf("exit %d, printed %q", code, out)
			}
			if b := readBoard(t, dir, 1); b.Turn == tc.ends {
				t.Fatalf("turn %v after the stop, want it ended %v", b.Turn, tc.ends)
			}
		})
	}
}

// claudeGuardRig is session 1 of a Claude Code agent, claude-1, on WhatsApp with no watcher,
// whose recorded process is gone. The hooks run under a Claude Code, 9600002, whose own entry
// in Claude's list names entry (none when empty).
func claudeGuardRig(t *testing.T, entry string) (*cli, string) {
	t.Helper()
	c, dir := guardFixture(t, 1, "claude-1")
	d := c.SessionDir(1)
	statedir.WriteFile(filepath.Join(d, "harness"), "Claude Code\n")
	statedir.WriteFile(filepath.Join(d, "harness-pid"), `{"pid":9100001,"start":1}`+"\n")
	statedir.WriteFile(filepath.Join(d, watching.LastBatchFile), "[]\n")
	useFakeProcs(t, map[int]fakeProc{
		os.Getpid(): {ppid: 9600002, command: "/tmp/walkie.test", start: lstart(boardAt)},
		9600002:     {ppid: 9600003, command: "claude", start: lstart(boardAt)},
		9600003:     {ppid: 1, command: "-zsh", start: lstart(boardAt)},
	})
	useClaudeList(t)
	claimClock(t, nil)
	if entry != "" {
		claudeEntry(t, 9600002, entry, boardAt)
	}
	return c, dir
}

// runWatchTarget runs walkie watch-target for an id, with its output and errors apart.
func runWatchTarget(dir, id string) (int, string, string) {
	var out, errOut strings.Builder
	c := &clienv.Env{Dir: dir, Out: &out, Err: &errOut}
	code := watching.WatchTarget(c, []string{"--harness-id", id})
	return code, out.String(), errOut.String()
}

// Every Claude hook and walkie watch-target asks Claude's own list before its first write or
// print. From a Claude Code process in another conversation each one exits 0, prints nothing
// and leaves session 1's files as they were. With the process's own id in the list, or no
// entry, each one does what it did before.
func TestClaudeHookDoorsAskClaudesList(t *testing.T) {
	hook := func(run func(*testing.T, string, string) (int, string), payload string) func(*testing.T, string) (int, string) {
		return func(t *testing.T, dir string) (int, string) { return run(t, dir, payload) }
	}
	doors := []struct {
		name string
		// claim is the id the door claims, so the entry that names it is "its own".
		claim string
		// setup changes the rig for one door before it runs.
		setup func(t *testing.T, c *cli)
		run   func(t *testing.T, dir string) (int, string)
		// acted says what the door does when it is not refused.
		acted func(t *testing.T, c *cli, out string) bool
	}{
		{"Stop hook", "claude-1", nil, hook(runWatchGuard, `{"session_id":"claude-1","hook_event_name":"Stop"}`),
			func(_ *testing.T, _ *cli, out string) bool { return strings.Contains(out, "has no watcher running") }},
		{"PreToolUse reminder", "claude-1", nil, hook(runWatchGuard, `{"session_id":"claude-1","hook_event_name":"PreToolUse","tool_name":"Bash"}`),
			func(_ *testing.T, _ *cli, out string) bool {
				return strings.Contains(out, "has no watcher. Run walkie up again")
			}},
		{"SessionStart after a resume", "claude-1", nil, hook(runResumeHint, `{"session_id":"claude-1","source":"resume"}`),
			func(_ *testing.T, _ *cli, out string) bool { return strings.Contains(out, "SessionStart") }},
		// A clear moves the session whose recorded process runs the hook. The walk to it stops at
		// the nearest harness, so only a recorded process below the Claude Code reaches the
		// check: here the shell 9600004 between walkie and that Claude.
		{"SessionStart after a clear", "claude-new", func(t *testing.T, c *cli) {
			statedir.WriteFile(filepath.Join(c.SessionDir(1), "harness-pid"), `{"pid":9600004,"start":`+strconv.FormatInt(boardAt.Unix(), 10)+"}\n")
			useFakeProcs(t, map[int]fakeProc{
				os.Getpid(): {ppid: 9600004, command: "/tmp/walkie.test", start: lstart(boardAt)},
				9600004:     {ppid: 9600002, command: "/bin/zsh -c walkie", start: lstart(boardAt)},
				9600002:     {ppid: 9600003, command: "claude", start: lstart(boardAt)},
				9600003:     {ppid: 1, command: "-zsh", start: lstart(boardAt)},
			})
		}, hook(runResumeHint, `{"session_id":"claude-new","source":"clear"}`),
			func(_ *testing.T, c *cli, _ string) bool {
				return strings.TrimSpace(statedir.SessionFile(c.SessionDir(1), "harness-id")) == "claude-new"
			}},
		{"walkie watch-target", "claude-1", nil, func(t *testing.T, dir string) (int, string) {
			code, out, errOut := runWatchTarget(dir, "claude-1")
			return code, out + errOut
		}, func(_ *testing.T, _ *cli, out string) bool { return out == "1\n" }},
	}
	for _, door := range doors {
		for _, entry := range []string{"other-conv", door.claim, ""} {
			t.Run(door.name+"/entry "+entry, func(t *testing.T) {
				c, dir := claudeGuardRig(t, entry)
				if door.setup != nil {
					door.setup(t, c)
				}
				before := sessionFiles(t, c.SessionDir(1))
				code, out := door.run(t, dir)
				if code != 0 {
					t.Fatalf("exit %d (%q)", code, out)
				}
				if entry != "other-conv" {
					if !door.acted(t, c, out) {
						t.Fatalf("the door did not act as before: printed %q", out)
					}
					return
				}
				if out != "" {
					t.Fatalf("printed %q for a process in another conversation", out)
				}
				if after := sessionFiles(t, c.SessionDir(1)); !maps.Equal(before, after) {
					t.Fatalf("session 1 changed:\nbefore %v\nafter  %v", before, after)
				}
			})
		}
	}
}

// BUG-0098: the agent of session 2 pipes a Stop hook with session 1's id while session 1's
// recorded process is gone. Session 1's record, owner and pane stay byte for byte.
func TestAStopHookWithAnotherSessionsIDLeavesItsRecord(t *testing.T) {
	c, dir := claudeGuardRig(t, "claude-2")
	one := c.SessionDir(1)
	const dead = `{"pid":9100001,"start":1}`
	statedir.WriteFile(filepath.Join(one, "harness-pid"), dead+"\n")
	statedir.WriteFile(filepath.Join(one, "owner"), dead+"\n")
	statedir.WriteFile(filepath.Join(one, "pane"), `{"backend":"rex","pane":"block:one"}`+"\n")
	two := c.SessionDir(2)
	os.MkdirAll(two, 0700)
	statedir.WriteFile(filepath.Join(two, "harness"), "Claude Code\n")
	statedir.WriteFile(filepath.Join(two, "harness-id"), "claude-2\n")
	statedir.WriteFile(filepath.Join(two, "harness-pid"), `{"pid":9600002,"start":`+strconv.FormatInt(boardAt.Unix(), 10)+"}\n")
	before := sessionFiles(t, one)
	if code, out := runWatchGuard(t, dir, `{"session_id":"claude-1","hook_event_name":"Stop"}`); code != 0 || out != "" {
		t.Fatalf("exit %d, printed %q", code, out)
	}
	if after := sessionFiles(t, one); !maps.Equal(before, after) {
		t.Fatalf("session 1 changed:\nbefore %v\nafter  %v", before, after)
	}
}

// omp asks watch-target after every turn. An omp session is never checked against Claude's
// list, even with a Claude Code in another conversation somewhere above the caller.
func TestWatchTargetNeverAsksClaudesListForOMP(t *testing.T) {
	c, dir := claudeGuardRig(t, "other-conv")
	d := c.SessionDir(1)
	statedir.WriteFile(filepath.Join(d, "harness"), "OMP\n")
	sleeps := claimClock(t, nil)
	if code, out, errOut := runWatchTarget(dir, "claude-1"); code != 0 || out != "1\n" || errOut != "" || *sleeps != 0 {
		t.Fatalf("exit %d, out %q, err %q, %d waits; want session 1 and no wait", code, out, errOut, *sleeps)
	}
}
