package queue

import (
	"fmt"
	"os"
	"time"

	"walkie/internal/clienv"
	"walkie/internal/delivery"
)

// ClaimUnwatchedNotice says whether the order id, queued at queuedAt, still waits with nobody
// reading session n, and notes that the user is told now. The queue is only read.
func (q *Queues) ClaimUnwatchedNotice(dir string, n int, id string, queuedAt time.Time) bool {
	c := &clienv.Env{Dir: dir}
	// A pause may have come after the order. Its own notice speaks for it.
	if PauseKey(c.SessionDir(n)) != "" || clienv.Watched(c, n) {
		return false
	}
	q.Mu.Lock()
	defer q.Mu.Unlock()
	// A wait that opened after the order may be a watcher that came back. One open now reads it.
	last := q.LastWait[n]
	if q.Waiting[n] || !last.Before(queuedAt) {
		return false
	}
	// One notice for each gap: the time of the last wait names the gap.
	if told, ok := q.Told[n]; ok && told.Equal(last) {
		return false
	}
	items, err := delivery.ReadQueueFile(dir, n)
	if err != nil {
		fmt.Fprintln(os.Stderr, "walkie: unwatched notice:", err)
		return false
	}
	for _, it := range items {
		if it.ID != id {
			continue
		}
		// A printing watcher saves a delivery record for what it shows, then lets go of its wait.
		// The agent holds the words by then, so no notice is due.
		if _, held := q.Handed[n][it.ID]; held || delivery.NewStore(dir).Exists(n, it.ID) {
			return false
		}
		q.Told[n] = last
		return true
	}
	return false
}
