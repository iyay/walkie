// Package queue keeps the queue of each session: who waits for items, who holds them, and
// the orders that change what waits, like steer and a new session.
package queue

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"sync"
	"time"

	"walkie/internal/delivery"
	"walkie/internal/harnessrt"
	"walkie/internal/statedir"
)

// KeepaliveEvery is how often an open wait gets a keepalive line, so either side notices a
// dead connection.
const KeepaliveEvery = 30 * time.Second

// Queues tracks who holds which queued items. It has its own lock, never the server's, so a
// session waiting for items never holds up a send or an incoming message.
type Queues struct {
	Mu      sync.Mutex
	Waiting map[int]bool              // session -> an open wait
	Handed  map[int]map[string]uint64 // session -> item id -> the connection holding it
	Wake    map[int]chan struct{}     // session -> closed when an item is queued
	NextID  uint64

	// LastWait is when a wait for the session last opened. It names a gap: the time between two
	// waits. Told is the LastWait the user was last told about, so a gap gets one notice.
	LastWait map[int]time.Time
	Told     map[int]time.Time
}

func NewQueues() *Queues {
	return &Queues{Waiting: map[int]bool{}, LastWait: map[int]time.Time{}, Told: map[int]time.Time{}, Handed: map[int]map[string]uint64{}, Wake: map[int]chan struct{}{}}
}

// QueueChange says what ChangeQueued found for an order the user edited or took back.
type QueueChange int

const (
	// NotQueued means the queue does not hold the order.
	NotQueued QueueChange = iota
	// QueuedAndTaken means the queue holds it but a watcher or the agent may already have it,
	// so the queue was left as it was.
	QueuedAndTaken
	// QueueChanged means the queued item got the new text, or left the queue.
	QueueChanged
)

// IsQueueCmd says whether a request is answered by serveQueue instead of handle.
func IsQueueCmd(cmd string) bool { return cmd == "wait" || cmd == "peek" }

