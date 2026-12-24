package lifecycle

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"walkie/internal/workspaces"
)

// Many writers at once lose no id, and a remove takes every copy of the ids it is given.
func TestOrphanGroupHelpersLoseNoID(t *testing.T) {
	dir := t.TempDir()
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := workspaces.AddOrphanGroup(dir, "g"+strconv.Itoa(i%10)+"@g.us"); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	data, _ := os.ReadFile(filepath.Join(dir, "orphan-groups"))
	if n := len(strings.Fields(string(data))); n != 20 {
		t.Fatalf("%d ids after 20 adds: %q", n, data)
	}
	if err := RemoveOrphanGroups(dir, []string{"g0@g.us", "g1@g.us"}); err != nil {
		t.Fatal(err)
	}
	data, _ = os.ReadFile(filepath.Join(dir, "orphan-groups"))
	if n := len(strings.Fields(string(data))); n != 16 || strings.Contains(string(data), "g0@g.us") || strings.Contains(string(data), "g1@g.us") {
		t.Fatalf("remove left %q", data)
	}
	var rest []string
	for i := 2; i < 10; i++ {
		rest = append(rest, "g"+strconv.Itoa(i)+"@g.us")
	}
	if err := RemoveOrphanGroups(dir, rest); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "orphan-groups")); !os.IsNotExist(err) {
		t.Fatalf("an empty orphan-groups stayed: %v", err)
	}
	if err := RemoveOrphanGroups(dir, []string{"x@g.us"}); err != nil {
		t.Fatalf("remove on a missing file: %v", err)
	}

	// Both writers wait for the lock, so a remove never drops an id added at the same time.
	if err := workspaces.AddOrphanGroup(dir, "old@g.us"); err != nil {
		t.Fatal(err)
	}
	unlock, err := workspaces.LockOrphanGroups(dir)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 2)
	go func() { done <- workspaces.AddOrphanGroup(dir, "new@g.us") }()
	go func() { done <- RemoveOrphanGroups(dir, []string{"old@g.us"}) }()
	select {
	case err := <-done:
		t.Fatalf("a writer finished while the lock was held: %v", err)
	case <-time.After(200 * time.Millisecond):
	}
	if data, _ = os.ReadFile(filepath.Join(dir, "orphan-groups")); string(data) != "old@g.us\n" {
		t.Fatalf("orphan-groups changed under the lock: %q", data)
	}
	unlock()
	for range 2 {
		if err := <-done; err != nil {
			t.Fatalf("a writer after the lock was let go: %v", err)
		}
	}
	if data, _ = os.ReadFile(filepath.Join(dir, "orphan-groups")); string(data) != "new@g.us\n" {
		t.Fatalf("orphan-groups = %q", data)
	}
}
