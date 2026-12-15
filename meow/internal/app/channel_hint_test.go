package app

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"walkie/internal/statedir"
	"walkie/internal/watching"
)

const (
	hintNotice = `{"session_id":"claude-abc","prompt":"<task-notification>watcher done</task-notification>"}`
	hintTyped  = `{"session_id":"claude-abc","prompt":"please look at the build"}`
	hintShort  = "WhatsApp session #3 is still the channel: answer with walkie send, one short line in the terminal."
)

// expectChannelHint runs the prompt hook once on a notification turn of session 3 and checks
// that it printed the full reminder, or the short line when full is false.
func expectChannelHint(t *testing.T, dir string, full bool, turn string) {
	t.Helper()
	text := hintShort
	if full {
		text = fmt.Sprintf(watching.ChannelHintText, 3)
	}
	want, err := json.Marshal(map[string]any{"hookSpecificOutput": map[string]string{
		"hookEventName":     "UserPromptSubmit",
		"additionalContext": text,
	}})
	if err != nil {
		t.Fatal(err)
	}
	if code, out := runChannelHint(t, dir, hintNotice); code != 0 || out != string(want)+"\n" {
		t.Fatalf("%s: exit %d, output %q; want exit 0 and the full text %v", turn, code, out, full)
	}
}

// channelHintRecord is where session 3 keeps what the reminder last gave.
func channelHintRecord(c *cli) string {
	return filepath.Join(c.SessionDir(3), watching.ChannelHintFile)
}

// The full reminder goes out now and then, and one short line on the notification turns
// between, so the long text does not pile up in the agent's context. A typed prompt means the
// user is at the terminal, so the next notification turn gets the full text again.
func TestChannelHintGivesTheFullTextNowAndThen(t *testing.T) {
	t.Run("ten short lines come between two full texts", func(t *testing.T) {
		_, dir := guardFixture(t, 3, "claude-abc")
		for turn := 1; turn <= 23; turn++ {
			// Turn 1, 12 and 23 get the full text; the ten turns between each get the short line.
			expectChannelHint(t, dir, turn%11 == 1, fmt.Sprintf("turn %d", turn))
		}
	})
	t.Run("a typed prompt brings the full text back", func(t *testing.T) {
		c, dir := guardFixture(t, 3, "claude-abc")
		expectChannelHint(t, dir, true, "first notification")
		expectChannelHint(t, dir, false, "second notification")
		if code, out := runChannelHint(t, dir, hintTyped); code != 0 || out != "" {
			t.Fatalf("typed prompt: exit %d, output %q; want exit 0 and nothing", code, out)
		}
		if _, err := os.Stat(channelHintRecord(c)); !os.IsNotExist(err) {
			t.Fatalf("the typed prompt left the record: %v", err)
		}
		expectChannelHint(t, dir, true, "notification after the typed prompt")
	})
}

// Any doubt about the record gives the full text, and the hook never fails the turn.
func TestChannelHintGivesTheFullTextOnADoubtfulRecord(t *testing.T) {
	for _, tc := range []struct {
		name, data string
	}{
		{"another conversation", "claude-other 3\n"},
		{"a count that is no number", "claude-abc three\n"},
		{"a count past ten", "claude-abc 11\n"},
		{"an empty record", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, dir := guardFixture(t, 3, "claude-abc")
			if err := statedir.WriteFile(channelHintRecord(c), tc.data); err != nil {
				t.Fatal(err)
			}
			expectChannelHint(t, dir, true, "first notification")
			expectChannelHint(t, dir, false, "next notification")
		})
	}
	t.Run("a record that reads fine but cannot be written", func(t *testing.T) {
		if os.Geteuid() == 0 {
			t.Skip("root writes into a read-only folder")
		}
		c, dir := guardFixture(t, 3, "claude-abc")
		if err := statedir.WriteFile(channelHintRecord(c), "claude-abc 3\n"); err != nil {
			t.Fatal(err)
		}
		// A count that never moves would give the short line on every turn, so a record that
		// cannot be written gives the full text.
		if err := os.Chmod(c.SessionDir(3), 0500); err != nil {
			t.Fatal(err)
		}
		// Give write access back, so the test's temp folder can be removed.
		t.Cleanup(func() { _ = os.Chmod(c.SessionDir(3), 0700) })
		for turn := 1; turn <= 3; turn++ {
			expectChannelHint(t, dir, true, fmt.Sprintf("turn %d", turn))
		}
	})
	t.Run("a record that can be neither read nor written", func(t *testing.T) {
		c, dir := guardFixture(t, 3, "claude-abc")
		// A folder in its place: reading it fails and no file can be renamed over it, even as root.
		if err := os.MkdirAll(filepath.Join(channelHintRecord(c), "x"), 0700); err != nil {
			t.Fatal(err)
		}
		for turn := 1; turn <= 3; turn++ {
			expectChannelHint(t, dir, true, fmt.Sprintf("turn %d", turn))
		}
	})
}
