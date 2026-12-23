package delivery

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// scheduledAt is the time these tests run at.
var scheduledAt = time.Date(2026, 12, 23, 20, 15, 0, 0, time.UTC)

func heldMessage(id string) ScheduledMessage {
	return ScheduledMessage{Chat: "120363000000000001@g.us", ID: id, RevealID: "key-" + id,
		Written: scheduledAt.Unix(), Due: scheduledAt.Add(time.Hour).Unix(), Message: []byte("words of " + id)}
}

func holdOne(t *testing.T, dir string, m ScheduledMessage) {
	t.Helper()
	if fresh, err := HoldScheduled(dir, m); err != nil || !fresh {
		t.Fatalf("hold %s: fresh %v, %v", m.ID, fresh, err)
	}
}

// heldIDs is the set of messages that still wait.
func heldIDs(dir string, now time.Time) map[string]bool {
	ids := map[string]bool{}
	for _, m := range HeldScheduled(dir, now) {
		ids[m.ID] = true
	}
	return ids
}

func TestScheduledFiles(t *testing.T) {
	t.Parallel()
	t.Run("a held message is read back whole", func(t *testing.T) {
		t.Parallel()
		dir, want := t.TempDir(), heldMessage("A1")
		holdOne(t, dir, want)
		got := HeldScheduled(dir, scheduledAt)
		if len(got) != 1 || got[0].Chat != want.Chat || got[0].ID != want.ID || got[0].RevealID != want.RevealID ||
			got[0].Written != want.Written || got[0].Due != want.Due || string(got[0].Message) != string(want.Message) {
			t.Fatalf("got %+v, want %+v", got, want)
		}
	})
	t.Run("an id is held once, also after it is finished", func(t *testing.T) {
		t.Parallel()
		dir, m := t.TempDir(), heldMessage("A1")
		holdOne(t, dir, m)
		if fresh, err := HoldScheduled(dir, m); fresh || err != nil {
			t.Fatalf("second hold: fresh %v, %v", fresh, err)
		}
		if err := FinishScheduled(dir, m, scheduledAt); err != nil {
			t.Fatal(err)
		}
		if fresh, err := HoldScheduled(dir, m); fresh || err != nil {
			t.Fatalf("hold after the end: fresh %v, %v", fresh, err)
		}
		if ids := heldIDs(dir, scheduledAt); len(ids) != 0 {
			t.Fatalf("a finished message still waits: %v", ids)
		}
	})
	t.Run("a finished message leaves no words, and its id for 15 days", func(t *testing.T) {
		t.Parallel()
		dir, m := t.TempDir(), heldMessage("A1")
		holdOne(t, dir, m)
		if err := FinishScheduled(dir, m, scheduledAt); err != nil {
			t.Fatal(err)
		}
		files := scheduledFiles(t, dir)
		if len(files) != 1 {
			t.Fatalf("files %v, want the one id", files)
		}
		saved, _ := os.ReadFile(files[0])
		for _, left := range []string{"d29yZHMgb2Yg", "key-A1"} {
			if strings.Contains(string(saved), left) {
				t.Fatalf("%q is still saved: %s", left, saved)
			}
		}
		HeldScheduled(dir, scheduledAt.Add(15*24*time.Hour-time.Minute))
		if n := len(scheduledFiles(t, dir)); n != 1 {
			t.Fatalf("%d files before 15 days, want 1", n)
		}
		HeldScheduled(dir, scheduledAt.Add(15*24*time.Hour+time.Minute))
		if n := len(scheduledFiles(t, dir)); n != 0 {
			t.Fatalf("%d files after 15 days, want 0", n)
		}
	})
	t.Run("an id cannot name a file outside the folder", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		for _, id := range []string{"../x", "/etc/x", "..", ""} {
			holdOne(t, dir, heldMessage(id))
		}
		if n := len(scheduledFiles(t, dir)); n != 4 {
			t.Fatalf("%d files in the folder, want 4", n)
		}
		entries, _ := os.ReadDir(dir)
		if len(entries) != 1 {
			t.Fatalf("the state folder has %v, want only the one folder", entries)
		}
	})
	t.Run("a state folder with a bracket in its name", func(t *testing.T) {
		t.Parallel()
		dir := filepath.Join(t.TempDir(), "state[1]")
		holdOne(t, dir, heldMessage("A1"))
		if ids := heldIDs(dir, scheduledAt); !ids["A1"] {
			t.Fatalf("held %v, want A1", ids)
		}
	})
	t.Run("a damaged file stops no other message", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		holdOne(t, dir, heldMessage("GOOD"))
		for name, data := range map[string]string{"cut.json": `{"id":"BAD","mess`, "empty.json": "", "blank.json": "{}", "renamed.json": `{"chat":"C","id":"MOVED"}`} {
			if err := os.WriteFile(filepath.Join(dir, "scheduled", name), []byte(data), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if ids := heldIDs(dir, scheduledAt); len(ids) != 1 || !ids["GOOD"] {
			t.Fatalf("held %v, want GOOD alone", ids)
		}
	})
	t.Run("a message that cannot be marked as finished is removed", func(t *testing.T) {
		t.Parallel()
		dir, m := t.TempDir(), heldMessage("A1")
		// A folder in the place of the file: it can be removed, but no file can be saved there.
		if err := os.MkdirAll(scheduledPath(dir, m.Chat, m.ID), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := FinishScheduled(dir, m, scheduledAt); err == nil {
			t.Fatal("no error for an id that was not saved")
		}
		if files := scheduledFiles(t, dir); len(files) != 0 {
			t.Fatalf("still there: %v", files)
		}
	})
	t.Run("files are readable by this user only", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		holdOne(t, dir, heldMessage("A1"))
		folder, _ := os.Stat(filepath.Join(dir, "scheduled"))
		file, _ := os.Stat(scheduledFiles(t, dir)[0])
		if folder.Mode().Perm() != 0o700 || file.Mode().Perm() != 0o600 {
			t.Fatalf("folder %v, file %v", folder.Mode().Perm(), file.Mode().Perm())
		}
	})
	t.Run("forgetting leaves nothing", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		if err := ForgetScheduled(dir); err != nil {
			t.Fatalf("with nothing held: %v", err)
		}
		holdOne(t, dir, heldMessage("A1"))
		if err := ForgetScheduled(dir); err != nil {
			t.Fatal(err)
		}
		if n := len(scheduledFiles(t, dir)); n != 0 {
			t.Fatalf("%d files left", n)
		}
	})
}

func scheduledFiles(t *testing.T, dir string) []string {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(dir, "scheduled", "*"))
	if err != nil {
		t.Fatal(err)
	}
	return files
}
