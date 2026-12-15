package lifecycle

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"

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
}
