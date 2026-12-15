package app

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"walkie/internal/delivery"
)

func steerTakenIDs(items []delivery.Routed) []string {
	ids := []string{}
	for _, r := range items {
		ids = append(ids, r.ID)
	}
	return ids
}

// steerServer is a test server with session 1's folder, which Append writes into.
func steerServer(t *testing.T) *server {
	t.Helper()
	s, _, dir := newTestServer(t)
	if err := os.MkdirAll(filepath.Join(dir, "sessions", "1"), 0700); err != nil {
		t.Fatal(err)
	}
	return s
}

func steerQueueIDs(t *testing.T, s *server, n int) []string {
	t.Helper()
	items, err := delivery.ReadQueueFile(s.dir, n)
	if err != nil {
		t.Fatal(err)
	}
	return steerTakenIDs(items)
}

// In every batch take hands out, steer items come first and the rest keep their order. The
// queue file itself keeps the order the items came in.
func TestTakePutsSteerItemsFirst(t *testing.T) {
	for _, tc := range []struct {
		name  string
		items []delivery.Routed
		want  []string
	}{
		{"steer after two", []delivery.Routed{{ID: "a"}, {ID: "b"}, {ID: "s", Steer: true}}, []string{"s", "a", "b"}},
		{"two steers", []delivery.Routed{{ID: "a"}, {ID: "s1", Steer: true}, {ID: "b"}, {ID: "s2", Steer: true}}, []string{"s1", "s2", "a", "b"}},
		{"no steer", []delivery.Routed{{ID: "a"}, {ID: "b"}, {ID: "c"}}, []string{"a", "b", "c"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := steerServer(t)
			var file []string
			for _, it := range tc.items {
				it.N, it.Kind, it.Text = 1, "ORDER", "x"
				if err := s.q.Append(s.dir, it); err != nil {
					t.Fatal(err)
				}
				file = append(file, it.ID)
			}
			got, _ := s.q.Take(s.dir, 1, 7)
			if !reflect.DeepEqual(steerTakenIDs(got), tc.want) {
				t.Fatalf("take = %v, want %v", steerTakenIDs(got), tc.want)
			}
			if have := steerQueueIDs(t, s, 1); !reflect.DeepEqual(have, file) {
				t.Fatalf("queue file = %v, want it unchanged %v", have, file)
			}
		})
	}
}

// A steer that comes after a watcher took the older items is handed out alone. Items already
// handed out are never handed out again.
func TestTakeNeverHandsOutAnItemTwice(t *testing.T) {
	s := steerServer(t)
	for _, id := range []string{"a", "b"} {
		if err := s.q.Append(s.dir, delivery.Routed{N: 1, ID: id, Kind: "ORDER", Text: "x"}); err != nil {
			t.Fatal(err)
		}
	}
	s.q.Take(s.dir, 1, 7)
	if err := s.q.Append(s.dir, delivery.Routed{N: 1, ID: "s", Kind: "ORDER", Text: "x", Steer: true}); err != nil {
		t.Fatal(err)
	}
	got, _ := s.q.Take(s.dir, 1, 8)
	if !reflect.DeepEqual(steerTakenIDs(got), []string{"s"}) {
		t.Fatalf("take = %v, want only the steer", steerTakenIDs(got))
	}
}
