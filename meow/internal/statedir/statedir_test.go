package statedir

import (
	"os"
	"path/filepath"
	"testing"
)

func TestCLIDaemonPicksOneStateFolder(t *testing.T) {
	// An explicit WALKIE_STATE always wins.
	dir := t.TempDir()
	if got := mustStateDir(t, dir); got != dir {
		t.Fatalf("explicit WALKIE_STATE gave %q, want %q", got, dir)
	}
	// Several existing stores and no explicit choice is a question for the user, not a guess:
	// creating a second account store would lose the first pairing.
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_STATE_HOME", "")
	t.Setenv("WALKIE_STATE", "")
	one := filepath.Join(home, ".local", "state", "walkie")
	if err := os.MkdirAll(one, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(one, "self"), []byte("62800000001"), 0600); err != nil {
		t.Fatal(err)
	}
	got, err := Resolve(func() (string, error) { return filepath.Join(home, "legacy", "state", "bin", "walkie"), nil })
	if err != nil {
		t.Fatalf("one existing store should be used, got %v", err)
	}
	if got != one {
		t.Fatalf("existing store gave %q, want %q", got, one)
	}
	// The same folder found twice is still one store.
	got, err = Resolve(func() (string, error) { return filepath.Join(one, "bin", "walkie"), nil })
	if err != nil || got != one {
		t.Fatalf("one store seen twice gave %q %v, want %q", got, err, one)
	}
	// A second store makes the choice ambiguous.
	two := filepath.Join(home, "other", "state")
	if err := os.MkdirAll(two, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(two, "self"), []byte("628111111111"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := Resolve(func() (string, error) { return filepath.Join(two, "bin", "walkie"), nil }); err == nil {
		t.Fatal("two existing stores without WALKIE_STATE must ask the user, not pick one")
	}
}

func mustStateDir(t *testing.T, dir string) string {
	t.Helper()
	t.Setenv("WALKIE_STATE", dir)
	got, err := Resolve(func() (string, error) { return "/nonexistent/bin/walkie", nil })
	if err != nil {
		t.Fatalf("resolve state: %v", err)
	}
	return got
}

func TestCLIDaemonProbesTheHomeStoreUnderXDG(t *testing.T) {
	// A machine that already has a paired store keeps it, even when the shell later exports
	// XDG_STATE_HOME: the new default must not become a second store.
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("WALKIE_STATE", "")
	xdg := t.TempDir()
	t.Setenv("XDG_STATE_HOME", xdg)
	store := filepath.Join(home, ".local", "state", "walkie")
	if err := os.MkdirAll(store, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(store, "self"), []byte("62800000001"), 0600); err != nil {
		t.Fatal(err)
	}
	got, err := Resolve(func() (string, error) { return "/nonexistent/bin/walkie", nil })
	if err != nil || got != store {
		t.Fatalf("resolve gave %q %v, want the existing store %q", got, err, store)
	}
	// A store in both places is a question for the user, never a guess.
	other := filepath.Join(xdg, "walkie")
	if err := os.MkdirAll(other, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(other, "meow.db"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := Resolve(func() (string, error) { return "/nonexistent/bin/walkie", nil }); err == nil {
		t.Fatal("two stores must not be guessed between")
	}
}

func TestResolveStateFindsAStoreWhoseRestoreWasCutShort(t *testing.T) {
	// The store at the plain state home was mid-restore when the machine crashed, and the
	// shell exports XDG_STATE_HOME: the cut restore must still be found there, not a fresh
	// folder made under XDG.
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("WALKIE_STATE", "")
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	store := filepath.Join(home, ".local", "state", "walkie")
	restored := filepath.Join(home, ".local", "state", ".walkie.restore-123")
	for _, d := range []string{restored, restored + ".old"} {
		os.MkdirAll(d, 0700)
		os.WriteFile(filepath.Join(d, "self"), []byte("62800000001"), 0600)
	}
	got, err := Resolve(func() (string, error) { return "/nonexistent/bin/walkie", nil })
	if err != nil || got != store {
		t.Fatalf("resolve gave %q %v, want the store with the cut restore %q", got, err, store)
	}
}
