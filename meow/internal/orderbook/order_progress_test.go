package orderbook

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"walkie/internal/delivery"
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

func idsOf(orders []OpenOrder) []string {
	var ids []string
	for _, o := range orders {
		ids = append(ids, o.ID)
	}
	return ids
}

func TestOpenOrdersOfASession(t *testing.T) {
	var b OrderBook
	a := OpenOrder{ID: "A", Chat: "g1", Text: "first"}
	s := OpenOrder{ID: "S", Chat: "g1", Kind: "status", Text: "?"}
	c := OpenOrder{ID: "C", Chat: "g1", Text: "second"}

	t.Run("Open reads the file oldest first, and nothing when it is missing or a folder", func(t *testing.T) {
		dir := sessionWithOrders(t, 1, a, s, c)
		if got := idsOf(b.Open(dir, 1)); !reflect.DeepEqual(got, []string{"A", "S", "C"}) {
			t.Fatalf("open %v, want A S C", got)
		}
		if got := b.Open(t.TempDir(), 1); got != nil {
			t.Fatalf("no file gave %v, want none", got)
		}
		broken := t.TempDir()
		if err := os.MkdirAll(OrdersPath(broken, 1), 0700); err != nil {
			t.Fatal(err)
		}
		if got := b.Open(broken, 1); got != nil {
			t.Fatalf("an unreadable file gave %v, want none", got)
		}
	})

	t.Run("Closable gives only orders with a confirmed delivery record", func(t *testing.T) {
		dir := sessionWithOrders(t, 1, a, s, c)
		store := delivery.NewStore(dir)
		now := time.Now()
		for id, state := range map[string]delivery.Admission{"A": delivery.AdmissionConfirmed, "S": delivery.AdmissionUncertain} {
			if err := store.Save(delivery.Record{Session: 1, Source: id, Group: "g1", Harness: "Claude Code", Text: "x", State: state, At: now}); err != nil {
				t.Fatal(err)
			}
		}
		read, left := b.Closable(dir, 1)
		if got := idsOf(read); !reflect.DeepEqual(got, []string{"A"}) || !reflect.DeepEqual(left, []string{"S", "C"}) {
			t.Fatalf("read %v, left %v, want read A and left S C", got, left)
		}
		if read, left := b.Closable(t.TempDir(), 1); read != nil || left != nil {
			t.Fatalf("no file gave read %v, left %v, want none", read, left)
		}
	})

	t.Run("HasOpenStatus is true only for an open ? in that chat", func(t *testing.T) {
		dir := sessionWithOrders(t, 1, a, s)
		for _, tc := range []struct {
			name string
			dir  string
			n    int
			chat string
			want bool
		}{
			{"a ? in the chat", dir, 1, "g1", true},
			{"another chat", dir, 1, "g2", false},
			{"session 0", dir, 0, "g1", false},
			{"no file", t.TempDir(), 1, "g1", false},
		} {
			if got := b.HasOpenStatus(tc.dir, tc.n, tc.chat); got != tc.want {
				t.Errorf("%s: got %v, want %v", tc.name, got, tc.want)
			}
		}
	})

	t.Run("MarkQueuedAnswer marks only the named orders that are there", func(t *testing.T) {
		dir := sessionWithOrders(t, 1, a, c)
		if err := b.MarkQueuedAnswer(dir, 1, []string{"A", "gone"}, "M1"); err != nil {
			t.Fatal(err)
		}
		got := ReadOrders(dir, 1)
		if len(got) != 2 || got[0].QueuedAnswer != "M1" || got[1].QueuedAnswer != "" {
			t.Fatalf("orders %+v, want only A marked M1", got)
		}
		if err := b.MarkQueuedAnswer(t.TempDir(), 1, []string{"A"}, "M1"); err == nil {
			t.Fatal("a session with no folder gave no error")
		}
	})

	t.Run("Recorded gives the named orders still open", func(t *testing.T) {
		dir := sessionWithOrders(t, 1, a, s, c)
		if got := idsOf(b.Recorded(dir, 1, []string{"C", "A", "gone"})); !reflect.DeepEqual(got, []string{"A", "C"}) {
			t.Fatalf("recorded %v, want A C", got)
		}
		if got := b.Recorded(dir, 0, []string{"A"}); got != nil {
			t.Fatalf("session 0 gave %v, want none", got)
		}
		if got := b.Recorded(dir, 1, nil); got != nil {
			t.Fatalf("no ids gave %v, want none", got)
		}
	})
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

func TestOwnReactionEcho(t *testing.T) {
	var b OrderBook
	start := time.Now()
	if b.OwnReactionEcho("R1") {
		t.Fatal("an id never noted counted as our own")
	}
	b.NoteOwnReaction("R1", start)
	if !b.OwnReactionEcho("R1") {
		t.Fatal("a noted id did not count as our own")
	}
	// Asking does not use the id up: its echo may come back more than once.
	if !b.OwnReactionEcho("R1") {
		t.Fatal("a noted id counted only once")
	}
	if b.OwnReactionEcho("R2") {
		t.Fatal("another id counted as our own")
	}
	// A later note cuts every id older than the window, so the list does not grow.
	b.NoteOwnReaction("R3", start.Add(ownEchoWindow+time.Second))
	if b.OwnReactionEcho("R1") || !b.OwnReactionEcho("R3") || len(b.Own) != 1 {
		t.Fatalf("after the window: R1 %v, R3 %v, kept %d; want false, true, 1", b.OwnReactionEcho("R1"), b.OwnReactionEcho("R3"), len(b.Own))
	}
}
