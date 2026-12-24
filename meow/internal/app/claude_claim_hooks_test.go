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
