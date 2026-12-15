package wiring

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"walkie/internal/wiring/wiringtest"
)

// hooksOf names each row by its hook file, so a failure says which hook went wrong.
func hooksOf(rows []Row) []string {
	var out []string
	for _, r := range rows {
		out = append(out, r.Hook)
	}
	return out
}

func TestWiringMissing(t *testing.T) {
	claudeAll := `{"hooks": {
	  "PreToolUse": [{"matcher": "Bash", "hooks": [{"type": "command", "command": "other.sh"}]},
	                 {"matcher": "MyOwnMatcher", "hooks": [{"type": "command", "command": "~/.claude/hooks/walkie-ask-guard.sh"}]},
	                 {"hooks": [{"type": "command", "command": "~/.claude/hooks/walkie-watch-guard.sh"}]},
	                 {"matcher": "Skill", "hooks": [{"type": "command", "command": "~/.claude/hooks/walkie-skill-seen.sh"}]}],
	  "Stop": [{"hooks": [{"type": "command", "command": "~/.claude/hooks/walkie-watch-guard.sh"}]}],
	  "SessionStart": [{"matcher": "resume", "hooks": [{"type": "command", "command": "~/.claude/hooks/walkie-resume-hint.sh"}]}],
	  "UserPromptSubmit": [{"hooks": [{"type": "command", "command": "~/.claude/hooks/walkie-channel-hint.sh"}]}],
	  "PermissionRequest": [{"hooks": [{"type": "command", "command": "~/.claude/hooks/walkie-permission-guard.sh", "timeout": 660}]}],
	  "StopFailure": [{"hooks": [{"type": "command", "command": "~/.claude/hooks/walkie-harness-event.sh"}]}]
	}}`
	for _, c := range []struct {
		name      string
		harnesses []string
		settings  map[string]string // home-relative path -> body, with HOME standing for the home folder
		wantFile  string            // home-relative settings file of the one expected gap, empty for none
		wantHooks []string
		reason    bool
	}{
		{
			name:      "missing file",
			harnesses: []string{"Claude Code"},
			wantFile:  ".claude/settings.json",
			wantHooks: []string{".claude/hooks/walkie-ask-guard.sh", ".claude/hooks/walkie-watch-guard.sh", ".claude/hooks/walkie-resume-hint.sh", ".claude/hooks/walkie-channel-hint.sh", ".claude/hooks/walkie-permission-guard.sh", ".claude/hooks/walkie-harness-event.sh", ".claude/hooks/walkie-watch-guard.sh", ".claude/hooks/walkie-skill-seen.sh"},
		},
		{
			name:      "wired with ~ and a matcher of the user's own",
			harnesses: []string{"Claude Code"},
			settings:  map[string]string{".claude/settings.json": claudeAll},
		},
		{
			name:      "wired with absolute paths",
			harnesses: []string{"Claude Code"},
			settings:  map[string]string{".claude/settings.json": strings.ReplaceAll(claudeAll, "~/", "HOME/")},
		},
		{
			name:      "hook under the wrong event",
			harnesses: []string{"Claude Code"},
			settings:  map[string]string{".claude/settings.json": strings.Replace(claudeAll, `"PreToolUse"`, `"PostToolUse"`, 1)},
			wantFile:  ".claude/settings.json",
			wantHooks: []string{".claude/hooks/walkie-ask-guard.sh", ".claude/hooks/walkie-watch-guard.sh", ".claude/hooks/walkie-skill-seen.sh"},
		},
		{
			name:      "channel hint not wired",
			harnesses: []string{"Claude Code"},
			settings:  map[string]string{".claude/settings.json": strings.Replace(claudeAll, `"UserPromptSubmit"`, `"Notification"`, 1)},
			wantFile:  ".claude/settings.json",
			wantHooks: []string{".claude/hooks/walkie-channel-hint.sh"},
		},
		{
			name:      "invalid JSON",
			harnesses: []string{"Claude Code"},
			settings:  map[string]string{".claude/settings.json": "{"},
			wantFile:  ".claude/settings.json",
			wantHooks: []string{".claude/hooks/walkie-ask-guard.sh", ".claude/hooks/walkie-watch-guard.sh", ".claude/hooks/walkie-resume-hint.sh", ".claude/hooks/walkie-channel-hint.sh", ".claude/hooks/walkie-permission-guard.sh", ".claude/hooks/walkie-harness-event.sh", ".claude/hooks/walkie-watch-guard.sh", ".claude/hooks/walkie-skill-seen.sh"},
			reason:    true,
		},
		{
			name:      "Codex with no hooks file",
			harnesses: []string{"Codex", "OpenCode"},
			wantFile:  ".codex/hooks.json",
			wantHooks: []string{".codex/hooks/walkie-ask-guard.sh", ".codex/hooks/walkie-permission-guard.sh", ".codex/hooks/walkie-harness-event.sh"},
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			home := t.TempDir()
			for rel, body := range c.settings {
				wiringtest.WriteSettings(t, home, rel, strings.ReplaceAll(body, "HOME/", home+"/"))
			}
			gaps := MissingWiring(home, c.harnesses)
			if c.wantFile == "" {
				if len(gaps) != 0 {
					t.Fatalf("want no gaps, got %+v", gaps)
				}
				return
			}
			if len(gaps) != 1 {
				t.Fatalf("want one gap, got %+v", gaps)
			}
			g := gaps[0]
			if g.Settings != filepath.Join(home, c.wantFile) {
				t.Errorf("settings %q, want %q", g.Settings, filepath.Join(home, c.wantFile))
			}
			if got := strings.Join(hooksOf(g.Rows), ","); got != strings.Join(c.wantHooks, ",") {
				t.Errorf("rows %s, want %s", got, strings.Join(c.wantHooks, ","))
			}
			if (g.Reason != "") != c.reason {
				t.Errorf("reason %q, want one: %v", g.Reason, c.reason)
			}
		})
	}
}

