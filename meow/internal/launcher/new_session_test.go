package launcher

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

func TestNewSessionHarnessesAnswerFromTheirSettings(t *testing.T) {
	const claudeSettings = ".claude/settings.json"
	const ompExtension = ".omp/agent/extensions/walkie.ts"
	hook := func(matcher string) string {
		return `{"hooks":{"SessionStart":[{"matcher":"` + matcher + `","hooks":[{"type":"command","command":"~/.claude/hooks/walkie-resume-hint.sh"}]}]}}`
	}
	cases := []struct {
		name, harness, file, body string
		ready                     bool
	}{
		{"claude with no settings file", "Claude Code", "", "", false},
		{"claude runs the hint on clear", "Claude Code", claudeSettings, hook("resume|clear"), true},
		{"claude runs the hint on every source", "Claude Code", claudeSettings, hook(""), true},
		{"claude runs the hint on resume only", "Claude Code", claudeSettings, hook("resume"), false},
		{"claude settings that do not parse", "Claude Code", claudeSettings, "{", false},
		{"omp with no extension", "OMP", "", "", false},
		{"omp extension that reports new", "OMP", ompExtension, `run(["walkie", "new-session"])`, true},
		{"omp stub extension", "OMP", ompExtension, "// stub", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("HOME", home)
			if c.file != "" {
				path := filepath.Join(home, c.file)
				if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(c.body), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			check, ok := NewSessionHarnesses[c.harness]
			if !ok {
				t.Fatalf("no check for %q", c.harness)
			}
			ready, fix := check()
			if ready != c.ready {
				t.Fatalf("ready = %v, want %v", ready, c.ready)
			}
			if !strings.HasPrefix(fix, "/new: ") {
				t.Fatalf("fix text = %q, want one that starts with /new: ", fix)
			}
		})
	}

	// Only these two harnesses report a new conversation, so /new must not be offered to others.
	var names []string
	for name := range NewSessionHarnesses {
		names = append(names, name)
	}
	sort.Strings(names)
	if strings.Join(names, ",") != "Claude Code,OMP" {
		t.Fatalf("harnesses = %v, want Claude Code and OMP", names)
	}
}
