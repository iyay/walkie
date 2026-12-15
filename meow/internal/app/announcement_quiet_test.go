package app

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"walkie/internal/statedir"
	"walkie/internal/wire"
)

func nameSession(t *testing.T, dir string, n int, name string) {
	t.Helper()
	if err := statedir.WriteFile(filepath.Join(statedir.SessionDir(dir, n), "name"), name+"\n"); err != nil {
		t.Fatal(err)
	}
}

// An agent's send puts no line about itself in the Announcement. The Communities list did not
// show such lines, so walkie stopped sending them.
func TestAgentSendLeavesAnnouncementQuiet(t *testing.T) {
	const worker = "120363000000000002@g.us"
	const announce = "120363000000000003@g.us"
	cases := []struct {
		name  string
		parts map[string]string
		file  bool
	}{
		{"done", map[string]string{"close": "done"}, false},
		{"question", map[string]string{"ask": "1"}, false},
		{"blocker", map[string]string{"blocker": "1"}, false},
		{"plain", map[string]string{}, false},
		{"start", map[string]string{"start": "1"}, false},
		{"file", nil, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, wa, dir, _ := announcementRig(t)
			nameSession(t, dir, 1, "okeanos")
			r := wire.Request{Cmd: "send", To: worker, Text: "*#1 okeanos:*\n\nUdah beres.", Parts: map[string]string{"progress": "move"}}
			for k, v := range tc.parts {
				r.Parts[k] = v
			}
			want := "text " + worker + " "
			if tc.file {
				doc := filepath.Join(dir, "note.md")
				if err := os.WriteFile(doc, []byte("x"), 0o600); err != nil {
					t.Fatal(err)
				}
				r = wire.Request{Cmd: "senddoc", To: worker, File: doc}
				want = "doc " + worker + " "
			}
			resp := s.handle(r)
			// The real connection runs this after it answers the agent, so run it here too.
			if resp.AfterAnswer != nil {
				resp.AfterAnswer()
			}
			if !resp.OK || resp.Status != "" {
				t.Fatalf("send: %+v", resp)
			}
			wa.mu.Lock()
			defer wa.mu.Unlock()
			reached := false
			for _, line := range wa.sent {
				if strings.HasPrefix(line, "text "+announce+" ") {
					t.Fatalf("the Announcement got a line: %q", line)
				}
				reached = reached || strings.HasPrefix(line, want)
			}
			if !reached {
				t.Fatalf("the worker group did not get the send: %q", wa.sent)
			}
		})
	}
}