func TestWiringReportsTheWatchGuardPreToolUseRowSeparately(t *testing.T) {
	const stopOnly = `{"hooks": {
	  "Stop": [{"hooks": [{"type": "command", "command": "~/.claude/hooks/walkie-watch-guard.sh"}]}]
	}}`
	const both = `{"hooks": {
	  "Stop": [{"hooks": [{"type": "command", "command": "~/.claude/hooks/walkie-watch-guard.sh"}]}],
	  "PreToolUse": [{"hooks": [{"type": "command", "command": "~/.claude/hooks/walkie-watch-guard.sh"}]}]
	}}`
	pre := func(rows []Row) bool {
		for _, r := range rows {
			if r.Hook == ".claude/hooks/walkie-watch-guard.sh" && r.Event == "PreToolUse" && r.Matcher == "" {
				return true
			}
		}
		return false
	}
	stop := func(rows []Row) bool {
		for _, r := range rows {
			if r.Hook == ".claude/hooks/walkie-watch-guard.sh" && r.Event == "Stop" {
				return true
			}
		}
		return false
	}

	home := t.TempDir()
	wiringtest.WriteSettings(t, home, ".claude/settings.json", stopOnly)
	gaps := MissingWiring(home, []string{"Claude Code"})
	if len(gaps) != 1 || !pre(gaps[0].Rows) {
		t.Fatalf("a file with only the Stop row: gaps %+v, want the PreToolUse watch-guard row missing", gaps)
	}
	if stop(gaps[0].Rows) {
		t.Errorf("the Stop row is wired, but it was reported missing: %+v", gaps[0].Rows)
	}

	home = t.TempDir()
	wiringtest.WriteSettings(t, home, ".claude/settings.json", both)
	for _, g := range MissingWiring(home, []string{"Claude Code"}) {
		if pre(g.Rows) || stop(g.Rows) {
			t.Errorf("both watch-guard rows are wired, but gap %+v lists one", g)
		}
	}
}

