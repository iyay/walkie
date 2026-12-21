package lifecycle

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"walkie/internal/clienv"
	"walkie/internal/phonestart"
	"walkie/internal/platform"
	"walkie/internal/statedir"
	"walkie/internal/wire"
)

// WatchedSessionFor is the session whose harness id matches and whose watcher still runs.
// Anything else is no session: a question goes through rather than being refused by a guess.
func WatchedSessionFor(c *clienv.Env, harnessID string) int {
	for n := 1; n <= statedir.MaxSession; n++ {
		d := c.SessionDir(n)
		if strings.TrimSpace(statedir.SessionFile(d, "harness-id")) != harnessID {
			continue
		}
		if _, err := os.Stat(filepath.Join(d, "stop")); err == nil {
			continue
		}
		// A paused waiter still sits in watch.pid, but it hands nothing over, so the user may
		// be at the terminal.
		if clienv.PauseHeld(c, n) {
			continue
		}
		pid := statedir.ReadPID(filepath.Join(d, "watch.pid"))
		if pid <= 0 {
			continue
		}
		// A pid is reused after its watcher ends, so only a process that still names this
		// session's watcher counts. The rule is the one stop uses.
		if clienv.IsWatcherCommand(platform.ProcessCommand(pid), n) {
			return n
		}
	}
	return 0
}

// AskGuard is the harness hook that keeps a question from waiting unseen. While this session's
// WhatsApp watcher runs, the user is not at the terminal, so the question is refused with the
// command that asks it on WhatsApp instead. An agent walkie opened that has not joined its
// group yet is refused too, and told to join first. Any doubt lets the question through: a
// broken guard must never stop the user from being asked.
func AskGuard(c *clienv.Env, in io.Reader) int {
	data, err := wire.ReadHookInput(in)
	if err != nil {
		return 0
	}
	var hook struct {
		SessionID string `json:"session_id"`
	}
	if json.Unmarshal(data, &hook) != nil || hook.SessionID == "" {
		return 0
	}
	reason := askRefusal(c, hook.SessionID)
	if reason == "" {
		return 0
	}
	out, err := json.Marshal(map[string]any{
		"hookSpecificOutput": map[string]string{
			"hookEventName":            "PreToolUse",
			"permissionDecision":       "deny",
			"permissionDecisionReason": reason,
		},
	})
	if err != nil {
		return 0
	}
	fmt.Fprintf(c.Out, "%s\n", out)
	return 0
}

// askRefusal is why a question of this conversation is refused, or "" to let it through.
func askRefusal(c *clienv.Env, harnessID string) string {
	if n := WatchedSessionFor(c, harnessID); n != 0 {
		return fmt.Sprintf("WhatsApp is on for this session (#%d), so the user is not at the terminal. Ask on WhatsApp instead: walkie send %d --ask \"<question>\", then wait for the reply.", n, n)
	}
	// A conversation that holds a session did join. When that session is paused, the user may be
	// at its terminal.
	if phonestart.NotJoined(c) && clienv.BoundSession(c, harnessID) == 0 {
		return phonestart.NotJoinedReason
	}
	return ""
}
