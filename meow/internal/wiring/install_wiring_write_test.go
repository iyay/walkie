package wiring

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestWriteHookWiring(t *testing.T) {
	now := time.Date(2026, 10, 30, 4, 15, 0, 0, time.UTC)
	backupName := "settings.json.walkie-20261030T041500Z.bak"
	askRow := Table[0]     // PreToolUse, matcher AskUserQuestion
	channelRow := Table[3] // UserPromptSubmit, no matcher

	setup := func(t *testing.T, body string, mode os.FileMode) (home, path string) {
		t.Helper()
		home = t.TempDir()
		path = filepath.Join(home, ".claude", "settings.json")
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if body != "" {
			if err := os.WriteFile(path, []byte(body), mode); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(path, mode); err != nil {
				t.Fatal(err)
			}
		}
		return home, path
	}
	read := func(t *testing.T, path string) string {
		t.Helper()
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	// names lists the folder, so a test sees a left-over temp file or an unwanted backup.
	names := func(t *testing.T, path string) []string {
		t.Helper()
		entries, err := os.ReadDir(filepath.Dir(path))
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, e := range entries {
			out = append(out, e.Name())
		}
		return out
	}

	t.Run("merge keeps every byte the user wrote and adds entries at the end", func(t *testing.T) {
		old := `{"zeta": 1.50, "hooks": {"PreToolUse": [{"matcher": "Bash", "hooks": [{"type": "command", "command": "~/mine.sh", "timeout": 1e3}]}], "Other": null}, "note": "<a & b>", "alpha": [true, false, null, {}, []]}`
		// 0664 is a mode the usual umask cuts, so a backup that skips its chmod shows up.
		home, path := setup(t, old, 0664)
		got, err := WriteHookWiring(home, path, []Row{askRow, channelRow}, nil, now)
		if err != nil {
			t.Fatal(err)
		}
		want := `{
  "zeta": 1.50,
  "hooks": {
    "PreToolUse": [
      {
        "matcher": "Bash",
        "hooks": [
          {
            "type": "command",
            "command": "~/mine.sh",
            "timeout": 1e3
          }
        ]
      },
      {
        "matcher": "AskUserQuestion",
        "hooks": [
          {
            "type": "command",
            "command": "~/.claude/hooks/walkie-ask-guard.sh"
          }
        ]
      }
    ],
    "Other": null,
    "UserPromptSubmit": [
      {
        "hooks": [
          {
            "type": "command",
            "command": "~/.claude/hooks/walkie-channel-hint.sh"
          }
        ]
      }
    ]
  },
  "note": "<a & b>",
  "alpha": [
    true,
    false,
    null,
    {},
    []
  ]
}
`
		if body := read(t, path); body != want {
			t.Fatalf("settings =\n%s\nwant\n%s", body, want)
		}
		wantBackup := filepath.Join(filepath.Dir(path), backupName)
		if got.Changes != 2 || got.Backup != wantBackup || got.Created {
			t.Fatalf("result = %+v, want 2 changes and backup %s", got, wantBackup)
		}
		if body := read(t, wantBackup); body != old {
			t.Fatalf("backup = %q, want the old bytes", body)
		}
		for _, p := range []string{path, wantBackup} {
			info, err := os.Stat(p)
			if err != nil {
				t.Fatal(err)
			}
			if info.Mode().Perm() != 0664 {
				t.Fatalf("%s mode = %v, want 0664", p, info.Mode().Perm())
			}
		}
		if n := names(t, path); len(n) != 2 {
			t.Fatalf("folder holds %v, want only the settings and one backup", n)
		}
	})

	t.Run("a missing or null hooks key or event is created", func(t *testing.T) {
		for name, old := range map[string]string{
			"no hooks key": `{"model": "x"}`,
			"null hooks":   `{"model": "x", "hooks": null}`,
			"null event":   `{"model": "x", "hooks": {"UserPromptSubmit": null}}`,
		} {
			t.Run(name, func(t *testing.T) {
				home, path := setup(t, old, 0600)
				if _, err := WriteHookWiring(home, path, []Row{channelRow}, nil, now); err != nil {
					t.Fatal(err)
				}
				want := "{\n  \"model\": \"x\",\n  \"hooks\": {\n    \"UserPromptSubmit\": [\n      {\n        \"hooks\": [\n          {\n            \"type\": \"command\",\n            \"command\": \"~/.claude/hooks/walkie-channel-hint.sh\"\n          }\n        ]\n      }\n    ]\n  }\n}\n"
				if body := read(t, path); body != want {
					t.Fatalf("settings =\n%s\nwant\n%s", body, want)
				}
			})
		}
	})

	t.Run("removal drops only walkie hooks and what they leave empty", func(t *testing.T) {
		old := `{"hooks": {"Stop": [{"hooks": [{"type": "command", "command": "~/.claude/hooks/walkie-watch-guard.sh"}, {"type": "command", "command": "~/mine.sh"}]}, {"hooks": [{"type": "command", "command": "` + "HOME" + `/.claude/hooks/walkie-watch-guard.sh"}]}, {"hooks": []}], "SessionStart": [{"matcher": "resume", "hooks": [{"type": "command", "command": "~/.claude/hooks/walkie-resume-hint.sh"}]}]}}`
		home, path := setup(t, "", 0600)
		old = strings.ReplaceAll(old, "HOME", home)
		if err := os.WriteFile(path, []byte(old), 0600); err != nil {
			t.Fatal(err)
		}
		removed := []string{filepath.Join(home, ".claude/hooks/walkie-watch-guard.sh"), filepath.Join(home, ".claude/hooks/walkie-resume-hint.sh")}
		got, err := WriteHookWiring(home, path, nil, removed, now)
		if err != nil {
			t.Fatal(err)
		}
		// The user's own empty entry stays: walkie did not make it empty.
		want := "{\n  \"hooks\": {\n    \"Stop\": [\n      {\n        \"hooks\": [\n          {\n            \"type\": \"command\",\n            \"command\": \"~/mine.sh\"\n          }\n        ]\n      },\n      {\n        \"hooks\": []\n      }\n    ]\n  }\n}\n"
		if body := read(t, path); body != want {
			t.Fatalf("settings =\n%s\nwant\n%s", body, want)
		}
		if got.Changes != 3 {
			t.Fatalf("changes = %d, want 3", got.Changes)
		}
	})

	t.Run("removing the last walkie entry leaves an empty hooks object", func(t *testing.T) {
		home, path := setup(t, `{"hooks": {"Stop": [{"hooks": [{"type": "command", "command": "~/.claude/hooks/walkie-watch-guard.sh"}]}]}}`, 0600)
		if _, err := WriteHookWiring(home, path, nil, []string{filepath.Join(home, ".claude/hooks/walkie-watch-guard.sh")}, now); err != nil {
			t.Fatal(err)
		}
		if body := read(t, path); body != "{\n  \"hooks\": {}\n}\n" {
			t.Fatalf("settings = %q, want an empty hooks object", body)
		}
	})

	t.Run("a missing file is created with mode 0600 and no backup", func(t *testing.T) {
		home := t.TempDir()
		path := filepath.Join(home, ".codex", "hooks.json")
		got, err := WriteHookWiring(home, path, []Row{Table[4]}, nil, now)
		if err != nil {
			t.Fatal(err)
		}
		want := "{\n  \"hooks\": {\n    \"PreToolUse\": [\n      {\n        \"matcher\": \"^request_user_input$\",\n        \"hooks\": [\n          {\n            \"type\": \"command\",\n            \"command\": \"~/.codex/hooks/walkie-ask-guard.sh\"\n          }\n        ]\n      }\n    ]\n  }\n}\n"
		if body := read(t, path); body != want {
			t.Fatalf("hooks.json =\n%s\nwant\n%s", body, want)
		}
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0600 {
			t.Fatalf("mode = %v, want 0600", info.Mode().Perm())
		}
		if !got.Created || got.Backup != "" || got.Changes != 1 {
			t.Fatalf("result = %+v, want a created file with no backup", got)
		}
		if n := names(t, path); len(n) != 1 {
			t.Fatalf("folder holds %v, want only hooks.json", n)
		}
	})

	t.Run("nothing to change writes nothing", func(t *testing.T) {
		old := `{"hooks":{"UserPromptSubmit":[{"hooks":[{"command":"~/.claude/hooks/walkie-channel-hint.sh"}]}]}}`
		home, path := setup(t, old, 0600)
		got, err := WriteHookWiring(home, path, []Row{channelRow}, []string{filepath.Join(home, ".claude/hooks/walkie-watch-guard.sh")}, now)
		if err != nil {
			t.Fatal(err)
		}
		if got != (wiringWrite{}) {
			t.Fatalf("result = %+v, want no change", got)
		}
		if body := read(t, path); body != old {
			t.Fatalf("settings = %q, want it untouched", body)
		}
		if n := names(t, path); len(n) != 1 {
			t.Fatalf("folder holds %v, want no backup", n)
		}
	})

	t.Run("a file walkie cannot trust is left as it was", func(t *testing.T) {
		for name, old := range map[string]string{
			"invalid json":      `{"hooks": {`,
			"hooks is an array": `{"hooks": []}`,
			"top-level array":   `[]`,
			"event is object":   `{"hooks": {"Stop": {}}}`,
			"duplicate key":     `{"hooks": {}, "hooks": {}}`,
			"trailing data":     `{"hooks": {}} {}`,
		} {
			t.Run(name, func(t *testing.T) {
				home, path := setup(t, old, 0600)
				if _, err := WriteHookWiring(home, path, []Row{channelRow}, nil, now); err == nil {
					t.Fatal("want an error")
				}
				if body := read(t, path); body != old {
					t.Fatalf("settings = %q, want it untouched", body)
				}
				if n := names(t, path); len(n) != 1 {
					t.Fatalf("folder holds %v, want no backup or temp file", n)
				}
			})
		}
	})

	t.Run("a symlink is never written through", func(t *testing.T) {
		home, path := setup(t, "", 0600)
		real := filepath.Join(home, "real.json")
		if err := os.WriteFile(real, []byte(`{}`), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(real, path); err != nil {
			t.Fatal(err)
		}
		_, err := WriteHookWiring(home, path, []Row{channelRow}, nil, now)
		if err == nil || !strings.Contains(err.Error(), "symlink") {
			t.Fatalf("err = %v, want a symlink refusal", err)
		}
		if body := read(t, real); body != `{}` {
			t.Fatalf("link target = %q, want it untouched", body)
		}
		info, err := os.Lstat(path)
		if err != nil || info.Mode()&os.ModeSymlink == 0 {
			t.Fatalf("the link was replaced: %v %v", info, err)
		}
	})

	t.Run("a backup that cannot be made stops the write", func(t *testing.T) {
		home, path := setup(t, `{}`, 0600)
		older := filepath.Join(filepath.Dir(path), backupName)
		if err := os.WriteFile(older, []byte("older"), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := WriteHookWiring(home, path, []Row{channelRow}, nil, now); err == nil {
			t.Fatal("want an error")
		}
		if body := read(t, path); body != `{}` {
			t.Fatalf("settings = %q, want it untouched", body)
		}
		if body := read(t, older); body != "older" {
			t.Fatalf("older backup = %q, want it untouched", body)
		}
	})
}
