package installer

import (
	"os"
	"path/filepath"
	"strings"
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

// TestWizardColorAccentsOnlyChoiceGroups checks that a note in brackets before a colon is not
// colored as if it were a list of choices.
func TestWizardColorAccentsOnlyChoiceGroups(t *testing.T) {
	w := &Wizard{Color: true}
	note := "   Custom ntfy server URL (credentials come from saved settings or WALKIE_NTFY_TOKEN):"
	if got := w.heading(note); strings.Contains(got, SgrAccent) {
		t.Fatalf("a note got the choice accent: %q", got)
	}
	if got := w.heading("   Phone alerts? Choose 1-3 [1]:"); !strings.Contains(got, "\x1b[1;34m[1]\x1b[0m") {
		t.Fatalf("a numbered default lost its accent: %q", got)
	}
}

// Home paths print short, so a line stays readable; a folder that only shares the prefix is
// someone else's and keeps its full path.
func TestWizardHomePathsPrintShort(t *testing.T) {
	w := &Wizard{Home: "/Users/ana"}
	for in, want := range map[string]string{
		"/Users/ana/.local/share/walkie": "~/.local/share/walkie",
		"/Users/ana":                     "~",
		"/Users/anabel/x":                "/Users/anabel/x",
		"/opt/walkie":                    "/opt/walkie",
	} {
		if got := w.homePath(in); got != want {
			t.Errorf("homePath(%q) = %q, want %q", in, got, want)
		}
	}
}

// A mark always lands in the same column, so a run of summary lines reads as one block.
func TestWizardMarkLineKeepsOneColumn(t *testing.T) {
	for _, n := range []int{0, 10, markColumn - 2, markColumn - 1, markColumn, 120} {
		text := strings.Repeat("a", n)
		line := MarkLine(text, "✓")
		runes := []rune(line)
		if len(runes) > LineWidth || runes[markColumn] != '✓' || len(runes) != markColumn+1 {
			t.Errorf("length %d: mark at the wrong place or line too wide: %q", n, line)
		}
		if n > markColumn-1 && !strings.Contains(line, "…") {
			t.Errorf("length %d: a value too long for its line must be cut with …: %q", n, line)
		}
	}
}
