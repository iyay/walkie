package parking

import (
	"os"
	"path/filepath"
	"testing"
)

func TestUnarchiveOwedBrokenFileIsAnError(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, UnarchiveOwedFile), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := LoadUnarchiveOwed(dir); err == nil {
		t.Fatalf("broken file read as %v, want an error", got)
	}
	if err := AddUnarchiveOwed(dir, "g1@g.us"); err == nil {
		t.Fatal("add over a broken file succeeded, want an error so the file is not wiped")
	}
}