func TestWiringBlockHoldsOnlyTheMissingRows(t *testing.T) {
	home := t.TempDir()
	// Only the ask guard is wired, so the block must hold the other seven rows.
	wiringtest.WriteSettings(t, home, ".claude/settings.json", `{"hooks": {"PreToolUse": [{"matcher": "AskUserQuestion", "hooks": [{"type": "command", "command": "~/.claude/hooks/walkie-ask-guard.sh"}]}]}}`)
	gaps := MissingWiring(home, []string{"Claude Code"})
	if len(gaps) != 1 {
		t.Fatalf("gaps %+v", gaps)
	}
	block := Block(gaps[0])
	var parsed struct {
		Hooks map[string][]struct {
			Matcher string `json:"matcher"`
			Hooks   []struct {
				Type    string `json:"type"`
				Command string `json:"command"`
			} `json:"hooks"`
		} `json:"hooks"`
	}
	if err := json.Unmarshal([]byte(block), &parsed); err != nil {
		t.Fatalf("block is not valid JSON: %v\n%s", err, block)
	}
	if len(parsed.Hooks) != 6 {
		t.Fatalf("block events %v, want Stop, PreToolUse, SessionStart, UserPromptSubmit, PermissionRequest and StopFailure only:\n%s", parsed.Hooks, block)
	}
	pre := parsed.Hooks["PreToolUse"]
	if len(pre) != 2 || pre[0].Matcher != "" || pre[0].Hooks[0].Command != "~/.claude/hooks/walkie-watch-guard.sh" ||
		pre[1].Matcher != "Skill" || pre[1].Hooks[0].Command != "~/.claude/hooks/walkie-skill-seen.sh" {
		t.Fatalf("PreToolUse entries %+v, want the watch-guard and the skill-seen hook, not the wired ask guard", pre)
	}
	channel := parsed.Hooks["UserPromptSubmit"]
	if len(channel) != 1 || channel[0].Matcher != "" || channel[0].Hooks[0].Type != "command" || channel[0].Hooks[0].Command != "~/.claude/hooks/walkie-channel-hint.sh" {
		t.Fatalf("UserPromptSubmit entry %+v", channel)
	}
	resume := parsed.Hooks["SessionStart"]
	if len(resume) != 1 || resume[0].Matcher != "resume|clear|fork" || resume[0].Hooks[0].Type != "command" || resume[0].Hooks[0].Command != "~/.claude/hooks/walkie-resume-hint.sh" {
		t.Fatalf("SessionStart entry %+v", resume)
	}
	stop := parsed.Hooks["Stop"]
	if len(stop) != 1 || stop[0].Matcher != "" || stop[0].Hooks[0].Command != "~/.claude/hooks/walkie-watch-guard.sh" {
		t.Fatalf("Stop entry %+v", stop)
	}
	if strings.Contains(block, `"matcher": ""`) {
		t.Fatalf("an empty matcher was written out:\n%s", block)
	}
}

// settingsWith is a Claude Code settings file with keys of the user's own, every walkie hook
// but the resume hint, and then these SessionStart entries (none when empty). It is laid out
// the way the write lays a file out, so any byte the write changes shows.
func settingsWith(t *testing.T, sessionStart string) string {
	t.Helper()
	cmd := func(hook string) string { return `{"type": "command", "command": "~/.claude/hooks/` + hook + `"}` }
	hooks := `"PreToolUse": [{"matcher": "AskUserQuestion", "hooks": [` + cmd("walkie-ask-guard.sh") + `]}, {"hooks": [` + cmd("walkie-watch-guard.sh") + `]}, {"matcher": "Skill", "hooks": [` + cmd("walkie-skill-seen.sh") + `]}],
	  "Stop": [{"hooks": [` + cmd("walkie-watch-guard.sh") + `]}],
	  "UserPromptSubmit": [{"hooks": [` + cmd("walkie-channel-hint.sh") + `]}],
	  "PermissionRequest": [{"hooks": [{"type": "command", "command": "~/.claude/hooks/walkie-permission-guard.sh", "timeout": 660}]}],
	  "StopFailure": [{"hooks": [` + cmd("walkie-harness-event.sh") + `]}]`
	if sessionStart != "" {
		hooks += `, "SessionStart": [` + sessionStart + `]`
	}
	root, err := decodeHookSettings([]byte(`{"model": "opus", "hooks": {` + hooks + `}, "note": "<a & b>", "cleanupPeriodDays": 1.50}`))
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	encodeOrdered(&out, root, "")
	return out.String() + "\n"
}

