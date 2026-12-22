package harnesskit

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const effortTestID = "a1b2c3d4-aaaa-4bbb-8ccc-dddddddddddd"

// effortFiles is where each harness keeps the record of effortTestID, under the test home. The
// Codex home is the folder codex in it.
var effortFiles = map[string]string{
	"Claude Code": ".claude/projects/-work-app/" + effortTestID + ".jsonl",
	"Codex":       "codex/sessions/2026/12/23/rollout-2026-12-23T04-00-00-" + effortTestID + ".jsonl",
	"OMP":         ".omp/agent/sessions/--work-app--/2026-12-23_" + effortTestID + ".jsonl",
	"pi":          ".pi/agent/sessions/--work-app--/2026-12-23_" + effortTestID + ".jsonl",
}

// effortLines is how each harness writes one effort in its record.
var effortLines = map[string]func(string) string{
	"Claude Code": func(e string) string {
		return `{"type":"assistant","isSidechain":false,"effort":"` + e + `","message":{"model":"claude-opus-5-6"}}` + "\n"
	},
	"Codex": func(e string) string {
		return `{"type":"turn_context","payload":{"model":"gpt-6.1-sol","effort":"` + e + `"}}` + "\n"
	},
	"OMP": func(e string) string {
		return `{"type":"thinking_level_change","thinkingLevel":"` + e + `","configured":null}` + "\n"
	},
	"pi": func(e string) string {
		return `{"type":"thinking_level_change","thinkingLevel":"` + e + `"}` + "\n"
	},
}

// saveEffortRecord writes a harness's record under a fresh home and gives that home.
func saveEffortRecord(t *testing.T, harness, text string) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	path := filepath.Join(home, effortFiles[harness])
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0600); err != nil {
		t.Fatal(err)
	}
	return home
}

func TestRunningEffort(t *testing.T) {
	for harness, line := range effortLines {
		for _, tc := range []struct{ name, text, want string }{
			{"the last of two wins", line("low") + line("xhigh"), "xhigh"},
			{"no effort in it", `{"type":"user","message":"the effort is \"high\""}` + "\n", ""},
			{"a word no harness takes", line("low") + line("*huge*"), ""},
			{"a broken line is passed over", line("high") + strings.Replace(line("low"), "}", "", 1), "high"},
			{"a line still being written waits", line("high") + strings.TrimSuffix(line("low"), "\n"), "high"},
		} {
			t.Run(harness+": "+tc.name, func(t *testing.T) {
				home := saveEffortRecord(t, harness, tc.text)
				if got := RunningEffort(harness, effortTestID, filepath.Join(home, "codex")); got != tc.want {
					t.Fatalf("effort %q, want %q", got, tc.want)
				}
			})
		}
		// An id that is no id must not turn into a search that finds another conversation.
		for _, id := range []string{"", "*", "../-work-app/" + effortTestID, effortTestID + "x"} {
			t.Run(harness+": the id "+id, func(t *testing.T) {
				home := saveEffortRecord(t, harness, line("high"))
				if got := RunningEffort(harness, id, filepath.Join(home, "codex")); got != "" {
					t.Fatalf("effort %q, want none", got)
				}
			})
		}
	}

	t.Run("a Claude Code subagent does not speak for the session", func(t *testing.T) {
		line := effortLines["Claude Code"]
		saveEffortRecord(t, "Claude Code", line("high")+strings.Replace(line("low"), `"isSidechain":false`, `"isSidechain":true`, 1))
		if got := RunningEffort("Claude Code", effortTestID, ""); got != "high" {
			t.Fatalf("effort %q, want high", got)
		}
	})

	t.Run("a Codex turn with no effort ends the one before", func(t *testing.T) {
		home := saveEffortRecord(t, "Codex", effortLines["Codex"]("high")+`{"type":"turn_context","payload":{"model":"gpt-6.1-sol"}}`+"\n")
		if got := RunningEffort("Codex", effortTestID, filepath.Join(home, "codex")); got != "" {
			t.Fatalf("effort %q, want none", got)
		}
	})

	t.Run("no Codex home reads nothing from the folder walkie runs in", func(t *testing.T) {
		home := saveEffortRecord(t, "Codex", effortLines["Codex"]("high"))
		t.Chdir(filepath.Join(home, "codex"))
		if got := RunningEffort("Codex", effortTestID, ""); got != "" {
			t.Fatalf("effort %q, want none", got)
		}
	})

	old := OpenCodeModelFor
	t.Cleanup(func() { OpenCodeModelFor = old })
	for _, tc := range []struct {
		name, model string
		err         error
		want        string
	}{
		{"a variant", "beam-free · max", nil, "max"},
		{"no variant", "beam-free", nil, ""},
		{"no service", "", errors.New("no service"), ""},
	} {
		t.Run("OpenCode: "+tc.name, func(t *testing.T) {
			OpenCodeModelFor = func(string) (string, error) { return tc.model, tc.err }
			if got := RunningEffort("OpenCode", "ses_abc123", ""); got != tc.want {
				t.Fatalf("effort %q, want %q", got, tc.want)
			}
		})
	}
}

// Whatever bytes a harness left in its record, the effort is one walkie knows or none.
func FuzzRunningEffort(f *testing.F) {
	for _, line := range effortLines {
		f.Add([]byte(line("high")))
		f.Add([]byte(line("*huge*") + line("low")[:20]))
	}
	f.Add([]byte(`{"type":"turn_context","payload":null}` + "\n"))
	f.Fuzz(func(t *testing.T, data []byte) {
		for harness := range effortFiles {
			home := saveEffortRecord(t, harness, string(data))
			if got := RunningEffort(harness, effortTestID, filepath.Join(home, "codex")); got != "" && !slices.Contains(EffortWords, got) {
				t.Fatalf("%s: read an effort walkie does not know: %q", harness, got)
			}
		}
	})
}
