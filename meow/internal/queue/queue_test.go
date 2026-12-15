package queue

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"walkie/internal/chatgroups"
	"walkie/internal/delivery"
	"walkie/internal/harnessrt"
	"walkie/internal/orderbook"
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

// ChangeQueued edits or drops an order that waits, leaves one a watcher holds, and says when
// the queue does not have it.
func TestChangeQueuedEditsDropsAndLeavesHandedItems(t *testing.T) {
	dir := queueDir(t)
	q := NewQueues()
	for _, it := range []delivery.Routed{order("m-1", "one"), order("m-2", "two")} {
		if err := q.Append(dir, it); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := q.ChangeQueued(dir, 3, "g", "m-1", false, "uno"); err != nil || got != QueueChanged {
		t.Fatalf("edit: %v %v", got, err)
	}
	if got, err := q.ChangeQueued(dir, 3, "g", "nope", true, ""); err != nil || got != NotQueued {
		t.Fatalf("unknown id: %v %v", got, err)
	}
	q.Handed[3] = map[string]uint64{"m-2": 1}
	if got, err := q.ChangeQueued(dir, 3, "g", "m-2", true, ""); err != nil || got != QueuedAndTaken {
		t.Fatalf("handed: %v %v", got, err)
	}
	delete(q.Handed, 3)
	if got, err := q.ChangeQueued(dir, 3, "g", "m-2", true, ""); err != nil || got != QueueChanged {
		t.Fatalf("drop: %v %v", got, err)
	}
	if got := queuedIDs(t, dir); len(got) != 1 || got[0] != "m-1=uno" {
		t.Fatalf("queue %v, want [m-1=uno]", got)
	}
}

// ChangePending edits or drops a message held by /hold for the same session, and leaves
// other holds alone.
func TestChangePendingEditsAndDropsHeldMessages(t *testing.T) {
	dir := queueDir(t)
	q := NewQueues()
	h := delivery.InboundHold{Active: true, Session: 3, Seen: map[string]bool{},
		Pending: []delivery.Routed{order("m-1", "one"), order("m-2", "two")}}
	if err := delivery.SaveHold(dir, "g", h); err != nil {
		t.Fatal(err)
	}
	if q.ChangePending(dir, 4, "g", "m-1", false, "x") {
		t.Fatal("a hold of another session changed")
	}
	if !q.ChangePending(dir, 3, "g", "m-1", false, "uno") || !q.ChangePending(dir, 3, "g", "m-2", true, "") {
		t.Fatal("a held message did not change")
	}
	if q.ChangePending(dir, 3, "g", "m-9", true, "") {
		t.Fatal("an id that is not held changed")
	}
	got, err := q.ReadHold(dir, "g")
	if err != nil || len(got.Pending) != 1 || got.Pending[0].Text != "uno" {
		t.Fatalf("hold %+v %v, want one pending uno", got.Pending, err)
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

// An ack keeps the quiet items it names, so news that no handed-over message carried waits for
// the next one. It keeps nothing else: an item that wakes the session is never held back.
func TestAckKeepsOnlyTheQuietItemsItNames(t *testing.T) {
	dir := queueDir(t)
	q := NewQueues()
	quiet := delivery.Routed{N: 3, Chat: "g", Kind: "PEER", ID: "Q", Text: "news", Quiet: true}
	for _, r := range []delivery.Routed{order("A", "a"), quiet} {
		if err := q.Append(dir, r); err != nil {
			t.Fatal(err)
		}
	}
	if items, _ := q.Take(dir, 3, 1); len(items) != 2 {
		t.Fatalf("take %+v", items)
	}
	if err := q.Ack(dir, 3, 1, "A", "Q"); err != nil {
		t.Fatal(err)
	}
	if ids := queuedIDs(t, dir); strings.Join(ids, ",") != "Q=news" {
		t.Fatalf("after ack: queue %v, want only the quiet item", ids)
	}
	// The kept item goes back with the connection, free for the next batch.
	q.Release(3, 1)
	if len(q.Handed[3]) != 0 {
		t.Fatalf("still handed %v", q.Handed[3])
	}
}

// Ack never rewrites a queue file it cannot read, and Take hands nothing while a Codex reset
// waits.
func TestAckKeepsAnUnreadableQueueAndTakeWaitsForACodexReset(t *testing.T) {
	dir := queueDir(t)
	q := NewQueues()
	if err := q.Append(dir, order("A", "a")); err != nil {
		t.Fatal(err)
	}
	// A reset file that cannot be read still counts as a reset that waits.
	if err := os.WriteFile(harnessrt.ResetPath(filepath.Join(dir, "sessions", "3")), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if items, wake := q.Take(dir, 3, 1); items != nil || wake == nil {
		t.Fatalf("take during a reset: %+v", items)
	}
	// A queue path that cannot be read as a file gives an error and is left alone.
	if err := os.Remove(delivery.QueuePath(dir, 3)); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(delivery.QueuePath(dir, 3), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := q.Ack(dir, 3, 1); err == nil {
		t.Fatal("ack of an unreadable queue: no error")
	}
	if fi, err := os.Stat(delivery.QueuePath(dir, 3)); err != nil || !fi.IsDir() {
		t.Fatalf("unreadable queue replaced: %v", err)
	}
}

// Busy and SessionBusy see waiting items and open orders; WakeCodex closes an open wait.
func TestBusyAndWakeCodex(t *testing.T) {
	dir := queueDir(t)
	q := NewQueues()
	var orders orderbook.OrderBook
	if q.Busy(dir, 3) || SessionBusy(dir, &orders, q, 3) {
		t.Fatal("an empty session is busy")
	}
	// A quiet peer item is news that waits for the next real item; alone it is no work.
	if err := q.AppendPeer(dir, delivery.Routed{N: 3, ID: "peer-1-1", Kind: "PEER", Text: "news", Quiet: true}); err != nil {
		t.Fatal(err)
	}
	if q.Busy(dir, 3) || SessionBusy(dir, &orders, q, 3) {
		t.Fatal("a quiet peer item alone made the session busy")
	}
	if err := orderbook.WriteOrders(dir, 3, []orderbook.OpenOrder{{ID: "O1"}}); err != nil {
		t.Fatal(err)
	}
	if q.Busy(dir, 3) || !SessionBusy(dir, &orders, q, 3) {
		t.Fatal("an open order: want SessionBusy only")
	}
	if err := q.Append(dir, order("A", "a")); err != nil {
		t.Fatal(err)
	}
	if !q.Busy(dir, 3) {
		t.Fatal("a queued item is not busy")
	}
	q.WakeCodex(3)
	_, wake := q.Take(dir, 4, 1)
	q.WakeCodex(4)
	select {
	case <-wake:
	default:
		t.Fatal("WakeCodex left the wait open")
	}
	if _, ok := q.Wake[4]; ok {
		t.Fatal("WakeCodex kept the wake channel")
	}
}

// LaunchControl queues a launch item for the claim's source session; a claim with no native
// launch is refused.
func TestLaunchControlQueuesForTheSource(t *testing.T) {
	dir := queueDir(t)
	q := NewQueues()
	if err := q.LaunchControl(dir, chatgroups.PendingGroup{}, "go"); err == nil {
		t.Fatal("no native launch: no error")
	}
	if err := q.LaunchControl(dir, chatgroups.PendingGroup{Native: &harnessrt.NativeLaunch{Source: 3}}, "go"); err != nil {
		t.Fatal(err)
	}
	items, _ := delivery.ReadQueueFile(dir, 3)
	if len(items) != 1 || items[0].Kind != harnessrt.KindLaunch || items[0].Text != "go" {
		t.Fatalf("queued %+v", items)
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

// PauseKey names the pause mark and its time, and is empty with no mark.
func TestPauseKeyNamesTheMark(t *testing.T) {
	d := filepath.Join(queueDir(t), "sessions", "3")
	if got := PauseKey(d); got != "" {
		t.Fatalf("no mark: %q", got)
	}
	if err := os.WriteFile(filepath.Join(d, "idle"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if got := PauseKey(d); !strings.HasPrefix(got, "idle ") {
		t.Fatalf("idle mark: %q", got)
	}
}