// resumeEntry is a SessionStart entry that runs walkie's resume hint and nothing else.
func resumeEntry(matcher string) string {
	return `{"matcher": "` + matcher + `", "hooks": [{"type": "command", "command": "~/.claude/hooks/walkie-resume-hint.sh"}]}`
}

// claudeRows is every row the install writes into the Claude Code settings.
func claudeRows() []Row {
	var rows []Row
	for _, r := range Table {
		if r.Harness == "Claude Code" {
			rows = append(rows, r)
		}
	}
	return rows
}

// changesFor is how many changes install shows for the file before it asks to write it.
func changesFor(home, path string) int {
	for _, ch := range Changes(home, []string{"Claude Code"}) {
		if ch.Settings == path {
			return ch.Count
		}
	}
	return 0
}

// walkie's own SessionStart entry must run for a fork. The write that install and update run
// gives it the new matcher only while it has the one walkie wrote before. Every other entry,
// and every other byte of the file, stays as it was.
func TestWiringGivesWalkiesResumeEntryTheForkMatcher(t *testing.T) {
	old, fork := resumeEntry("resume|clear"), resumeEntry("resume|clear|fork")
	// A second hook in one entry was put there by hand, and a new matcher would change when it runs.
	mixed := `{"matcher": "resume|clear", "hooks": [{"type": "command", "command": "~/.claude/hooks/walkie-resume-hint.sh"}, {"type": "command", "command": "~/mine.sh"}]}`
	mine := `{"matcher": "resume|clear", "hooks": [{"type": "command", "command": "~/mine.sh"}]}`
	for _, c := range []struct {
		name          string
		before, after string // the SessionStart entries, empty for none
		changes       int
	}{
		{"no entry", "", fork, 1},
		{"walkie's entry with the old matcher", old, fork, 1},
		{"walkie's entry with a matcher of the user's own", resumeEntry("resume|clear|compact"), resumeEntry("resume|clear|compact"), 0},
		{"walkie's entry from before clear", resumeEntry("resume"), resumeEntry("resume"), 0},
		{"walkie's hook beside another in one entry", mixed, mixed, 0},
		{"another tool's entry with the old matcher", mine + ", " + fork, mine + ", " + fork, 0},
		{"two entries that run walkie's hook", old + ", " + old, fork + ", " + fork, 2},
	} {
		t.Run(c.name, func(t *testing.T) {
			home := t.TempDir()
			path := filepath.Join(home, ".claude", "settings.json")
			wiringtest.WriteSettings(t, home, ".claude/settings.json", settingsWith(t, c.before))
			if n := changesFor(home, path); n != c.changes {
				t.Fatalf("install counts %d changes, want %d", n, c.changes)
			}
			// An entry walkie wrote counts as wired whatever its matcher, so doctor and the lines
			// after a no stay as they were.
			if missing := len(MissingWiring(home, []string{"Claude Code"})) != 0; missing != (c.before == "") {
				t.Fatalf("missing wiring %v, want %v", missing, c.before == "")
			}
			got, err := WriteHookWiring(home, path, claudeRows(), nil, time.Now())
			want := settingsWith(t, c.after)
			if body := wiringtest.ReadTextOrEmpty(t, path); err != nil || got.Changes != c.changes || body != want {
				t.Fatalf("changes %d (%v), want %d; settings =\n%s\nwant\n%s", got.Changes, err, c.changes, body, want)
			}
			if c.changes == 0 && got.Backup != "" {
				t.Fatalf("a file with nothing to change got a backup %s", got.Backup)
			}
			// A second run has nothing left to do.
			again, err := WriteHookWiring(home, path, claudeRows(), nil, time.Now())
			if err != nil || again.Changes != 0 || changesFor(home, path) != 0 || wiringtest.ReadTextOrEmpty(t, path) != want {
				t.Fatalf("a second run made %d changes (%v):\n%s", again.Changes, err, wiringtest.ReadTextOrEmpty(t, path))
			}
		})
	}
}

