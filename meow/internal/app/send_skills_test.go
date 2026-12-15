package app

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"walkie/internal/clienv"
	"walkie/internal/daemonapi"
	"walkie/internal/statedir"
	"walkie/internal/wire"
)

// TestSendSkillsLine checks which sends name the skills the agent used, and what each one
// leaves in the skills file.
func TestSendSkillsLine(t *testing.T) {
	// A blank line and a quote keep the skills apart from the agent's own words on the phone.
	const line = "\n\n> skills used:\n> `acta:shape`, `acta:slice`"
	const recorded = "acta:shape\nacta:slice\n"
	sent := daemonapi.Response{OK: true, ID: "3EB0AAAA"}
	queued := daemonapi.Response{OK: true, ID: "3EB0AAAA", Status: "queued"}
	maybe := daemonapi.Response{ID: "3EB0BBBB", Error: "no answer from WhatsApp in time; the message may have gone out"}
	failed := daemonapi.Response{Error: "NOT SENT: WhatsApp refused the message"}
	long := strings.Repeat("y", wire.MaxText-len(line)+1)
	cases := []struct {
		name     string
		args     []string
		skills   string
		answer   daemonapi.Response
		wantText string
		wantFile string
	}{
		{"done names the skills and empties the file", []string{"--done", "all done"}, recorded, sent, "all done" + line, ""},
		{"ask names the skills and empties the file", []string{"--ask", "which one?"}, recorded, sent, "which one?" + line, ""},
		{"no skills recorded adds no line", []string{"--done", "all done"}, "", sent, "all done", ""},
		{"a plain send adds no line and keeps the file", []string{"still working"}, recorded, sent, "still working", recorded},
		// A prompt in the middle of the work closes no order, so it is not the answer.
		{"ask with keep-thinking adds no line and keeps the file", []string{"--ask", "--keep-thinking", "allow it?"}, recorded, sent, "allow it?", recorded},
		{"a queued answer empties the file", []string{"--done", "all done"}, recorded, queued, "all done" + line, ""},
		{"an answer that may have gone out empties the file", []string{"--done", "all done"}, recorded, maybe, "all done" + line, ""},
		{"a clear failure keeps the file", []string{"--done", "all done"}, recorded, failed, "all done" + line, recorded},
		{"a text that fits only without the line goes out bare", []string{"--done", long}, recorded, sent, long, recorded},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			noPushEnv(t)
			t.Setenv("WALKIE_HARNESS", "Claude Code")
			var mu sync.Mutex
			var texts []string
			dir := servePlain(t, &plainDaemon{answer: func(r wire.Request) daemonapi.Response {
				if r.Cmd != "send" {
					return daemonapi.Response{OK: true, Status: "linked"}
				}
				mu.Lock()
				// The marker names the harness; the test looks only at the agent's own text.
				texts = append(texts, strings.TrimPrefix(r.Text, "*Claude Code:*\n\n"))
				mu.Unlock()
				return tc.answer
			}})
			d := filepath.Join(dir, "sessions", "1")
			os.MkdirAll(d, 0o700)
			statedir.WriteFile(filepath.Join(d, "group"), "120363000000000001@g.us\n")
			if tc.skills != "" {
				statedir.WriteFile(filepath.Join(d, clienv.SkillsFile), tc.skills)
			}
			runTestCLI(t, dir, append([]string{"send", "1"}, tc.args...)...)
			mu.Lock()
			defer mu.Unlock()
			if len(texts) != 1 || texts[0] != tc.wantText {
				t.Fatalf("sent %q, want one send of %q", texts, tc.wantText)
			}
			if got := statedir.SessionFile(d, clienv.SkillsFile); got != tc.wantFile {
				t.Fatalf("skills file = %q, want %q", got, tc.wantFile)
			}
		})
	}
	// The CLI refuses an empty text, so this case is checked on the function itself.
	t.Run("an answer with no text is the quoted line alone", func(t *testing.T) {
		d := t.TempDir()
		statedir.WriteFile(filepath.Join(d, clienv.SkillsFile), recorded)
		got, names := clienv.WithSkillsLine("", d)
		if got != strings.TrimPrefix(line, "\n\n") || len(names) != 2 {
			t.Fatalf("got %q names %q, want the quoted line alone", got, names)
		}
	})
}
