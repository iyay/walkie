package app

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"walkie/internal/delivery"
	"walkie/internal/statedir"
	"walkie/internal/upkeep"
)

// The prune runs on every tick while the daemon is up, and the loop ends with the daemon.
func TestPruneRunsOnEachTick(t *testing.T) {
	s, _, dir := newTestServer(t)
	media := filepath.Join(dir, "media")
	os.MkdirAll(media, 0o700)
	old, fresh := filepath.Join(media, "old.jpg"), filepath.Join(media, "new.jpg")
	statedir.WriteFile(old, "x")
	statedir.WriteFile(fresh, "x")
	past := time.Now().Add(-31 * 24 * time.Hour)
	os.Chtimes(old, past, past)
	tick := make(chan time.Time)
	done := make(chan struct{})
	go func() { s.runPrune(tick); close(done) }()
	tick <- time.Now()
	tick <- time.Now()
	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Fatalf("a 31-day-old file stayed: %v", err)
	}
	if _, err := os.Stat(fresh); err != nil {
		t.Fatalf("a new file went: %v", err)
	}
	s.closeIntake()
	<-done
}

// A held package file stays after its record is confirmed, since Codex reads it later, and
// goes with the 30-day prune.
func TestPackageFilesAgeOut(t *testing.T) {
	dir := t.TempDir()
	pkg := filepath.Join(dir, "sessions", "1", "packages")
	os.MkdirAll(pkg, 0o700)
	for _, src := range []string{"P1", "P2"} {
		statedir.WriteFile(filepath.Join(pkg, src+".txt"), "held")
	}
	store := delivery.NewStore(dir)
	for _, src := range []string{"P1", "P2"} {
		if err := store.Save(delivery.Record{Session: 1, Source: src, Text: "t", State: delivery.AdmissionQueued, At: time.Now()}); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.Mark(1, "P1", delivery.AdmissionConfirmed, "ok"); err != nil {
		t.Fatal(err)
	}
	// For Codex, confirmed means queued: the agent reads the file later, so it stays.
	if _, err := os.Stat(filepath.Join(pkg, "P1.txt")); err != nil {
		t.Fatalf("a confirmed package file went before it was read: %v", err)
	}
	// It goes with the 30-day prune.
	past := time.Now().Add(-31 * 24 * time.Hour)
	os.Chtimes(filepath.Join(pkg, "P1.txt"), past, past)
	if err := upkeep.PruneReceived(dir, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(pkg, "P1.txt")); !os.IsNotExist(err) {
		t.Fatalf("an old package file stayed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(pkg, "P2.txt")); err != nil {
		t.Fatalf("a new package file went: %v", err)
	}
}

// sent-ids past 2,000 lines is cut to the newest 1,000.
func TestSentIDsAreCapped(t *testing.T) {
	d := t.TempDir()
	var b strings.Builder
	for i := 1; i <= 2000; i++ {
		fmt.Fprintf(&b, "ID%d\n", i)
	}
	statedir.WriteFile(filepath.Join(d, "sent-ids"), b.String())
	if err := delivery.RegisterSent(d, "ID2001"); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(statedir.SessionFile(d, "sent-ids")), "\n")
	if len(lines) != 1000 || lines[0] != "ID1002" || lines[999] != "ID2001" {
		t.Fatalf("%d lines, first %q last %q", len(lines), lines[0], lines[len(lines)-1])
	}
}
