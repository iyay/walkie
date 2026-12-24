package chatgroups

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// guardTest is one account's guard in a fresh state folder, with a clock a test moves.
type guardTest struct {
	store *CreationStore
	clock *time.Time
	dir   string
}

func newGuardTest(t *testing.T) *guardTest {
	t.Helper()
	dir := t.TempDir()
	now := time.Date(2026, 10, 28, 9, 0, 0, 0, time.UTC)
	store := NewCreationStore(dir, "62800000001")
	store.Now = func() time.Time { return now }
	return &guardTest{store: store, clock: &now, dir: dir}
}

func (g *guardTest) advance(d time.Duration) { *g.clock = g.clock.Add(d) }

func TestGroupCreateStateIsPerAccount(t *testing.T) {
	g := newGuardTest(t)
	attempt, err := g.store.Begin("mkgroup", "Work")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := g.store.Block(attempt, "rate limit"); err != nil {
		t.Fatal(err)
	}
	// Another account is not restricted by this one.
	other := NewCreationStore(g.dir, "628111111111")
	other.Now = g.store.Now
	if a, err := other.Begin("mkgroup", "Other"); err != nil || a == "" {
		t.Fatalf("other account begin: %q %v", a, err)
	}
	// And coming back to the first account finds its restriction still there.
	back := NewCreationStore(g.dir, "62800000001")
	back.Now = g.store.Now
	if _, err := back.Begin("mkgroup", "Back"); err == nil {
		t.Fatal("the first account's cooldown must survive the switch")
	}
}

func TestGroupCreateStateFailsClosed(t *testing.T) {
	for name, corrupt := range map[string]string{
		"truncated": `{"v":1,"account":"x","attempt":`,
		"empty":     "",
		"not json":  "hello",
	} {
		g := newGuardTest(t)
		if err := os.MkdirAll(filepath.Dir(g.store.File), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(g.store.File, []byte(corrupt), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := g.store.Begin("mkgroup", "Work"); err == nil {
			t.Fatalf("%s: a guard nobody can read must refuse a create", name)
		}
		// The unreadable file is kept: it is the only record of what may have happened.
		if _, err := os.Stat(g.store.File); err != nil {
			t.Fatalf("%s: the guard file must not be deleted: %v", name, err)
		}
	}
	// A symlinked guard is refused too, and left alone.
	g := newGuardTest(t)
	if err := os.MkdirAll(filepath.Dir(g.store.File), 0700); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(g.dir, "elsewhere.json")
	if err := os.WriteFile(target, []byte(`{"v":1}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, g.store.File); err != nil {
		t.Fatal(err)
	}
	if _, err := g.store.Begin("mkgroup", "Work"); err == nil {
		t.Fatal("a symlinked guard must refuse a create")
	}
	if st, err := os.Lstat(g.store.File); err != nil || st.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("the guard link must not be replaced: %v", err)
	}
}

func TestGroupCreateStateFailedWriteKeepsTheLastIntent(t *testing.T) {
	g := newGuardTest(t)
	attempt, err := g.store.Begin("mkgroup", "Work")
	if err != nil {
		t.Fatal(err)
	}
	// A folder nobody can write keeps the intent that is already there.
	if err := os.Chmod(filepath.Dir(g.store.File), 0500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(filepath.Dir(g.store.File), 0700) })
	if err := g.store.Created(attempt, "120363000000000001@g.us"); err == nil {
		t.Fatal("a write that cannot land must report failure")
	}
	loaded, err := g.store.Load()
	if err != nil || loaded.Attempt != attempt || loaded.Phase != CreationPhaseIntent {
		t.Fatalf("the last intent was lost: %+v %v", loaded, err)
	}
}