// A settings file walkie cannot parse is left alone, as before, even with the old matcher in it.
func TestWiringLeavesAnUnparsedFileWithTheOldMatcher(t *testing.T) {
	home := t.TempDir()
	path := filepath.Join(home, ".claude", "settings.json")
	old := strings.TrimSuffix(settingsWith(t, resumeEntry("resume|clear")), "\n}\n") + ",\n}\n"
	wiringtest.WriteSettings(t, home, ".claude/settings.json", old)
	if changes := Changes(home, []string{"Claude Code"}); len(changes) != 1 || changes[0].Reason == "" {
		t.Fatalf("changes %+v, want the one line that says why walkie cannot write it", changes)
	}
	if _, err := WriteHookWiring(home, path, claudeRows(), nil, time.Now()); err == nil || wiringtest.ReadTextOrEmpty(t, path) != old {
		t.Fatalf("err %v, want an error and the file untouched", err)
	}
}

func TestWiringStale(t *testing.T) {
	home := t.TempDir()
	// The ask guard is listed under an event of its own, which still fails once the file is gone.
	wiringtest.WriteSettings(t, home, ".claude/settings.json", `{"hooks": {"Stop": [{"hooks": [{"type": "command", "command": "~/.claude/hooks/walkie-ask-guard.sh"}]}]}}`)
	removed := []string{
		filepath.Join(home, ".claude/skills/walkie/SKILL.md"),
		filepath.Join(home, ".claude/hooks/walkie-ask-guard.sh"),
		filepath.Join(home, ".claude/hooks/walkie-watch-guard.sh"),
	}
	stale := StaleWiring(home, removed)
	if len(stale) != 1 {
		t.Fatalf("stale %+v, want only the ask guard", stale)
	}
	if stale[0].Settings != filepath.Join(home, ".claude/settings.json") || stale[0].Command != "~/.claude/hooks/walkie-ask-guard.sh" {
		t.Fatalf("stale %+v", stale[0])
	}
}

// The permission guard waits up to 600 seconds for a WhatsApp answer, so its entry must give
// it 660, in the block a user pastes and in the settings walkie writes. No other hook gets one.
func TestPermissionGuardWiringCarriesItsTimeout(t *testing.T) {
	for _, c := range []struct{ harness, settings, command string }{
		{"Claude Code", ".claude/settings.json", "~/.claude/hooks/walkie-permission-guard.sh"},
		{"Codex", ".codex/hooks.json", "~/.codex/hooks/walkie-permission-guard.sh"},
	} {
		t.Run(c.harness, func(t *testing.T) {
			home := t.TempDir()
			gaps := MissingWiring(home, []string{c.harness})
			if len(gaps) != 1 {
				t.Fatalf("gaps %+v", gaps)
			}
			var parsed struct {
				Hooks map[string][]struct {
					Matcher *string `json:"matcher"`
					Hooks   []struct {
						Command string `json:"command"`
						Timeout int    `json:"timeout"`
					} `json:"hooks"`
				} `json:"hooks"`
			}
			check := func(where, data string) {
				t.Helper()
				if err := json.Unmarshal([]byte(data), &parsed); err != nil {
					t.Fatalf("%s is not JSON: %v\n%s", where, err, data)
				}
				perm := parsed.Hooks["PermissionRequest"]
				if len(perm) != 1 || perm[0].Matcher != nil || perm[0].Hooks[0].Command != c.command || perm[0].Hooks[0].Timeout != 660 {
					t.Fatalf("%s PermissionRequest entry %+v:\n%s", where, perm, data)
				}
				for event, entries := range parsed.Hooks {
					if event != "PermissionRequest" && entries[0].Hooks[0].Timeout != 0 {
						t.Fatalf("%s gave %s a timeout", where, event)
					}
				}
			}
			check("block", Block(gaps[0]))
			path := filepath.Join(home, c.settings)
			os.MkdirAll(filepath.Dir(path), 0700)
			if _, err := WriteHookWiring(home, path, gaps[0].Rows, nil, time.Now()); err != nil {
				t.Fatal(err)
			}
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			check("written settings", string(data))
		})
	}
}

