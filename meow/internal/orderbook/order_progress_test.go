package orderbook

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

// sessionWithOrders writes session n's open-orders file in a fresh state folder and returns
// the folder.
func sessionWithOrders(t *testing.T, n int, orders ...OpenOrder) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Dir(OrdersPath(dir, n)), 0700); err != nil {
		t.Fatal(err)
	}
	if err := WriteOrders(dir, n, orders); err != nil {
		t.Fatal(err)
	}
	return dir
}

// ClearQueuedAnswer opens again only the orders the given answer would have closed, and takes
// their ids off the Stop hook's stop-asked file.
func TestClearQueuedAnswerOpensOnlyItsOrders(t *testing.T) {
	dir := sessionWithOrders(t, 3,
		OpenOrder{ID: "O1", QueuedAnswer: "Q1"},
		OpenOrder{ID: "O2", QueuedAnswer: "Q2"},
		OpenOrder{ID: "O3"})
	asked := filepath.Join(dir, "sessions", "3", "stop-asked")
	if err := os.WriteFile(asked, []byte("O1\nO2\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var b OrderBook
	if err := b.ClearQueuedAnswer(dir, 3, "Q1"); err != nil {
		t.Fatal(err)
	}
	var marks []string
	for _, o := range ReadOrders(dir, 3) {
		marks = append(marks, o.ID+"="+o.QueuedAnswer)
	}
	if want := []string{"O1=", "O2=Q2", "O3="}; !reflect.DeepEqual(marks, want) {
		t.Fatalf("orders %v, want %v", marks, want)
	}
	if got, _ := os.ReadFile(asked); string(got) != "O2\n" {
		t.Fatalf("stop-asked %q, want only O2", got)
	}
}
