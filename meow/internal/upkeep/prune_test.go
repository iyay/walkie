package upkeep

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestPruneReceived(t *testing.T) {
	now := time.Date(2026, 11, 6, 12, 0, 0, 0, time.UTC)
	day := 24 * time.Hour
	line := func(id string, age time.Duration) string {
		return fmt.Sprintf(`{"kind":"message","chat":"c","id":"%s","time":%d}`, id, now.Add(-age).Unix())
	}
	touch := func(t *testing.T, path string, age time.Duration) {
		t.Helper()
		if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		when := now.Add(-age)
		if err := os.Chtimes(path, when, when); err != nil {
			t.Fatal(err)
		}
	}
	exists := func(path string) bool {
		_, err := os.Lstat(path)
		return err == nil
	}

	t.Run("media files older than 30 days go and younger or exactly 30 days stay", func(t *testing.T) {
		dir := t.TempDir()
		media := filepath.Join(dir, "media")
		os.MkdirAll(media, 0o700)
		touch(t, filepath.Join(media, "old31"), 31*day)
		touch(t, filepath.Join(media, "young29"), 29*day)
		touch(t, filepath.Join(media, "edge30"), 30*day)
		if err := PruneReceived(dir, now); err != nil {
			t.Fatal(err)
		}
		if exists(filepath.Join(media, "old31")) {
			t.Error("31 day old file should be removed")
		}
		if !exists(filepath.Join(media, "young29")) {
			t.Error("29 day old file should stay")
		}
		if !exists(filepath.Join(media, "edge30")) {
			t.Error("exactly 30 day old file should stay")
		}
	})

	t.Run("subfolders stay even when old, with their files", func(t *testing.T) {
		dir := t.TempDir()
		media := filepath.Join(dir, "media")
		sub := filepath.Join(media, "sub")
		os.MkdirAll(sub, 0o700)
		touch(t, filepath.Join(sub, "inner"), 90*day)
		old := now.Add(-90 * day)
		os.Chtimes(sub, old, old)
		if err := PruneReceived(dir, now); err != nil {
			t.Fatal(err)
		}
		if !exists(filepath.Join(sub, "inner")) {
			t.Error("a file inside a subfolder must stay")
		}
	})

	t.Run("an old symlink entry goes as a link and its target stays", func(t *testing.T) {
		dir := t.TempDir()
		media := filepath.Join(dir, "media")
		os.MkdirAll(media, 0o700)
		target := filepath.Join(dir, "outside")
		touch(t, target, 90*day)
		link := filepath.Join(media, "link")
		if err := os.Symlink(target, link); err != nil {
			t.Fatal(err)
		}
		// A link's own time cannot be set from Go, so move the clock forward instead.
		if err := PruneReceived(dir, time.Now().Add(90*day)); err != nil {
			t.Fatal(err)
		}
		if exists(link) {
			t.Error("old symlink entry should be removed")
		}
		if !exists(target) {
			t.Error("symlink target must not be touched")
		}
	})

	t.Run("a media folder that is a symlink is left alone", func(t *testing.T) {
		dir := t.TempDir()
		real := filepath.Join(dir, "elsewhere")
		os.MkdirAll(real, 0o700)
		touch(t, filepath.Join(real, "old"), 90*day)
		if err := os.Symlink(real, filepath.Join(dir, "media")); err != nil {
			t.Fatal(err)
		}
		if err := PruneReceived(dir, now); err != nil {
			t.Fatal(err)
		}
		if !exists(filepath.Join(real, "old")) {
			t.Error("files behind a media symlink must stay")
		}
	})

	t.Run("inbox keeps recent, undated and unparseable lines in order", func(t *testing.T) {
		dir := t.TempDir()
		lines := []string{
			line("old31", 31*day),
			line("young29", 29*day),
			`{"kind":"message","id":"notime"}`,
			`not json at all`,
			line("edge30", 30*day),
			line("old40", 40*day),
			line("last", time.Hour),
		}
		path := filepath.Join(dir, "inbox.jsonl")
		os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600)
		if err := PruneReceived(dir, now); err != nil {
			t.Fatal(err)
		}
		got, _ := os.ReadFile(path)
		want := strings.Join([]string{lines[1], lines[2], lines[3], lines[4], lines[6]}, "\n") + "\n"
		if string(got) != want {
			t.Errorf("inbox mismatch\ngot:\n%s\nwant:\n%s", got, want)
		}
		entries, _ := os.ReadDir(dir)
		for _, e := range entries {
			if strings.Contains(e.Name(), ".tmp-") {
				t.Errorf("temp file left behind: %s", e.Name())
			}
		}
	})

	t.Run("inbox with nothing to drop is not rewritten", func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, "inbox.jsonl")
		os.WriteFile(path, []byte(line("a", day)+"\n"), 0o600)
		stamp := now.Add(-5 * day)
		os.Chtimes(path, stamp, stamp)
		if err := PruneReceived(dir, now); err != nil {
			t.Fatal(err)
		}
		info, _ := os.Stat(path)
		if !info.ModTime().Equal(stamp) {
			t.Error("inbox was rewritten with nothing to drop")
		}
	})

	t.Run("missing media folder and missing inbox are not errors", func(t *testing.T) {
		if err := PruneReceived(t.TempDir(), now); err != nil {
			t.Fatalf("empty state folder: %v", err)
		}
	})
}
