package watching

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"syscall"
	"time"

	"walkie/internal/clienv"
	"walkie/internal/delivery"
	"walkie/internal/platform"
	"walkie/internal/statedir"
)

// WatchIdleAfter is how long a session may see no message before its watcher gives up. The
// clock runs from the last item or the watcher's start (IdleSince), not from one wait. It is
// a variable so a test does not have to wait six hours.
var WatchIdleAfter = delivery.LiveFor

// WatchWarnBefore is how long before the idle stop the user gets one warning, so a watcher
// they still need does not end without notice.
var WatchWarnBefore = 15 * time.Minute

// IdleSince is when this session's idle window began: the last item that reached it, or the
// start of its watcher when none came since. It lives in the session folder, so a retry, a
// new wait or a new watcher process cannot start the window over. A value that cannot be
// trusted starts the window now.
func IdleSince(c *clienv.Env, n int) time.Time {
	if since, ok := clienv.ReadStamp(c, n, "idle-since"); ok {
		return since
	}
	TouchIdleSince(c, n)
	return clienv.RetryNow()
}

type IdleWarnedKey struct{}

// MarkIdle leaves the idle mark: the sign that the last watcher ended on the idle stop and not
// because it died. Only a watcher start or walkie resume takes it away.
func MarkIdle(c *clienv.Env, n int) {
	statedir.WriteFile(filepath.Join(c.SessionDir(n), "idle"), "")
}

// ReopenIdle wakes the idle state for walkie resume: the idle mark goes and a new window
// starts now. The function it returns puts both back as they were, for a resume that fails
// to start the watcher and so leaves the session as it found it.
func ReopenIdle(c *clienv.Env, n int) func() {
	d := c.SessionDir(n)
	mark := filepath.Join(d, "idle")
	since := filepath.Join(d, "idle-since")
	hadMark := statedir.FileExists(mark)
	oldSince, sinceErr := os.ReadFile(since)
	os.Remove(mark)
	TouchIdleSince(c, n)
	return func() {
		if hadMark {
			statedir.WriteFile(mark, "")
		}
		if sinceErr != nil {
			os.Remove(since)
			return
		}
		statedir.WriteFile(since, string(oldSince))
	}
}

// startIdleClock runs when a watcher takes the session. It clears the idle mark and keeps a window that is still open,
// so a watcher that was started again does not buy a fresh six hours. It begins a new window
// when there is none to keep: the file cannot be trusted, the window already ran out while
// nobody watched, or the last watcher ended on it.
func startIdleClock(c *clienv.Env, n int) {
	since, ok := clienv.ReadStamp(c, n, "idle-since")
	mark := filepath.Join(c.SessionDir(n), "idle")
	if !ok || statedir.FileExists(mark) || clienv.RetryNow().Sub(since) >= WatchIdleAfter {
		TouchIdleSince(c, n)
	}
	os.Remove(mark)
}

// TouchIdleSince starts the idle window at this moment.
func TouchIdleSince(c *clienv.Env, n int) {
	TouchStamp(c, n, "idle-since")
}

// TouchStamp saves this moment in a session file. The fraction keeps a window shorter than a
// second honest; the file still reads as a plain Unix time.
func TouchStamp(c *clienv.Env, n int, name string) {
	clienv.WriteStamp(c, n, name, clienv.RetryNow())
}

// HoldWatch makes this process the session's watcher: watch.pid lets stop end it, the lease
// lets ls and the ask guard know the session is really watched. The returned function lets
// both go. A caller that runs one batch after another holds this once for all of them.
func HoldWatch(c *clienv.Env, n int) (func(), error) {
	// The session records its waiting watcher here, so stop can end it, ls can show it, and
	// the ask guard knows the user is away. The file is written only when no live watcher
	// owns it, and removed only while it still names us.
	// One watcher per session, taken atomically: two watchers started together would both pass
	// any check of the pid file, so the lock is what decides who owns the session.
	lock, err := os.OpenFile(filepath.Join(c.SessionDir(n), "watch.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, fmt.Errorf("cannot open the watch lock: %v", err)
	}
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		lock.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EAGAIN) {
			return nil, fmt.Errorf("session #%d %w", n, ErrAlreadyWatched)
		}
		return nil, fmt.Errorf("cannot take the watch lock: %v", err)
	}
	unlock := func() {
		syscall.Flock(int(lock.Fd()), syscall.LOCK_UN)
		lock.Close()
	}
	pidFile := filepath.Join(c.SessionDir(n), "watch.pid")
	dropPID := func() {}
	// A pid is reused after its watcher ends, so an alive pid is no owner unless its command
	// line is still this session's watcher.
	owner := statedir.ReadPID(pidFile)
	owned := owner != 0 && statedir.ProcessAlive(owner) && clienv.IsWatcherCommand(platform.ProcessCommand(owner), n)
	if !owned {
		if err := statedir.WriteFile(pidFile, strconv.Itoa(os.Getpid())+"\n"); err != nil {
			unlock()
			return nil, fmt.Errorf("cannot record the watcher: %v", err)
		}
		dropPID = func() {
			if statedir.ReadPID(pidFile) == os.Getpid() {
				os.Remove(pidFile)
			}
		}
	}
	// The lease is what says this session is really watched: it carries this process's
	// identity and a heartbeat, so a crashed or replaced watcher stops counting within the
	// expiry.
	if err := WriteLease(c, n); err != nil {
		dropPID()
		unlock()
		return nil, fmt.Errorf("cannot record the watch: %v", err)
	}
	startIdleClock(c, n)
	stopBeat := make(chan struct{})
	beatDone := make(chan struct{})
	go func() {
		defer close(beatDone)
		heartbeatLease(c, n, stopBeat)
	}()
	return func() {
		// Stop the heartbeat and wait for it before clearing the lease, so a tick that is
		// already writing cannot put the lease back after it is gone.
		close(stopBeat)
		<-beatDone
		ClearLease(c, n)
		dropPID()
		unlock()
	}, nil
}
