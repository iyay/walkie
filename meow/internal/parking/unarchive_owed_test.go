package parking

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestUnarchiveOwedMissingFileIsEmpty(t *testing.T) {
	got, err := LoadUnarchiveOwed(t.TempDir())
	if err != nil || len(got) != 0 {
		t.Fatalf("missing file = %v, %v, want an empty list and no error", got, err)
	}
}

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

func TestUnarchiveOwedAddKeepsOneCopyAndDropKeepsTheRest(t *testing.T) {
	dir := t.TempDir()
	for _, id := range []string{"g1@g.us", "g2@g.us", "g1@g.us"} {
		if err := AddUnarchiveOwed(dir, id); err != nil {
			t.Fatal(err)
		}
	}
	got, err := LoadUnarchiveOwed(dir)
	if err != nil || !slices.Equal(got, []string{"g1@g.us", "g2@g.us"}) {
		t.Fatalf("after adds = %v, %v, want g1 and g2 once each", got, err)
	}
	if err := DropUnarchiveOwed(dir, "g1@g.us"); err != nil {
		t.Fatal(err)
	}
	got, err = LoadUnarchiveOwed(dir)
	if err != nil || !slices.Equal(got, []string{"g2@g.us"}) {
		t.Fatalf("after drop = %v, %v, want only g2", got, err)
	}
	// An id that is not in the list is no error: a hand unarchive drops ids it never saw.
	if err := DropUnarchiveOwed(dir, "g9@g.us"); err != nil {
		t.Fatalf("drop of an unknown id: %v", err)
	}
	if err := DropUnarchiveOwed(dir, "g2@g.us"); err != nil {
		t.Fatal(err)
	}
	if got, err := LoadUnarchiveOwed(dir); err != nil || len(got) != 0 {
		t.Fatalf("after the last drop = %v, %v, want an empty list", got, err)
	}
}
