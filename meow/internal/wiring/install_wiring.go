package wiring

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// A hook file does nothing until the harness settings list it. Those settings belong to the
// user, so walkie writes them only after the user says yes, and prints what to add for any
// file it does not write.

// Row is one walkie hook and the settings entry that makes its harness run it.
type Row struct {
	Harness string
	// Hook and SettingsRel are relative to the home folder.
	Hook        string
	SettingsRel string
	Event       string
	// Matcher is empty for an event that takes none.
	Matcher string
}

// Table is every hook walkie installs that needs a settings entry.
var Table = []Row{
	{"Claude Code", ".claude/hooks/walkie-ask-guard.sh", ".claude/settings.json", "PreToolUse", "AskUserQuestion"},
	{"Claude Code", ".claude/hooks/walkie-watch-guard.sh", ".claude/settings.json", "Stop", ""},
	{"Claude Code", ".claude/hooks/walkie-resume-hint.sh", ".claude/settings.json", "SessionStart", "resume|clear|fork"},
	{"Claude Code", ".claude/hooks/walkie-channel-hint.sh", ".claude/settings.json", "UserPromptSubmit", ""},
	{"Codex", ".codex/hooks/walkie-ask-guard.sh", ".codex/hooks.json", "PreToolUse", "^request_user_input$"},
	{"Claude Code", ".claude/hooks/walkie-permission-guard.sh", ".claude/settings.json", "PermissionRequest", ""},
	{"Codex", ".codex/hooks/walkie-permission-guard.sh", ".codex/hooks.json", "PermissionRequest", ""},
	{"Claude Code", ".claude/hooks/walkie-harness-event.sh", ".claude/settings.json", "StopFailure", ""},
	{"Codex", ".codex/hooks/walkie-harness-event.sh", ".codex/hooks.json", "PostModelRequest", ""},
	// The same watch-guard script, on the event before each tool call. It only reminds mid-turn.
	{"Claude Code", ".claude/hooks/walkie-watch-guard.sh", ".claude/settings.json", "PreToolUse", ""},
	// Notes each skill the agent loads, so the next closing answer on WhatsApp can name it.
	{"Claude Code", ".claude/hooks/walkie-skill-seen.sh", ".claude/settings.json", "PreToolUse", "Skill"},
}

// isWiringHook says whether path is the file of a hook in Table.
func isWiringHook(home, path string) bool {
	for _, row := range Table {
		if filepath.Join(home, row.Hook) == path {
			return true
		}
	}
	return false
}

// timeout is the seconds a hook may run, or 0 to keep the harness default. Only the
// permission guard needs more: it waits up to 600 seconds for a WhatsApp answer, and both
// Claude Code and Codex honor 660 (wiki: permission-request-hook).
func (r Row) timeout() int {
	if r.Event == "PermissionRequest" {
		return 660
	}
	return 0
}

// oldMatcher is the matcher an earlier walkie wrote for this row, or "" when it never had
// another. Before Claude Code could fork a conversation, the resume hint ran for resume and
// clear only.
func (r Row) oldMatcher() string {
	if r.Event == "SessionStart" {
		return "resume|clear"
	}
	return ""
}

// command is how the settings entry names the hook, the same short form the README uses.
func (r Row) command() string {
	return "~/" + r.Hook
}

// wiringGap is one settings file and the walkie hooks it does not list yet.
type wiringGap struct {
	Settings string // absolute path
	// Reason says why the file could not be read; it is empty for a file that is missing.
	Reason string
	Rows   []Row
}

// wiringStale is a settings entry that still runs a hook file walkie just removed.
type wiringStale struct {
	Settings string // absolute path
	Command  string
}

// hookSettings is the part of a harness settings file that lists hooks.
type hookSettings struct {
	Hooks map[string][]struct {
		Hooks []struct {
			Command string `json:"command"`
		} `json:"hooks"`
	} `json:"hooks"`
}

