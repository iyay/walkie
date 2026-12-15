package lifecycle

import (
	"fmt"
	"path/filepath"
	"strings"

	"walkie/internal/clienv"
	"walkie/internal/platform"
	"walkie/internal/statedir"
	"walkie/internal/watching"
)

// PauseSession is what walkie stop does to one session. A Claude Code, omp or pi watcher
// cannot be started again from outside its harness, so it lives on and pauses when it sees
// the mark; watch.pid stays, so close can still end it. Any other watcher is stopped.
func PauseSession(c *clienv.Env, n int) string {
	d := c.SessionDir(n)
	pid := statedir.ReadPID(filepath.Join(d, "watch.pid"))
	if c.SessionExists(n) && pid > 0 && watching.WaitsPaused(c, n) {
		// A detached watcher ends on the mark by itself, so only a foreground one pauses.
		if command := platform.PIDKillerFor().Command(pid); clienv.IsWatcherCommand(command, n) && !strings.Contains(command, "--detach") {
			statedir.WriteFile(filepath.Join(d, "stop"), "")
			return fmt.Sprintf("session #%d: watcher %d paused", n, pid)
		}
	}
	return StopSession(c, n)
}

// Stop pauses one session, or every session with "all". A Claude Code, omp or pi watcher
// waits through the pause; any other watcher ends. The groups stay.
func Stop(c *clienv.Env, args []string) int {
	targets, ok := Targets(c, args)
	if !ok {
		fmt.Fprint(c.Err, "usage: walkie stop <session number 1-99|all>\n")
		return 2
	}
	targets, code := ScopeTargets(c, "stop", args, targets)
	for _, n := range targets {
		if msg := PauseSession(c, n); msg != "" {
			fmt.Fprintln(c.Out, msg)
		} else {
			fmt.Fprintf(c.Out, "session #%d does not exist\n", n)
		}
	}
	return code
}