// A checkout with no release still gets a permission guard file that runs the command.
func TestPermissionGuardStubIsInstalled(t *testing.T) {
	for _, harness := range []string{"Claude Code", "Codex"} {
		found := false
		for _, f := range integrationContent(t.TempDir(), harness) {
			if f.Rel == "hooks/walkie-permission-guard.sh" {
				found = true
				if !strings.Contains(f.Content, "exec walkie permission-guard") {
					t.Fatalf("%s stub %q", harness, f.Content)
				}
			}
		}
		if !found {
			t.Fatalf("%s gets no permission guard file", harness)
		}
	}
}

// The failure hooks tell the user on WhatsApp when a harness stops on an error. Each stub is
// one line that calls the application, and a checkout with no release still gets it.
func TestHarnessEventStubIsInstalled(t *testing.T) {
	for _, c := range []struct{ harness, want string }{
		{"Claude Code", "exec walkie harness-event --harness \"Claude Code\" --from StopFailure\n"},
		{"Codex", "exec walkie harness-event --harness Codex --from PostModelRequest\n"},
	} {
		t.Run(c.harness, func(t *testing.T) {
			found := 0
			for _, f := range integrationContent(t.TempDir(), c.harness) {
				if f.Rel != "hooks/walkie-harness-event.sh" {
					continue
				}
				found++
				if f.Content != "#!/bin/sh\n"+c.want || !f.Missing {
					t.Fatalf("fallback stub %q, missing %v", f.Content, f.Missing)
				}
			}
			if found != 1 {
				t.Fatalf("%s gets %d harness event files, want 1", c.harness, found)
			}
		})
	}
}

// The files the release ships are the same one-liners as the stand-ins, and executable like
// the other hooks, so a harness can run them.
func TestHarnessEventAssetsMatchTheStubs(t *testing.T) {
	for _, c := range []struct{ path, want string }{
		{"../../../integrations/claude/walkie-harness-event.sh", claudeHarnessEventStub},
		{"../../../integrations/codex/walkie-harness-event.sh", codexHarnessEventStub},
	} {
		data, err := os.ReadFile(c.path)
		if err != nil {
			t.Fatal(err)
		}
		if string(data) != c.want {
			t.Fatalf("%s is %q, want %q", c.path, data, c.want)
		}
		info, err := os.Stat(c.path)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm()&0111 == 0 {
			t.Fatalf("%s is not executable: %v", c.path, info.Mode())
		}
	}
}

