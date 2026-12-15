package watching

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"walkie/internal/clienv"
	"walkie/internal/harnessrt"
	"walkie/internal/statedir"
)

// PausedHarness says whether a harness owns its watcher as a job of its own, so its watcher
// must wait through a pause instead of ending.
func PausedHarness(name string) bool {
	return name == "Claude Code" || name == "OMP" || name == "pi"
}

// WaitsPaused says whether session n's watcher stays and waits through a pause. Only when its
// owner can be checked: a waiter that cannot tell when its harness is gone could wait forever.
func WaitsPaused(c *clienv.Env, n int) bool {
	return PausedHarness(strings.TrimSpace(statedir.SessionFile(c.SessionDir(n), "harness"))) && harnessrt.OwnerLiveness(c, n) != harnessrt.OwnerUnknown
}

// A Claude Code, omp or pi watcher is a job its harness owns, so nothing outside the harness
// can start it again once it ends. On a pause it keeps running instead and holds pause.lock,
// so resume and the daemon can tell a live waiter from a session nobody waits for.

// PauseWait keeps a paused watcher alive until the pause ends. It takes pause.lock before it
// lets go of the watch lock and the lease, so there is never a moment when neither is held.
// release is the watcher's hold; it is swapped for a fresh one when the watcher comes back.
func PauseWait(c *clienv.Env, ctx context.Context, n int, idle bool, release *func()) PauseResult {
	d := c.SessionDir(n)
	home, ok := clienv.FolderIdentity(d)
	if !ok {
		return PauseSkipped
	}
	letGo, err := RetryLock(func() (func(), error) { return HoldPause(c, n) })
	if err != nil {
		return PauseSkipped
	}
	defer letGo()
	ours := func() bool {
		id, ok := clienv.FolderIdentity(d)
		return ok && id == home
	}
	pidFile := filepath.Join(d, "watch.pid")
	dropPID := func() {
		if ours() && statedir.ReadPID(pidFile) == os.Getpid() {
			os.Remove(pidFile)
		}
	}
	(*release)()
	*release = func() {}
	if !ours() {
		return PauseQuiet
	}
	// Letting go of the hold removed watch.pid. It names this process again, so close, exit
	// and prune can still end the waiter.
	statedir.WriteFile(pidFile, strconv.Itoa(os.Getpid())+"\n")
	if idle {
		PauseNotice(c, n)
	}
	tick := time.NewTicker(PausePoll)
	defer tick.Stop()
	// WaitsPaused just checked the owner, so the next look is one OwnerPoll away.
	ownerCheckedAt := time.Now()
	for {
		select {
		case <-ctx.Done():
			dropPID()
			return PauseQuiet
		case <-tick.C:
		}
		// A missing or new folder is never a resume: its files belong to another session.
		if !ours() {
			return PauseQuiet
		}
		// A check that cannot tell keeps waiting; only a harness proven gone ends the wait.
		marked := statedir.FileExists(filepath.Join(d, "stop")) || statedir.FileExists(filepath.Join(d, "idle"))
		// While a mark holds the pause the check runs every OwnerPoll. When the marks are gone
		// it runs now, since the watcher must not come back for a harness that is gone.
		if !marked || time.Since(ownerCheckedAt) >= OwnerPoll {
			ownerCheckedAt = time.Now()
			if harnessrt.OwnerLiveness(c, n) == harnessrt.OwnerGone {
				dropPID()
				return PauseQuiet
			}
		}
		if marked {
			if RearmDue(ctx) {
				dropPID()
				return PauseRearm
			}
			continue
		}
		// The new hold writes watch.pid itself and removes it when it ends, so it must not
		// find this process there already.
		dropPID()
		hold, err := RetryLock(func() (func(), error) { return HoldWatch(c, n) })
		if err != nil {
			return PauseQuiet
		}
		if !ours() {
			hold()
			return PauseQuiet
		}
		*release = hold
		// A resume is a new start, so the idle window starts over too.
		TouchIdleSince(c, n)
		TouchStamp(c, n, "waiter-back")
		return PauseBack
	}
}