// readHookCommands reads one settings file and returns its hook commands by event, each
// with a leading ~/ turned into the home folder. A missing file has no commands and no
// reason; a file that cannot be read or parsed has a reason.
func readHookCommands(home, path string) (map[string][]string, string) {
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, ""
	}
	if err != nil {
		return nil, fmt.Sprintf("it could not be read: %v", err)
	}
	var settings hookSettings
	if err := json.Unmarshal(data, &settings); err != nil {
		return nil, fmt.Sprintf("it is not valid hook settings: %v", err)
	}
	byEvent := map[string][]string{}
	for event, entries := range settings.Hooks {
		for _, entry := range entries {
			for _, h := range entry.Hooks {
				byEvent[event] = append(byEvent[event], ExpandHome(home, h.Command))
			}
		}
	}
	return byEvent, ""
}

// ExpandHome turns a leading ~/ into the home folder, so both ways of writing a path match.
func ExpandHome(home, command string) string {
	command = strings.TrimSpace(command)
	if rest, ok := strings.CutPrefix(command, "~/"); ok {
		return filepath.Join(home, rest)
	}
	return filepath.Clean(command)
}

// MissingWiring is the walkie hooks of the given harnesses that their settings do not run
// yet, one gap per settings file, in table order. The matcher is not compared, so a user's
// own matcher still counts as wired.
func MissingWiring(home string, harnesses []string) []wiringGap {
	selected := map[string]bool{}
	for _, h := range harnesses {
		selected[h] = true
	}
	var gaps []wiringGap
	read := map[string]bool{}
	for _, row := range Table {
		if !selected[row.Harness] || read[row.SettingsRel] {
			continue
		}
		read[row.SettingsRel] = true
		path := filepath.Join(home, row.SettingsRel)
		byEvent, reason := readHookCommands(home, path)
		if isSymlink(path) {
			reason = SymlinkReason
		}
		gap := wiringGap{Settings: path, Reason: reason}
		for _, r := range Table {
			if r.SettingsRel != row.SettingsRel {
				continue
			}
			if !containsPath(byEvent[r.Event], filepath.Join(home, r.Hook)) {
				gap.Rows = append(gap.Rows, r)
			}
		}
		if len(gap.Rows) > 0 {
			gaps = append(gaps, gap)
		}
	}
	return gaps
}

// isSymlink says whether path is a link.
func isSymlink(path string) bool {
	info, err := os.Lstat(path)
	return err == nil && info.Mode()&os.ModeSymlink != 0
}

// wiringChange is one settings file the install would change.
type wiringChange struct {
	Settings string // absolute path
	// Reason says why walkie cannot write the file; the user then gets the snippet.
	Reason string
	Count  int
	// Exists is false for a file the write would create.
	Exists bool
}

// Changes is each settings file the install would change, in table order: the walkie
// hooks it lacks, plus the entries that run a hook file the install will take out. It only
// reads, so the Review can show it before anything is applied.
func Changes(home string, harnesses []string) []wiringChange {
	var changes []wiringChange
	index := map[string]int{}
	for _, gap := range MissingWiring(home, harnesses) {
		index[gap.Settings] = len(changes)
		changes = append(changes, wiringChange{Settings: gap.Settings, Reason: gap.Reason, Count: len(gap.Rows)})
	}
	// MissingWiring counts an entry with an old matcher as wired, but the write still changes it.
	for _, row := range Table {
		if !slices.Contains(harnesses, row.Harness) {
			continue
		}
		path := filepath.Join(home, row.SettingsRel)
		n := oldMatcherCount(home, path, row)
		if n == 0 {
			continue
		}
		i, ok := index[path]
		if !ok {
			i = len(changes)
			index[path] = i
			changes = append(changes, wiringChange{Settings: path})
		}
		changes[i].Count += n
	}
	for _, s := range StaleWiring(home, plannedRemovals(home, harnesses)) {
		i, ok := index[s.Settings]
		if !ok {
			if isSymlink(s.Settings) {
				// walkie does not write through a link; the remove line after the install says what to do.
				continue
			}
			i = len(changes)
			index[s.Settings] = i
			changes = append(changes, wiringChange{Settings: s.Settings})
		}
		changes[i].Count++
	}
	for i := range changes {
		_, err := os.Lstat(changes[i].Settings)
		changes[i].Exists = err == nil
	}
	return changes
}