// Append adds one routed item to its session's queue and wakes a waiting session. It
// returns the error when the item could not be written, so the caller can tell the sender.
func (q *Queues) Append(dir string, r delivery.Routed) error {
	q.Mu.Lock()
	defer q.Mu.Unlock()
	if err := delivery.HealQueue(dir, r.N); err != nil {
		return err
	}
	if len(r.Members) > 0 {
		data, err := os.ReadFile(delivery.QueuePath(dir, r.N))
		if err != nil && !os.IsNotExist(err) {
			return err
		}
		for _, line := range bytes.Split(data, []byte{'\n'}) {
			if len(bytes.TrimSpace(line)) == 0 {
				continue
			}
			// delivery.HealQueue above already moved every line that does not parse.
			var item delivery.Routed
			if json.Unmarshal(line, &item) == nil && item.ID == r.ID {
				return nil
			}
		}
		if delivery.NewStore(dir).Exists(r.N, r.ID) {
			return nil
		}
		line, err := json.Marshal(r)
		if err != nil {
			return err
		}
		if len(line) >= 4*1024*1024 {
			return fmt.Errorf("held package exceeds queue line limit")
		}
		data = append(data, append(line, '\n')...)
		if err := statedir.WriteFileSynced(delivery.QueuePath(dir, r.N), data); err != nil {
			return err
		}
		if ch, ok := q.Wake[r.N]; ok {
			close(ch)
			delete(q.Wake, r.N)
		}
		return nil
	}
	f, err := os.OpenFile(delivery.QueuePath(dir, r.N), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	line, _ := json.Marshal(r)
	_, err = f.Write(append(line, '\n'))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	if ch, ok := q.Wake[r.N]; ok {
		close(ch)
		delete(q.Wake, r.N)
	}
	return nil
}

// ChangeQueued applies the user's edit or delete to one order of session n that still waits in
// the queue. The order may be one message or a member of a held package. An order a watcher
// holds, or one with a delivery record, may be in the agent's hands already: the item stays as
// it is and the caller queues a new item instead. Only the user's own order in this chat
// matches, never a reaction, a relayed order or a status ask. A dropped order gets one log
// line, so it never leaves without a trace. Hold the daemon's request lock when you call it: it
// also rewrites the order record, and delivery.RecordOrder writes that file under the daemon's
// request lock too.
func (q *Queues) ChangeQueued(dir string, n int, chat, target string, drop bool, text string) (QueueChange, error) {
	q.Mu.Lock()
	defer q.Mu.Unlock()
	items, err := delivery.ReadQueueFile(dir, n)
	if err != nil {
		// A failed read must never turn into a rewrite of the file.
		return NotQueued, err
	}
	for i, item := range items {
		if item.Chat != "" && item.Chat != chat {
			continue
		}
		at, ok := delivery.FindOrder(item, target)
		if !ok {
			continue
		}
		if _, held := q.Handed[n][item.ID]; held || delivery.NewStore(dir).Exists(n, item.ID) {
			return QueuedAndTaken, nil
		}
		recordText := text
		if changed, left := changeOrder(item, at, drop, text); left {
			items[i] = changed
			if at < 0 {
				// A single order's record holds the same words as the queued item.
				recordText = changed.Text
			}
		} else {
			items = append(items[:i], items[i+1:]...)
		}
		var data []byte
		for _, it := range items {
			line, _ := json.Marshal(it)
			data = append(data, append(line, '\n')...)
		}
		if err := statedir.WriteFileSynced(delivery.QueuePath(dir, n), data); err != nil {
			return NotQueued, err
		}
		// The relay of this order reads its words from the order record, so the record follows
		// the queue. A record that cannot be saved is logged; the queue change stands.
		if err := delivery.ChangeOrderRecord(dir, n, target, drop, recordText, time.Now()); err != nil {
			fmt.Fprintln(os.Stderr, "walkie: order record:", err)
		}
		if drop {
			logTookBack(n, target)
		}
		return QueueChanged, nil
	}
	return NotQueued, nil
}

// Take hands this connection the session's items that no other connection holds. With none,
// it returns a channel that is closed when an item comes.
func (q *Queues) Take(dir string, n int, conn uint64) ([]delivery.Routed, <-chan struct{}) {
	q.Mu.Lock()
	defer q.Mu.Unlock()
	if q.Handed[n] == nil {
		q.Handed[n] = map[string]uint64{}
	}
	var out []delivery.Routed
	items, err := delivery.ReadQueueFile(dir, n)
	if harnessrt.CodexResetPending(filepath.Join(dir, "sessions", strconv.Itoa(n))) {
		items = nil
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "walkie: queue:", err)
	}
	for _, r := range items {
		if _, held := q.Handed[n][r.ID]; !held {
			q.Handed[n][r.ID] = conn
			out = append(out, r)
		}
	}
	// Quiet items are news that is not worth a turn of its own. They wait until an item that
	// does wake the session is free, and then go out with it.
	if !slices.ContainsFunc(out, func(r delivery.Routed) bool { return !r.Quiet }) {
		for _, r := range out {
			delete(q.Handed[n], r.ID)
		}
		out = nil
	}
	if len(out) > 0 {
		// A steer is meant to reach the agent before anything older. The file keeps its order;
		// only this batch is sorted, and the rest keep the order they came in.
		sort.SliceStable(out, func(i, j int) bool { return out[i].Steer && !out[j].Steer })
		return out, nil
	}
	ch, ok := q.Wake[n]
	if !ok {
		ch = make(chan struct{})
		q.Wake[n] = ch
	}
	return nil, ch
}

// Release gives back what a connection held, untouched, when it ends without an ack.
func (q *Queues) Release(n int, conn uint64) {
	q.Mu.Lock()
	defer q.Mu.Unlock()
	freed := false
	for id, c := range q.Handed[n] {
		if c == conn {
			delete(q.Handed[n], id)
			freed = true
		}
	}
	// A wait blocked on this session can take the freed items now, not at its next keepalive.
	if ch, ok := q.Wake[n]; ok && freed {
		close(ch)
		delete(q.Wake, n)
	}
}

// Ack drops a connection's items from the queue file, for good. A quiet item named in stay
// stays: no message that was handed over carried it. Only a quiet item can stay this way, so an
// item that wakes the session is never held back. The connection's release frees it.
func (q *Queues) Ack(dir string, n int, conn uint64, stay ...string) error {
	q.Mu.Lock()
	defer q.Mu.Unlock()
	items, err := delivery.ReadQueueFile(dir, n)
	if err != nil {
		// Never rewrite the queue from a read that failed: that would drop items nobody got.
		return err
	}
	var keep []byte
	acked := map[string]bool{}
	for _, r := range items {
		// Every line with an acked id goes, so a message WhatsApp delivered twice goes once.
		if q.Handed[n][r.ID] == conn && !(r.Quiet && slices.Contains(stay, r.ID)) {
			acked[r.ID] = true
			continue
		}
		line, _ := json.Marshal(r)
		keep = append(keep, append(line, '\n')...)
	}
	for id := range acked {
		delete(q.Handed[n], id)
	}
	tmp := delivery.QueuePath(dir, n) + ".tmp"
	if err := os.WriteFile(tmp, keep, 0600); err != nil {
		return err
	}
	return os.Rename(tmp, delivery.QueuePath(dir, n))
}
