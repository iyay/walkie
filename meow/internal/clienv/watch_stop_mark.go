package clienv

import (
	"fmt"
	"os"
	"path/filepath"
	"time"

	"walkie/internal/platform"
	"walkie/internal/statedir"
)

// MoveMarkName is the file in a session folder that tells a watcher why walkie stopped it. It
// holds the watcher's pid on the first line and the line to print on the second.
const MoveMarkName = "watch.why"

// WriteMoveMark leaves the reason line for the watcher with this pid.
func WriteMoveMark(d string, pid int, line string) error {
	return statedir.WriteFile(filepath.Join(d, MoveMarkName), fmt.Sprintf("%d\n%s\n", pid, line))
}

// StopWatcherWithReason stops the watcher of session n so the session can move, and tells it
// why first. It says whether the watcher is gone, so a caller never moves a session that
// still has its old watcher. The mark is removed once the stop is over, read or not, so a
// later watcher never prints a reason that was not meant for it.
func StopWatcherWithReason(c *Env, n int, line string) bool {
	d := c.SessionDir(n)
	pidFile := filepath.Join(d, "watch.pid")
	killer := platform.PIDKillerFor()
	matches := func(command string) bool { return IsWatcherCommand(command, n) }
	// Only a live watcher gets a mark. With none there is no one to read it.
	if pid := statedir.ReadPID(pidFile); pid != 0 && matches(killer.Command(pid)) {
		// A failed write only means the watcher prints the old WATCHER ERROR line instead.
		WriteMoveMark(d, pid, line)
		defer removeMoveMarkOnceGone(d, pid)
	}
	killer.Stop(pidFile, matches)
	// The watcher reads the mark as it ends, so the mark must stay until it has let go.
	return WatchLockFrees(c, n)
}

// removeMoveMarkOnceGone deletes the mark once the watcher with this pid has ended, or once
// ResumeLockWait has passed. A watcher in the foreground lets go of its lock a moment
// before it reads the mark, so a free lock alone is too soon.
func removeMoveMarkOnceGone(d string, pid int) {
	deadline := time.Now().Add(ResumeLockWait)
	for statedir.ProcessAlive(pid) && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}
	os.Remove(filepath.Join(d, MoveMarkName))
}