// oldMatcherCount is how many entries of walkie's own the write would give the row's matcher
// in the settings file at path. It runs the write's own step on a copy read from disk, so the
// count and the write agree. A file the write would leave alone counts none.
func oldMatcherCount(home, path string, row Row) int {
	// Most rows never had another matcher, so their file is not read at all.
	if row.oldMatcher() == "" || isSymlink(path) {
		return 0
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return 0
	}
	root, err := decodeHookSettings(data)
	if err != nil {
		return 0
	}
	hooks, _ := root.vals["hooks"].(*jsonObject)
	if hooks == nil {
		return 0
	}
	return updateOldMatchers(home, hooks, []Row{row})
}

// plannedRemovals is the files removeIntegrations would take out for this selection, found
// by the same rule without touching anything: walkie's record has the file, no selected
// harness owns it, and nobody edited it.
func plannedRemovals(home string, harnesses []string) []string {
	manifest, err := ReadIntegrationManifest(home)
	if err != nil {
		return nil
	}
	var out []string
	for path, entry := range manifest.Files {
		owned := false
		for _, h := range entry.Harnesses {
			owned = owned || slices.Contains(harnesses, h)
		}
		if owned {
			continue
		}
		if data, err := os.ReadFile(path); err == nil && DigestOf(string(data)) != entry.Digest {
			continue
		}
		out = append(out, path)
	}
	return out
}

// ChangeCount says how many changes, as the wizard prints it.
func ChangeCount(n int) string {
	if n == 1 {
		return "1 change"
	}
	return fmt.Sprintf("%d changes", n)
}

// containsPath says whether path is one of the commands.
func containsPath(commands []string, path string) bool {
	for _, c := range commands {
		if c == path {
			return true
		}
	}
	return false
}

// wiringEntry and wiringCommand are the shape the harnesses read, in the order they show it.
type wiringEntry struct {
	Matcher string          `json:"matcher,omitempty"`
	Hooks   []wiringCommand `json:"hooks"`
}

type wiringCommand struct {
	Type    string `json:"type"`
	Command string `json:"command"`
	Timeout int    `json:"timeout,omitempty"`
}

// Block is the JSON a user merges into one settings file: only the missing hooks.
func Block(gap wiringGap) string {
	events := map[string][]wiringEntry{}
	for _, r := range gap.Rows {
		events[r.Event] = append(events[r.Event], wiringEntry{Matcher: r.Matcher, Hooks: []wiringCommand{{Type: "command", Command: r.command(), Timeout: r.timeout()}}})
	}
	data, err := json.MarshalIndent(map[string]any{"hooks": events}, "", "  ")
	if err != nil {
		// Only fixed strings go in, so this cannot fail.
		panic(err)
	}
	return string(data)
}

// StaleWiring is the settings entries that still run a hook file in removed. Only removed
// paths that match a row are checked, and any event counts, because an entry under the
// wrong event fails as well once the file is gone. A file that cannot be read says nothing.
func StaleWiring(home string, removed []string) []wiringStale {
	gone := map[string]bool{}
	for _, p := range removed {
		gone[p] = true
	}
	var stale []wiringStale
	for _, row := range Table {
		hook := filepath.Join(home, row.Hook)
		if !gone[hook] {
			continue
		}
		path := filepath.Join(home, row.SettingsRel)
		byEvent, _ := readHookCommands(home, path)
		for _, commands := range byEvent {
			if containsPath(commands, hook) {
				stale = append(stale, wiringStale{Settings: path, Command: row.command()})
				break
			}
		}
	}
	return stale
}
