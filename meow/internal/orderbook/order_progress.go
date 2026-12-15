package orderbook

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"walkie/internal/clienv"
	"walkie/internal/delivery"
)

func OrdersPath(dir string, n int) string {
	return filepath.Join(dir, "sessions", strconv.Itoa(n), "open-orders")
}

func ReadOrders(dir string, n int) []OpenOrder {
	return ReadOrdersFile(OrdersPath(dir, n))
}

// WriteOrders replaces the file through a temp file, the way ack rewrites the queue, so a
// crash never leaves half a file.
func WriteOrders(dir string, n int, orders []OpenOrder) error {
	var b []byte
	for _, o := range orders {
		line, _ := json.Marshal(o)
		b = append(append(b, line...), '\n')
	}
	tmp := OrdersPath(dir, n) + ".tmp"
	if err := os.WriteFile(tmp, b, 0600); err != nil {
		return err
	}
	return os.Rename(tmp, OrdersPath(dir, n))
}

// Open reads a session's open orders, oldest first. A missing or broken file reads as
// none: a lost 💭 is better than a stuck daemon.
func (b *OrderBook) Open(dir string, n int) []OpenOrder {
	b.Mu.Lock()
	defer b.Mu.Unlock()
	return ReadOrders(dir, n)
}

// Closable splits session n's open entries for a closing send. read holds the ones whose
// delivery record is confirmed: the agent surely read them, so the answer may close and quote
// them. left holds the ids of the rest. An entry the agent may not have read stays open, so a
// missing, unreadable, uncertain, inflight, refused or parked record all land in left.
func (b *OrderBook) Closable(dir string, n int) (read []OpenOrder, left []string) {
	store := delivery.NewStore(dir)
	for _, o := range b.Open(dir, n) {
		if rec, err := store.Load(n, o.ID); err == nil && rec.State == delivery.AdmissionConfirmed {
			read = append(read, o)
		} else {
			left = append(left, o.ID)
		}
	}
	return read, left
}

// MarkQueuedAnswer sets queued_answer on the given orders of session n: their answer waits in
// the outbox. The Stop hook then counts them as answered. Mark is left alone, so the 💭 stays
// where the user sees it until the answer really goes out.
func (b *OrderBook) MarkQueuedAnswer(dir string, n int, ids []string, msgID string) error {
	want := map[string]bool{}
	for _, id := range ids {
		want[id] = true
	}
	b.Mu.Lock()
	defer b.Mu.Unlock()
	orders := ReadOrders(dir, n)
	for i := range orders {
		if want[orders[i].ID] {
			orders[i].QueuedAnswer = msgID
		}
	}
	return WriteOrders(dir, n, orders)
}

// HasOpenStatus says session n has an open "?" in chat.
func (b *OrderBook) HasOpenStatus(dir string, n int, chat string) bool {
	if n == 0 {
		return false
	}
	b.Mu.Lock()
	defer b.Mu.Unlock()
	for _, o := range ReadOrders(dir, n) {
		if o.IsStatus() && o.Chat == chat {
			return true
		}
	}
	return false
}

// ClearQueuedAnswer takes the queued_answer mark of message msgID off session n's orders. The
// answer will never go out, so the orders count as open again, and the Stop hook forgets it
// asked about them, so it asks the agent for the answer again.
func (b *OrderBook) ClearQueuedAnswer(dir string, n int, msgID string) error {
	b.Mu.Lock()
	defer b.Mu.Unlock()
	orders := ReadOrders(dir, n)
	var reopened []string
	for i := range orders {
		if orders[i].QueuedAnswer == msgID {
			orders[i].QueuedAnswer = ""
			reopened = append(reopened, orders[i].ID)
		}
	}
	// The Stop hook forgets the ids first: once the orders are written it may see them open,
	// and an id still in stop-asked then would never be asked about.
	if err := clienv.ForgetAsked(&clienv.Env{Dir: dir}, n, reopened); err != nil {
		// The orders still open again; only the reminder may not come, so this is logged here
		// and not passed up as a failure to open them.
		fmt.Fprintln(os.Stderr, "walkie: outbox: the orders open again, but the Stop hook may not ask for them:", err)
	}
	return WriteOrders(dir, n, orders)
}

// ownEchoWindow is how long a sent reaction's id is kept. Its echo comes back within seconds, so
// this only has to outlast a slow connection.
const ownEchoWindow = 10 * time.Minute

func (b *OrderBook) NoteOwnReaction(id string, now time.Time) {
	b.Mu.Lock()
	defer b.Mu.Unlock()
	if b.Own == nil {
		b.Own = map[string]time.Time{}
	}
	for k, at := range b.Own {
		if now.Sub(at) > ownEchoWindow {
			delete(b.Own, k)
		}
	}
	b.Own[id] = now
}

// OwnReactionEcho says whether a reaction with this message id is one walkie sent.
func (b *OrderBook) OwnReactionEcho(id string) bool {
	b.Mu.Lock()
	defer b.Mu.Unlock()
	_, ok := b.Own[id]
	return ok
}
