package app

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"walkie/internal/delivery"
	"walkie/internal/outbound"
	"walkie/internal/watching"
)

// longText is an order far over a record's limit, full of the newlines and quotes that grow
// when the record is written as JSON.
func longText() string {
	return strings.Repeat("line \"with\" quotes\n", 4000)
}

// A very long order must not block the queue: it goes to a file, the agent gets a short line
// with the path, and the order behind it is still handed over in the same run.
func TestWatchHandsAVeryLongOrderOverAsAFile(t *testing.T) {
	s, _, dir, _ := watchTestSession(t, longText())
	s.q.Append(s.dir, delivery.Routed{N: 1, Kind: "ORDER", ID: "item-2", Time: time.Now().Unix(), Text: "the short one"})
	var out strings.Builder
	if _, _, err := watchOnceWith(t, dir, 1, watching.StdoutAdapter{Out: &out}); err != nil {
		t.Fatalf("watch: %v", err)
	}
	path := filepath.Join(dir, "sessions", "1", "long-orders", "item-1.txt")
	data, err := os.ReadFile(path)
	if err != nil || string(data) != longText() {
		t.Fatalf("file %s holds %d bytes (%v), want the whole order", path, len(data), err)
	}
	if st, err := os.Stat(path); err != nil || st.Mode().Perm() != 0600 {
		t.Fatalf("file mode %v %v, want 0600", st.Mode().Perm(), err)
	}
	if !strings.Contains(out.String(), path) || strings.Contains(out.String(), longText()) {
		t.Fatalf("printed %d bytes, want the short line with the path", out.Len())
	}
	if !strings.Contains(out.String(), "the short one") {
		t.Fatalf("the order behind the long one was not handed over: %q", out.String())
	}
	rec, err := delivery.NewStore(dir).Load(1, "item-1")
	if err != nil || !strings.Contains(rec.Text, path) {
		t.Fatalf("record %+v %v, want the short text with the path", rec, err)
	}
}

// A text just under the limit stays inline, and its record still takes its later marks.
func TestWatchKeepsAnOrderUnderTheLimitInline(t *testing.T) {
	text := strings.Repeat("x", outbound.LongOrderLimit-2)
	_, _, dir, _ := watchTestSession(t, text)
	var out strings.Builder
	if _, _, err := watchOnceWith(t, dir, 1, watching.StdoutAdapter{Out: &out}); err != nil {
		t.Fatalf("watch: %v", err)
	}
	if !strings.Contains(out.String(), text) {
		t.Fatal("an order under the limit was not printed inline")
	}
	store := delivery.NewStore(dir)
	for i := 0; i < 20; i++ {
		if _, err := store.Refuse(1, "item-1", strings.Repeat("a long refusal reason ", 20)); err != nil {
			t.Fatalf("mark %d: %v", i, err)
		}
	}
	if err := store.Mark(1, "item-1", delivery.AdmissionConfirmed, "accepted by hand"); err != nil {
		t.Fatalf("confirm: %v", err)
	}
}

// One byte over the limit is enough to send the text to a file.
func TestWatchSavesAnOrderJustOverTheLimit(t *testing.T) {
	_, _, dir, _ := watchTestSession(t, strings.Repeat("x", outbound.LongOrderLimit-1))
	var out strings.Builder
	if _, _, err := watchOnceWith(t, dir, 1, watching.StdoutAdapter{Out: &out}); err != nil {
		t.Fatalf("watch: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "sessions", "1", "long-orders", "item-1.txt")); err != nil {
		t.Fatalf("no file for an order just over the limit: %v", err)
	}
}

// An id that holds a path part must never name a file, so the run stops and the order waits.
func TestWatchRefusesALongOrderWhoseIDHoldsAPath(t *testing.T) {
	s, _, dir, _ := watchTestSession(t, "first")
	// Drop the first order so only the bad one waits.
	if err := os.Remove(filepath.Join(dir, "sessions", "1", "queue.jsonl")); err != nil {
		t.Fatal(err)
	}
	s.q.Append(s.dir, delivery.Routed{N: 1, Kind: "ORDER", ID: "a/b", Time: time.Now().Unix(), Text: longText()})
	var out strings.Builder
	if _, _, err := watchOnceWith(t, dir, 1, watching.StdoutAdapter{Out: &out}); err == nil {
		t.Fatal("a long order with a path in its id was handed over")
	}
	if _, err := os.Stat(filepath.Join(dir, "sessions", "1", "long-orders")); !os.IsNotExist(err) {
		t.Fatalf("long-orders folder exists (%v), want nothing written", err)
	}
	if ids := queuedIDs(t, dir); len(ids) != 1 || ids[0] != "a/b" {
		t.Fatalf("queue holds %v, want the order kept", ids)
	}
}

// A file that cannot be written leaves the order in the queue and says why.
func TestWatchKeepsALongOrderQueuedWhenItsFileFails(t *testing.T) {
	_, _, dir, _ := watchTestSession(t, longText())
	// A plain file where the folder should be makes the write fail.
	if err := os.WriteFile(filepath.Join(dir, "sessions", "1", "long-orders"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	_, _, err := watchOnceWith(t, dir, 1, watching.StdoutAdapter{Out: &out})
	if err == nil || !strings.Contains(err.Error(), "long-orders") {
		t.Fatalf("watch error %v, want one naming the file", err)
	}
	if ids := queuedIDs(t, dir); len(ids) != 1 || ids[0] != "item-1" {
		t.Fatalf("queue holds %v, want the order kept", ids)
	}
}
