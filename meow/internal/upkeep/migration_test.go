package upkeep

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestACutRestoreRaceLoserGoesOn(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	restored := filepath.Join(filepath.Dir(dir), ".state.restore-1")
	for _, d := range []string{restored, restored + ".old"} {
		os.MkdirAll(d, 0700)
	}
	// Another process finishes the same restore first; this rename then fails.
	old := RenameDir
	t.Cleanup(func() { RenameDir = old })
	called := false
	RenameDir = func(from, to string) error {
		called = true
		os.MkdirAll(to, 0700)
		return errors.New("the folder is already there")
	}
	if _, err := FinishCutRestore(dir); err != nil {
		t.Fatalf("the race loser stopped: %v", err)
	}
	if !called {
		t.Fatal("the rename did not go through the seam, so the race was never tried")
	}
}
