package queue

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"walkie/internal/delivery"
)

// queueDir is a state folder with an empty session 3 folder, the way the daemon makes it.
func queueDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "sessions", "3"), 0o700); err != nil {
		t.Fatal(err)
	}
	return dir
}

func queuedIDs(t *testing.T, dir string) []string {
	t.Helper()
	items, err := delivery.ReadQueueFile(dir, 3)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, it := range items {
		ids = append(ids, it.ID+"="+it.Text)
	}
	return ids
}

func order(id, text string) delivery.Routed {
	return delivery.Routed{N: 3, Chat: "g", Kind: "ORDER", ID: id, Text: text}
}

// Append and AppendPeer add a line each and wake an open wait; a package already queued is
// not added twice.
func TestAppendAddsItemsAndWakesTheWait(t *testing.T) {
	dir := queueDir(t)
	q := NewQueues()
	wake := make(chan struct{})
	q.Wake[3] = wake
	if err := q.Append(dir, order("m-1", "first")); err != nil {
		t.Fatal(err)
	}
	select {
	case <-wake:
	default:
		t.Fatal("Append did not wake the open wait")
	}
	if _, ok := q.Wake[3]; ok {
		t.Fatal("Append left the wake mark of a closed wait")
	}
	peerWake := make(chan struct{})
	q.Wake[3] = peerWake
	if err := q.AppendPeer(dir, delivery.Routed{N: 3, Kind: "PEER", ID: "p-1", Text: "hi"}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-peerWake:
	default:
		t.Fatal("AppendPeer did not wake the open wait")
	}
	pkg := order("m-2", "b")
	pkg.Members = []delivery.Routed{order("m-1x", "a"), order("m-2", "b")}
	for range 2 {
		if err := q.Append(dir, pkg); err != nil {
			t.Fatal(err)
		}
	}
	got := queuedIDs(t, dir)
	want := []string{"m-1=first", "p-1=hi", "m-2=b"}
	if len(got) != len(want) {
		t.Fatalf("queue %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("queue %v, want %v", got, want)
		}
	}
}

// Take hands each item to one connection until it is acked or released; a steer comes first.
func TestTakeReleaseAckHandEachItemOnce(t *testing.T) {
	dir := queueDir(t)
	q := NewQueues()
	if items, wake := q.Take(dir, 3, 1); items != nil || wake == nil {
		t.Fatalf("empty queue: items %v, wake %v", items, wake)
	}
	for _, r := range []delivery.Routed{order("A", "a"), {N: 3, Chat: "g", Kind: "ORDER", ID: "S", Text: "s", Steer: true}} {
		if err := q.Append(dir, r); err != nil {
			t.Fatal(err)
		}
	}
	items, _ := q.Take(dir, 3, 1)
	if len(items) != 2 || items[0].ID != "S" {
		t.Fatalf("first take %+v, want the steer first", items)
	}
	if again, wake := q.Take(dir, 3, 2); again != nil || wake == nil {
		t.Fatalf("second connection got %+v", again)
	}
	q.Release(3, 2)
	if len(q.Handed[3]) != 2 {
		t.Fatalf("a stranger's release freed items: %v", q.Handed[3])
	}
	if err := q.Ack(dir, 3, 2); err != nil || len(queuedIDs(t, dir)) != 2 {
		t.Fatalf("a stranger's ack: err %v, queue %v", err, queuedIDs(t, dir))
	}
	q.Release(3, 1)
	if len(q.Handed[3]) != 0 {
		t.Fatalf("the holder's release kept %v", q.Handed[3])
	}
	if items, _ := q.Take(dir, 3, 2); len(items) != 2 {
		t.Fatalf("after release %+v", items)
	}
	if err := q.Ack(dir, 3, 2); err != nil {
		t.Fatal(err)
	}
	if ids := queuedIDs(t, dir); len(ids) != 0 || len(q.Handed[3]) != 0 {
		t.Fatalf("after ack: queue %v, handed %v", ids, q.Handed[3])
	}
}

// ClaimUnwatchedNotice tells once for each gap, and never for a paused session, an open wait or
// an item that is not queued.
func TestClaimUnwatchedNoticeOncePerGap(t *testing.T) {
	dir := queueDir(t)
	q := NewQueues()
	if err := q.Append(dir, order("A", "a")); err != nil {
		t.Fatal(err)
	}
	queuedAt := time.Now()
	if q.ClaimUnwatchedNotice(dir, 3, "B", queuedAt) {
		t.Fatal("told about an item that is not queued")
	}
	q.Waiting[3] = true
	if q.ClaimUnwatchedNotice(dir, 3, "A", queuedAt) {
		t.Fatal("told while a wait is open")
	}
	q.Waiting[3] = false
	if !q.ClaimUnwatchedNotice(dir, 3, "A", queuedAt) {
		t.Fatal("not told")
	}
	if q.ClaimUnwatchedNotice(dir, 3, "A", queuedAt) {
		t.Fatal("told twice for one gap")
	}
	if err := os.WriteFile(filepath.Join(dir, "sessions", "3", "stop"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	q.Told = map[int]time.Time{}
	if q.ClaimUnwatchedNotice(dir, 3, "A", queuedAt) {
		t.Fatal("told for a paused session")
	}
}
