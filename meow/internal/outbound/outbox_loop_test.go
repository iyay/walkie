package outbound

import (
	"os"
	"path/filepath"
	"testing"

	"walkie/internal/delivery"
	"walkie/internal/orderbook"
	"walkie/internal/wire"
)

const asideGroup = "123-456@g.us"

// asideState is a state folder where session 3 owns asideGroup and has two orders whose answer
// Q1 waits in the outbox, with a file F1 that belongs to that answer.
func asideState(t *testing.T) (string, *delivery.Outbox, delivery.SessionState) {
	t.Helper()
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "sessions", "3"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := orderbook.WriteOrders(dir, 3, []orderbook.OpenOrder{{ID: "O1", QueuedAnswer: "Q1"}, {ID: "O2", QueuedAnswer: "Q1"}}); err != nil {
		t.Fatal(err)
	}
	out := delivery.NewOutbox(dir)
	for _, it := range []delivery.OutboxItem{
		{ID: "Q1", Req: wire.Request{To: asideGroup, Text: "answer"}, Closes: []string{"O1", "O2"}},
		{ID: "F1", After: "Q1", Req: wire.Request{To: asideGroup, Text: "file"}},
	} {
		if _, err := out.Add(it); err != nil {
			t.Fatal(err)
		}
	}
	st := delivery.SessionState{Live: []int{3}, Group: map[string]int{asideGroup: 3}}
	return dir, out, st
}

func reopened(t *testing.T, dir string) bool {
	t.Helper()
	for _, o := range orderbook.ReadOrders(dir, 3) {
		if o.QueuedAnswer != "" {
			return false
		}
	}
	return true
}

// SetAside moves the send and the file that follows it out of the queue and opens its orders.
func TestSetAsideTakesTheFileAlongAndOpensTheOrders(t *testing.T) {
	dir, out, st := asideState(t)
	var orders orderbook.OrderBook
	items, _ := out.Items(asideGroup)
	if push := SetAside(dir, &orders, out, items[0], st, "refused"); push == nil {
		t.Fatal("no push func")
	}
	if left, _ := out.Items(asideGroup); len(left) != 0 {
		t.Fatalf("outbox still holds %+v", left)
	}
	if !reopened(t, dir) {
		t.Fatalf("orders %+v, want them open again", orderbook.ReadOrders(dir, 3))
	}
}

// SetAsideGroup sets every waiting send of the group aside and opens the orders they close.
func TestSetAsideGroupClearsTheGroup(t *testing.T) {
	dir, out, _ := asideState(t)
	var orders orderbook.OrderBook
	SetAsideGroup(dir, &orders, out, 3, asideGroup, "cleared")
	if left, _ := out.Items(asideGroup); len(left) != 0 {
		t.Fatalf("outbox still holds %+v", left)
	}
	if !reopened(t, dir) {
		t.Fatalf("orders %+v, want them open again", orderbook.ReadOrders(dir, 3))
	}
}
