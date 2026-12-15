package queue

import (
	"encoding/json"
	"os"

	"walkie/internal/delivery"
)

// AppendPeer writes one peer item to its recipient's queue without marking it seen or waking a
// pause: peer traffic is not user activity. A wait that is open is not a pause, so it is woken
// like any other item and the item is handed over now. A quiet item is only news, so it leaves
// the wait asleep and goes out with the next item that wakes it.
func (q *Queues) AppendPeer(dir string, r delivery.Routed) error {
	q.Mu.Lock()
	defer q.Mu.Unlock()
	// A torn line left by a crash would swallow this item too, so the file is fixed first.
	if err := delivery.HealQueue(dir, r.N); err != nil {
		return err
	}
	f, err := os.OpenFile(delivery.QueuePath(dir, r.N), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	line, err := json.Marshal(r)
	if err != nil {
		f.Close()
		return err
	}
	_, err = f.Write(append(line, '\n'))
	f.Close()
	if err != nil {
		return err
	}
	if ch, ok := q.Wake[r.N]; ok && !r.Quiet {
		close(ch)
		delete(q.Wake, r.N)
	}
	return nil
}
