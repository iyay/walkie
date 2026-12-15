package app

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"walkie/internal/delivery"
	"walkie/internal/orderbook"
)

func TestLimitsReadConfigOverDefaults(t *testing.T) {
	cases := []struct {
		name       string
		config     *string // nil means no config file at all
		wantHour   int
		wantMinute int
		wantGroup  int
	}{
		{"no file", nil, 120, 20, 30},
		{"empty file", strp(""), 120, 20, 30},
		{"per_hour alone", strp("per_hour=200\n"), 200, 20, 30},
		{"per_minute alone", strp("per_minute=5\n"), 120, 5, 30},
		{"per_group_hour alone", strp("per_group_hour=7\n"), 120, 20, 7},
		{"all three", strp("per_hour=90\nper_minute=9\nper_group_hour=3\n"), 90, 9, 3},
		{"last line has no newline", strp("per_hour=90\nper_group_hour=3"), 90, 20, 3},
		{"malformed per_hour keeps the default", strp("per_hour=abc\n"), 120, 20, 30},
		{"malformed per_minute keeps the default", strp("per_minute=\n"), 120, 20, 30},
		{"malformed per_group_hour keeps the default", strp("per_group_hour=lots\n"), 120, 20, 30},
		{"a bad line leaves the good lines alone", strp("per_hour=abc\nper_minute=5\nper_group_hour=2\n"), 120, 5, 2},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			if c.config != nil {
				if err := os.WriteFile(filepath.Join(dir, "config"), []byte(*c.config), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			hour, minute, group := limits(dir)
			if hour != c.wantHour || minute != c.wantMinute || group != c.wantGroup {
				t.Fatalf("limits = %d, %d, %d; want %d, %d, %d", hour, minute, group, c.wantHour, c.wantMinute, c.wantGroup)
			}
		})
	}
}

func strp(s string) *string { return &s }

// hasMonotonic says whether a time still carries Go's monotonic reading, which stands still
// while the machine sleeps.
func hasMonotonic(t time.Time) bool { return strings.Contains(t.String(), " m=") }

// The rate windows are measured in wall time, so an hour of sleep frees an hour of slots. A
// slot time that kept the monotonic reading would be compared with it, and sleep would not count.
func TestRateWindowsKeepWallTimesOnly(t *testing.T) {
	l := delivery.NewLimiter(60, 10, 3)
	if ok, why := l.Allow(time.Now(), "one@g.us"); !ok {
		t.Fatalf("first send refused: %s", why)
	}
	for _, st := range append(append([]time.Time(nil), l.Sent...), l.ByGroup["one@g.us"]...) {
		if hasMonotonic(st) {
			t.Fatalf("the limiter kept %v with its monotonic reading", st)
		}
	}
	b := &orderbook.OrderBook{PerHour: 5}
	if !b.TakeMoves(time.Now(), 2) {
		t.Fatal("the move budget refused two moves")
	}
	for _, mt := range b.Moves {
		if hasMonotonic(mt) {
			t.Fatalf("the move budget kept %v with its monotonic reading", mt)
		}
	}
}

// A clock set back leaves slots stamped after now. They come from the old clock, so they no
// longer hold a cap, or a group would wait hours instead of at most one.
func TestRateWindowsDropSlotsAheadOfNow(t *testing.T) {
	start := time.Date(2026, 10, 25, 9, 0, 0, 0, time.UTC)
	back := start.Add(-2 * time.Hour)
	l := delivery.NewLimiter(1, 1, 1)
	if ok, why := l.Allow(start, "one@g.us"); !ok {
		t.Fatalf("first send refused: %s", why)
	}
	if !l.Free(back, "one@g.us") {
		t.Fatal("Free says a slot stamped after now is still taken")
	}
	if ok, why := l.Allow(back, "one@g.us"); !ok {
		t.Fatalf("a send after the clock went back was refused: %s", why)
	}
	b := &orderbook.OrderBook{PerHour: 1}
	if !b.TakeMoves(start, 1) {
		t.Fatal("the move budget refused the first move")
	}
	if !b.TakeMoves(back, 1) {
		t.Fatal("the move budget kept a move stamped after now")
	}
}
