package clienv

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"walkie/internal/delivery"
	"walkie/internal/platform"
	"walkie/internal/statedir"
)

// IsWatcherCommand says whether a command line is the watcher of session n: the walkie
// binary, then "watch", then the number. Anything after the number, such as --detach or
// --detach-child, is fine. The old script does not count. The number is compared as a whole
// word, so session 10's watcher is never taken for session 1's.
func IsWatcherCommand(command string, n int) bool {
	fields := strings.Fields(command)
	want := strconv.Itoa(n)
	for i := range fields {
		if filepath.Base(fields[i]) == "walkie" && i+2 < len(fields) && fields[i+1] == "watch" && fields[i+2] == want {
			return true
		}
	}
	return false
}

// ResumeLockWait is how long resume waits for a watcher that is still letting go of its
// session, as after a stop followed at once by a resume.
var ResumeLockWait = 2 * time.Second

// TouchSeen marks a session as just seen, so a session in the middle of its work stays live.
func TouchSeen(d string) {
	if st, err := os.Stat(d); err == nil && st.IsDir() {
		statedir.WriteFile(filepath.Join(d, "seen"), strconv.FormatInt(time.Now().Unix(), 10)+"\n")
	}
}

// GroupNameFor is the session's number and its word, like "#9 saiph". The word alone does
// not show the number the user types, and the number comes first the way the user types it. A
// session made before names has no name file, so it keeps Session <n>, the name its group
// already has.
func GroupNameFor(c *Env, n int, label string) string {
	if name := strings.TrimSpace(statedir.SessionFile(c.SessionDir(n), "name")); name != "" {
		return "#" + strconv.Itoa(n) + " " + name
	}
	return "Session " + strconv.Itoa(n)
}

// Live says whether a session is live: it has no stop flag and was seen within six hours.
func Live(c *Env, n int) bool {
	d := c.SessionDir(n)
	if st, err := os.Stat(d); err != nil || !st.IsDir() {
		return false
	}
	if _, err := os.Stat(filepath.Join(d, "stop")); err == nil {
		return false
	}
	return time.Since(delivery.LastSeen(d)) < delivery.LiveFor
}

// Paused says a session was stopped on purpose. Its group and state stay until a resume, a
// close or a prune; its number only while its group is still there.
func Paused(c *Env, n int) bool {
	_, err := os.Stat(filepath.Join(c.SessionDir(n), "stop"))
	return err == nil
}

// DropWakeMarkers removes one session's queued wake markers. The session they belong to is
// new or gone, so nothing may hand them over later.
func DropWakeMarkers(c *Env, n int) {
	matches, err := filepath.Glob(filepath.Join(c.Dir, "codex-wake-"+strconv.Itoa(n)+".queued-*"))
	if err != nil {
		return
	}
	for _, path := range matches {
		os.Remove(path)
	}
}

// StopSessionAt is stopSession for a folder the caller already claimed.
func StopSessionAt(c *Env, d string, n int) string {
	if st, err := os.Stat(d); err != nil || !st.IsDir() {
		return ""
	}
	// The watcher checks the stop flag every poll, so one that is not running stops next time.
	statedir.WriteFile(filepath.Join(d, "stop"), "")
	pidFile := filepath.Join(d, "watch.pid")
	pid := statedir.ReadPID(pidFile)
	// Only the walkie watch command counts as this session's watcher.
	if platform.PIDKillerFor().Stop(pidFile, func(command string) bool { return IsWatcherCommand(command, n) }) {
		return fmt.Sprintf("session #%d: watcher %d stopped", n, pid)
	}
	os.Remove(pidFile)
	return fmt.Sprintf("session #%d: no watcher running", n)
}

// WatchLockFrees says whether the session's watch lock is free, waiting up to
// ResumeLockWait for a watcher that is still ending. It never keeps the lock: the
// watcher takes it itself.
func WatchLockFrees(c *Env, n int) bool {
	// Only a watcher makes the lock file, so a missing one means nobody holds it.
	f, err := os.Open(filepath.Join(c.SessionDir(n), "watch.lock"))
	if os.IsNotExist(err) {
		return true
	}
	if err != nil {
		return false
	}
	defer f.Close()
	deadline := time.Now().Add(ResumeLockWait)
	for {
		// A shared probe works on a read-only file everywhere and still clashes with the
		// watcher's exclusive lock.
		err := syscall.Flock(int(f.Fd()), syscall.LOCK_SH|syscall.LOCK_NB)
		if err == nil {
			syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
			return true
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) || !time.Now().Before(deadline) {
			return false
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// StartVerb is the command a start's question tells the agent to run again.
func StartVerb(c *Env) string {
	if c.ViaUp {
		return "up"
	}
	return "start"
}

// SessionGroup is the group a session sends to, empty when it has none.
func SessionGroup(c *Env, n int) string {
	return strings.TrimSpace(statedir.SessionFile(c.SessionDir(n), "group"))
}
