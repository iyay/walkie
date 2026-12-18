package app

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"walkie/internal/clienv"
	"walkie/internal/statedir"
	"walkie/internal/watching"
)

const (
	hintNotice = `{"session_id":"claude-abc","prompt":"<task-notification>watcher done</task-notification>"}`
	hintShort  = "WhatsApp session #3 is still the channel: answer with walkie send, one short line in the terminal."
	hintTerm   = "WhatsApp session #3: the user typed in the terminal after the newest WhatsApp item; answer in the terminal, not with walkie send."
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
// user is at the terminal, so once a new WhatsApp item comes in, the next notification turn
// gets the full text again.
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
		typeAt(t, dir, "please look at the build", time.Now().Add(-2*time.Minute))
		if _, err := os.Stat(channelHintRecord(c)); !os.IsNotExist(err) {
			t.Fatalf("the typed prompt left the record: %v", err)
		}
		clienv.WriteStamp(&c.Env, 3, "last-item", time.Now().Add(-time.Minute))
		expectChannelHint(t, dir, true, "notification after the typed prompt and a newer item")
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

// typeAt runs the prompt hook on a prompt the user typed in session 3's terminal, with the
// clock at the given moment, so a test can put the typed prompt before or after an item.
func typeAt(t *testing.T, dir, prompt string, at time.Time) {
	t.Helper()
	old := clienv.RetryNow
	clienv.RetryNow = func() time.Time { return at }
	defer func() { clienv.RetryNow = old }()
	payload, err := json.Marshal(map[string]string{"session_id": "claude-abc", "prompt": prompt})
	if err != nil {
		t.Fatal(err)
	}
	if code, out := runChannelHint(t, dir, string(payload)); code != 0 || out != "" {
		t.Fatalf("typed %q: exit %d, output %q; want exit 0 and nothing", prompt, code, out)
	}
}

// noticeHint runs the prompt hook on a notification turn of the given conversation and gives
// the hint it printed, or nothing.
func noticeHint(t *testing.T, dir, conversation string) string {
	t.Helper()
	payload, err := json.Marshal(map[string]string{"session_id": conversation, "prompt": "<task-notification>watcher done</task-notification>"})
	if err != nil {
		t.Fatal(err)
	}
	code, out := runChannelHint(t, dir, string(payload))
	if code != 0 {
		t.Fatalf("notification: exit %d, output %q", code, out)
	}
	if out == "" {
		return ""
	}
	var got struct {
		Hook struct {
			Context string `json:"additionalContext"`
		} `json:"hookSpecificOutput"`
	}
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("notification output %q: %v", out, err)
	}
	return got.Hook.Context
}

// The user answers where they last wrote. A prompt typed in the terminal after the newest
// WhatsApp item makes the terminal the channel; a newer item, or a /walkie command that puts the
// session on WhatsApp, makes WhatsApp the channel again.
func TestChannelHintSaysTerminalAfterATypedPrompt(t *testing.T) {
	now := time.Now()
	earlier, later := now.Add(-2*time.Minute), now.Add(-time.Minute)
	full := fmt.Sprintf(watching.ChannelHintText, 3)
	item := func(c *cli, at time.Time) { clienv.WriteStamp(&c.Env, 3, "last-item", at) }
	// The conversation the last notification turn comes from; a row that binds another one
	// changes it.
	var conversation string
	for _, tc := range []struct {
		name  string
		steps func(t *testing.T, c *cli, dir string)
		want  string
	}{
		{"a typed prompt and no item yet", func(t *testing.T, c *cli, dir string) {
			typeAt(t, dir, "please look at the build", later)
		}, hintTerm},
		{"an item after the typed prompt", func(t *testing.T, c *cli, dir string) {
			typeAt(t, dir, "please look at the build", earlier)
			item(c, later)
		}, full},
		{"a typed prompt after the item, on two turns in a row", func(t *testing.T, c *cli, dir string) {
			item(c, earlier)
			typeAt(t, dir, "please look at the build", later)
			if got := noticeHint(t, dir, "claude-abc"); got != hintTerm {
				t.Fatalf("first notification: %q, want the terminal line", got)
			}
		}, hintTerm},
		{"terminal turns leave the reminder count alone", func(t *testing.T, c *cli, dir string) {
			item(c, earlier)
			typeAt(t, dir, "please look at the build", later)
			for turn := 1; turn <= 2; turn++ {
				if got := noticeHint(t, dir, "claude-abc"); got != hintTerm {
					t.Fatalf("terminal turn %d: %q, want the terminal line", turn, got)
				}
			}
			item(c, now)
		}, full},
		{"a typed prompt before a takeover binds another conversation", func(t *testing.T, c *cli, dir string) {
			item(c, earlier)
			// walkie types this ask into the old agent's pane, so it reaches the hook like a typed prompt.
			typeAt(t, dir, "walkie: another agent is taking over walkie session #3. Write a handoff. Then stop and wait.", later)
			if err := statedir.WriteFile(filepath.Join(c.SessionDir(3), "harness-id"), "claude-new\n"); err != nil {
				t.Fatal(err)
			}
			conversation = "claude-new"
		}, full},
		{"no typed prompt", func(t *testing.T, c *cli, dir string) { item(c, earlier) }, full},
		{"/walkie after a typed prompt", func(t *testing.T, c *cli, dir string) {
			typeAt(t, dir, "please look at the build", earlier)
			typeAt(t, dir, "/walkie", later)
		}, full},
		{"/walkie start after a typed prompt", func(t *testing.T, c *cli, dir string) {
			typeAt(t, dir, "please look at the build", earlier)
			typeAt(t, dir, "/walkie start", later)
		}, full},
		{"/walkie up after a typed prompt", func(t *testing.T, c *cli, dir string) {
			typeAt(t, dir, "please look at the build", earlier)
			typeAt(t, dir, "/walkie up", later)
		}, full},
		{"/walkie resume after a typed prompt", func(t *testing.T, c *cli, dir string) {
			typeAt(t, dir, "please look at the build", earlier)
			typeAt(t, dir, "/walkie resume 3", later)
		}, full},
		{"/walkie status after a typed prompt", func(t *testing.T, c *cli, dir string) {
			item(c, earlier)
			typeAt(t, dir, "/walkie status", later)
		}, hintTerm},
		{"a terminal stamp that cannot be read", func(t *testing.T, c *cli, dir string) {
			if err := statedir.WriteFile(filepath.Join(c.SessionDir(3), "terminal-prompt"), "soon\n"); err != nil {
				t.Fatal(err)
			}
		}, full},
		{"a session that is not on WhatsApp", func(t *testing.T, c *cli, dir string) {
			typeAt(t, dir, "please look at the build", later)
			if err := statedir.WriteFile(filepath.Join(c.SessionDir(3), "stop"), ""); err != nil {
				t.Fatal(err)
			}
		}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, dir := guardFixture(t, 3, "claude-abc")
			conversation = "claude-abc"
			tc.steps(t, c, dir)
			if got := noticeHint(t, dir, conversation); got != tc.want {
				t.Fatalf("notification: %q, want %q", got, tc.want)
			}
		})
	}
}
