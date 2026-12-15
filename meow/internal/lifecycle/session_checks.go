package lifecycle

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"walkie/internal/clienv"
	"walkie/internal/statedir"
)

// Reserved says a paused session still holds its number: resume has a group to wake for it.
// A pruned session has no group, so nothing reserves it and start may take the number back.
// A live paused waiter reserves it too, also after an idle pause with no stop mark: a new
// session under its number would hand that session's orders to the old agent.
func Reserved(c *clienv.Env, n int) bool {
	return (clienv.Paused(c, n) || clienv.PauseHeld(c, n)) && strings.TrimSpace(statedir.SessionFile(c.SessionDir(n), "group")) != ""
}

// Watching says whether a watcher runs for session n. A paused waiter stays in watch.pid but
// watches nothing until a resume. ls and doctor both read it here.
func Watching(c *clienv.Env, n int) bool {
	pid := statedir.ReadPID(filepath.Join(c.SessionDir(n), "watch.pid"))
	return pid > 0 && statedir.ProcessAlive(pid) && !clienv.PauseHeld(c, n)
}

// Targets reads "all" or one session number, in number order.
func Targets(c *clienv.Env, args []string) ([]int, bool) {
	if len(args) != 1 {
		return nil, false
	}
	if args[0] == "all" {
		var out []int
		for n := 1; n <= statedir.MaxSession; n++ {
			if st, err := os.Stat(c.SessionDir(n)); err == nil && st.IsDir() {
				out = append(out, n)
			}
		}
		return out, true
	}
	n, ok := statedir.ParseSession(args[0])
	if !ok {
		return nil, false
	}
	return []int{n}, true
}

// StopSession marks session n stopped and ends its watcher, but only while the pid still
// names that watcher. It returns the line to show, empty when the session does not exist.
func StopSession(c *clienv.Env, n int) string {
	return clienv.StopSessionAt(c, c.SessionDir(n), n)
}

// SkippedOwn is the line for a session that "all" leaves out because this shell runs it.
func SkippedOwn(n int) string {
	return fmt.Sprintf("session #%d skipped: it is this shell's own session", n)
}
