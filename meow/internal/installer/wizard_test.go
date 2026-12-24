package installer

import (
	"os"
	"path/filepath"
	"testing"
)

// A newer code already in the daemon log is shown without starting anything; with none, a
// fresh code is fetched.
func TestNextCodePrefersANewerCodeInTheLog(t *testing.T) {
	dir := t.TempDir()
	log := filepath.Join(dir, "meow-notify.log")
	fetched := 0
	fetch := func() (PairResult, error) { fetched++; return PairResult{Code: "FRESH"}, nil }
	os.WriteFile(log, []byte("2026-11-10T10:00:00 link WhatsApp, kode: OLD1\n2026-11-10T10:03:00 link WhatsApp, kode: NEW2\n"), 0600)
	if got, _ := NextCode(log, "OLD1", fetch); got.Code != "NEW2" || fetched != 0 {
		t.Fatalf("got %q after %d fetches, want the newer code from the log", got.Code, fetched)
	}
	if got, _ := NextCode(log, "NEW2", fetch); got.Code != "FRESH" || fetched != 1 {
		t.Fatalf("got %q after %d fetches, want a fetched code", got.Code, fetched)
	}
}