// Each failure hook gets exactly one settings entry on its own event with no matcher and no
// timeout, next to the user's own hook on that event, and a second pass adds nothing.
func TestFailureHookWiring(t *testing.T) {
	for _, c := range []struct{ harness, settings, event, command string }{
		{"Claude Code", ".claude/settings.json", "StopFailure", "~/.claude/hooks/walkie-harness-event.sh"},
		{"Codex", ".codex/hooks.json", "PostModelRequest", "~/.codex/hooks/walkie-harness-event.sh"},
	} {
		t.Run(c.harness, func(t *testing.T) {
			home := t.TempDir()
			mine := `{"hooks": {"` + c.event + `": [{"hooks": [{"type": "command", "command": "~/mine.sh"}]}]}}`
			wiringtest.WriteSettings(t, home, c.settings, mine)
			path := filepath.Join(home, c.settings)

			var rows []Row
			for _, gap := range MissingWiring(home, []string{c.harness}) {
				for _, r := range gap.Rows {
					if r.Event == c.event {
						rows = append(rows, r)
					}
				}
			}
			if len(rows) != 1 || rows[0].command() != c.command || rows[0].Matcher != "" || rows[0].timeout() != 0 {
				t.Fatalf("rows %+v, want one on %s running %s", rows, c.event, c.command)
			}
			got, err := WriteHookWiring(home, path, rows, nil, time.Now())
			if err != nil {
				t.Fatal(err)
			}
			if got.Changes != 1 || got.Backup == "" {
				t.Fatalf("result %+v, want one change and a backup", got)
			}
			backup, err := os.ReadFile(got.Backup)
			if err != nil || string(backup) != mine {
				t.Fatalf("backup %q (%v), want the old bytes", backup, err)
			}
			var parsed struct {
				Hooks map[string][]struct {
					Matcher *string `json:"matcher"`
					Hooks   []struct {
						Command string `json:"command"`
						Timeout int    `json:"timeout"`
					} `json:"hooks"`
				} `json:"hooks"`
			}
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(data, &parsed); err != nil {
				t.Fatalf("settings are not JSON: %v\n%s", err, data)
			}
			entries := parsed.Hooks[c.event]
			if len(entries) != 2 || entries[0].Hooks[0].Command != "~/mine.sh" ||
				entries[1].Matcher != nil || entries[1].Hooks[0].Command != c.command || entries[1].Hooks[0].Timeout != 0 {
				t.Fatalf("%s entries %+v:\n%s", c.event, entries, data)
			}
			for _, gap := range MissingWiring(home, []string{c.harness}) {
				for _, r := range gap.Rows {
					if r.Event == c.event {
						t.Fatalf("%s still missing after the write", r.Hook)
					}
				}
			}
			again, err := WriteHookWiring(home, path, rows, nil, time.Now())
			if err != nil {
				t.Fatal(err)
			}
			if again.Changes != 0 {
				t.Fatalf("a second write made %d changes", again.Changes)
			}
			after, _ := os.ReadFile(path)
			if string(after) != string(data) {
				t.Fatalf("a second write changed the file:\n%s", after)
			}
		})
	}
}

// The skill-seen hook reaches Claude Code only, from the release or from its one-line stand-in,
// and the release file is executable so Claude Code can run it.
func TestSkillSeenHookIsInstalledForClaudeCodeOnly(t *testing.T) {
	home := wiringtest.HarnessHome(t, ".claude")
	if _, _, err := InstallIntegrations(home, []string{"Claude Code"}); err != nil {
		t.Fatalf("install: %v", err)
	}
	if got := wiringtest.ReadTextOrEmpty(t, filepath.Join(home, ".claude", "hooks", "walkie-skill-seen.sh")); got != skillSeenStub {
		t.Fatalf("installed hook %q, want the skill-seen stub", got)
	}
	for _, harness := range []string{"Codex", "omp", "pi", "OpenCode"} {
		for _, f := range integrationContent(t.TempDir(), harness) {
			if strings.Contains(f.Rel, "skill-seen") {
				t.Fatalf("%s gets %s", harness, f.Rel)
			}
		}
	}
	const asset = "../../../integrations/claude/walkie-skill-seen.sh"
	if info, err := os.Stat(asset); err != nil || info.Mode().Perm()&0111 == 0 {
		t.Fatalf("%s is not executable", asset)
	}
}
