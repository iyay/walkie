package queue

import (
	"os"
	"path/filepath"
	"strconv"
	"time"

	"walkie/internal/clienv"
	"walkie/internal/statedir"
)

// LiveWatcher says whether a watcher runs for session n now: its lease beats or it holds the
// watch lock. A watcher that lost the daemon ends with no pause mark, so a missing mark alone
// never means watched.
func LiveWatcher(c *clienv.Env, n int) bool {
	return clienv.Watched(c, n) || !clienv.WatchLockFrees(c, n)
}

// StillPaused says whether session n still waits for a resume nobody else will give: no
// watcher runs and no paused watcher of its own waits.
func StillPaused(c *clienv.Env, n int) bool {
	return !clienv.PauseHeld(c, n) && !LiveWatcher(c, n)
}

func PauseMarked(c *clienv.Env, n int) bool {
	d := c.SessionDir(n)
	return statedir.FileExists(filepath.Join(d, "stop")) || statedir.FileExists(filepath.Join(d, "idle"))
}

// waiterReturn is what became of a paused watcher after a wake.
type waiterReturn int

const (
	waiterCame waiterReturn = iota
	WaiterGone
	WaiterLate
)

// WaiterBack waits, at most until deadline, for session n's waiter to let go of pause.lock,
// then reads its stamp to tell a come-back from an end. watch.lock alone cannot say: a
// watcher that hands an order over lets go of it again at once.
func WaiterBack(c *clienv.Env, n int, deadline time.Time) waiterReturn {
	for clienv.PauseHeld(c, n) {
		if !time.Now().Before(deadline) {
			return WaiterLate
		}
		time.Sleep(20 * time.Millisecond)
	}
	if statedir.FileExists(clienv.WaiterBackPath(c, n)) {
		return waiterCame
	}
	return WaiterGone
}

// PauseKey names the pause session folder d is in: its mark and the mark's time. Empty means
// the session is not paused.
func PauseKey(d string) string {
	for _, mark := range []string{"stop", "idle"} {
		if fi, err := os.Stat(filepath.Join(d, mark)); err == nil {
			return mark + " " + strconv.FormatInt(fi.ModTime().UnixNano(), 10)
		}
	}
	return ""
}
