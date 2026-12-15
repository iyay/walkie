package launcher

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"walkie/internal/wiring"
)

// NewSessionHarnesses are the harnesses whose new conversation walkie can follow, each with its
// check that the harness will report it. Without that report the agent would lose its context
// and the group would stay on the old conversation, so a check that fails types nothing and
// says what to fix. The spike saw no such report for Codex, pi and OpenCode yet.
var NewSessionHarnesses = map[string]func() (bool, string){
	"Claude Code": func() (bool, string) {
		return claudeClearWired(), "/new: ~/.claude/settings.json runs no walkie-resume-hint.sh for SessionStart clear; use matcher resume|clear|fork."
	},
	"OMP": func() (bool, string) {
		return ompNewWired(), "/new: the installed omp extension does not report /new; run walkie install."
	},
}

// ompNewWired says whether the installed omp extension reports a new conversation: it calls
// walkie new-session. The stub a checkout installs, and a file that cannot be read, do not.
func ompNewWired() bool {
	home, err := os.UserHomeDir()
	if err != nil {
		return false
	}
	data, err := os.ReadFile(filepath.Join(home, ".omp", "agent", "extensions", "walkie.ts"))
	return err == nil && strings.Contains(string(data), `"new-session"`)
}

// claudeClearWired says whether Claude Code runs the walkie resume hint on a SessionStart with
// source clear, the event that reports /new. A settings file that cannot be read counts as not
// wired.
func claudeClearWired() bool {
	home, err := os.UserHomeDir()
	if err != nil {
		return false
	}
	data, err := os.ReadFile(filepath.Join(home, ".claude", "settings.json"))
	if err != nil {
		return false
	}
	var settings struct {
		Hooks map[string][]struct {
			Matcher string `json:"matcher"`
			Hooks   []struct {
				Command string `json:"command"`
			} `json:"hooks"`
		} `json:"hooks"`
	}
	if json.Unmarshal(data, &settings) != nil {
		return false
	}
	hint := filepath.Join(home, ".claude", "hooks", "walkie-resume-hint.sh")
	for _, entry := range settings.Hooks["SessionStart"] {
		if !matcherTakes(entry.Matcher, "clear") {
			continue
		}
		for _, h := range entry.Hooks {
			if wiring.ExpandHome(home, h.Command) == hint {
				return true
			}
		}
	}
	return false
}

// plainMatcher is a matcher Claude Code reads as a list of exact names joined by |.
var plainMatcher = regexp.MustCompile(`^[A-Za-z0-9_|]+$`)

// matcherTakes says whether a Claude Code hook matcher runs for this source, read the way
// Claude Code reads it: empty or * runs for every source, letters, digits, _ and | are a list
// of exact names, and anything else is a regexp that may match any part of the source. One that
// does not compile never runs.
func matcherTakes(matcher, source string) bool {
	if matcher == "" || matcher == "*" {
		return true
	}
	if plainMatcher.MatchString(matcher) {
		for _, name := range strings.Split(matcher, "|") {
			if name == source {
				return true
			}
		}
		return false
	}
	ok, err := regexp.MatchString(matcher, source)
	return err == nil && ok
}
