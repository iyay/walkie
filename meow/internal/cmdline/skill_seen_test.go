package cmdline

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"walkie/internal/clienv"
	"walkie/internal/statedir"
)

// skillHook is the PreToolUse input Claude Code sends when its agent loads a skill.
func skillHook(sessionID, skill string) string {
	return `{"session_id":"` + sessionID + `","hook_event_name":"PreToolUse","tool_name":"Skill","tool_input":{"skill":"` + skill + `"}}`
}

func runSkillSeen(t *testing.T, dir, payload string) (int, string, string) {
	t.Helper()
	t.Setenv("WALKIE_STATE", dir)
	var out, errOut strings.Builder
	code := RunCLI(context.Background(), []string{"skill-seen"}, strings.NewReader(payload), &out, &errOut)
	return code, out.String(), errOut.String()
}

// skillSeenRig is a state folder with session 1 bound to the Claude Code conversation claude-1.
func skillSeenRig(t *testing.T) (string, string) {
	t.Helper()
	dir := t.TempDir()
	d := statedir.SessionDir(dir, 1)
	if err := os.MkdirAll(d, 0o700); err != nil {
		t.Fatal(err)
	}
	statedir.WriteFile(filepath.Join(d, "harness-id"), "claude-1\n")
	return dir, d
}

func TestSkillSeen(t *testing.T) {
	cases := []struct {
		name     string
		payloads []string
		readOnly bool
		want     string
	}{
		{"a skill load is recorded", []string{skillHook("claude-1", "acta:shape")}, false, "acta:shape\n"},
		// A subagent's Skill call carries the parent's session_id, so it lands in the same file.
		{"two skills keep first-use order and no repeats", []string{
			skillHook("claude-1", "acta:shape"), skillHook("claude-1", "acta:slice"), skillHook("claude-1", "acta:shape"),
		}, false, "acta:shape\nacta:slice\n"},
		{"walkie itself is skipped", []string{skillHook("claude-1", "walkie"), skillHook("claude-1", "walkie:x")}, false, ""},
		{"bad JSON", []string{`{"session_id":`}, false, ""},
		{"no skill name", []string{`{"session_id":"claude-1","tool_name":"Skill","tool_input":{}}`}, false, ""},
		{"a name with a line break", []string{skillHook("claude-1", `a\nb`)}, false, ""},
		{"no bound session", []string{skillHook("claude-other", "acta:shape")}, false, ""},
		{"the folder cannot be written", []string{skillHook("claude-1", "acta:shape")}, true, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir, d := skillSeenRig(t)
			if tc.readOnly {
				os.Chmod(d, 0o500)
				t.Cleanup(func() { os.Chmod(d, 0o700) })
			}
			for _, p := range tc.payloads {
				code, out, errOut := runSkillSeen(t, dir, p)
				if code != 0 || out != "" || errOut != "" {
					t.Fatalf("skill-seen = %d, stdout %q, stderr %q; want 0 and no output", code, out, errOut)
				}
			}
			if got := statedir.SessionFile(d, clienv.SkillsFile); got != tc.want {
				t.Fatalf("skills file = %q, want %q", got, tc.want)
			}
		})
	}
}

// A send takes away only the names it carried, so a skill the hook wrote while the send waited
// still shows on the next answer.
func TestTakeSkillsKeepsNamesAddedAfterTheRead(t *testing.T) {
	dir, d := skillSeenRig(t)
	runSkillSeen(t, dir, skillHook("claude-1", "acta:shape"))
	read := clienv.ReadSkills(d)
	runSkillSeen(t, dir, skillHook("claude-1", "acta:slice"))
	clienv.TakeSkills(d, read)
	if got := statedir.SessionFile(d, clienv.SkillsFile); got != "acta:slice\n" {
		t.Fatalf("skills file = %q, want only the name added after the read", got)
	}
}
