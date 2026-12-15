package queue

import (
	"fmt"
	"os"
	"path/filepath"
	"time"

	"walkie/internal/clienv"
)

// A typed resume waits for its watcher to come back. Vars, so a test can make them short.
var (
	DeliverMarkPoll  = 250 * time.Millisecond // how often a typed resume looks at the cheap marks
	DeliverWatchWait = 30 * time.Second       // how long the typed resume has to take the pause away
	DeliverSettle    = 5 * time.Second        // how long the pause must stay gone to count
)

// TypedResumeOutcome waits for the typed resume to bring a watcher back. A session that had a
// pause mark counts once the marks stay gone a while, since resume writes the stop mark back
// when its watcher fails to start; a watcher that hands an order over lets its lock go at once.
func TypedResumeOutcome(dir string, n int, wasMarked bool, seenBefore string) string {
	c := &clienv.Env{Dir: dir}
	d := c.SessionDir(n)
	for deadline := time.Now().Add(DeliverWatchWait); time.Now().Before(deadline); time.Sleep(DeliverMarkPoll) {
		if LiveWatcher(c, n) {
			return fmt.Sprintf("Session #%d is watched again.", n)
		}
		// A resume writes the seen stamp before it starts its watcher, and a watcher that hands
		// an order over frees the lock at once. So on a session with no mark, the stamp moving is
		// what proves the resume ran; a mark written back means its watcher failed to start, so
		// the marks must stay gone a while here too.
		if !wasMarked && !PauseMarked(c, n) && SeenStamp(d) != seenBefore {
			time.Sleep(DeliverSettle)
			if !PauseMarked(c, n) {
				return fmt.Sprintf("Session #%d is watched again.", n)
			}
		}
		if wasMarked && !PauseMarked(c, n) {
			time.Sleep(DeliverSettle)
			if !PauseMarked(c, n) {
				return fmt.Sprintf("Session #%d is watched again.", n)
			}
		}
	}
	return fmt.Sprintf("Typed resume into session #%d's pane, but it is not watched yet.", n)
}

// SeenStamp is the session's seen file as one comparable value: its content and its write time.
// A resume rewrites it within the same second, so the content alone would not change.
func SeenStamp(d string) string {
	path := filepath.Join(d, "seen")
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	st, err := os.Stat(path)
	if err != nil {
		return string(data)
	}
	return st.ModTime().Format(time.RFC3339Nano) + "|" + string(data)
}
