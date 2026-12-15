package app

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"walkie/internal/statedir"
	"walkie/internal/wire"
	"walkie/internal/workspaces"
)

// contextRig is a live session group whose agent has a Claude Code transcript under a fake home.
func contextRig(t *testing.T, harness string, lines ...string) (*server, *fakeWA, string, string) {
	t.Helper()
	s, wa, dir, g := helpRig(t, harness)
	home := t.TempDir()
	t.Setenv("HOME", home)
	d := statedir.SessionDir(dir, 1)
	for name, v := range map[string]string{"harness-id": "abc-123\n", "model": "Opus 5.5 · low\n"} {
		if err := statedir.WriteFile(filepath.Join(d, name), v); err != nil {
			t.Fatal(err)
		}
	}
	project := filepath.Join(home, ".claude", "projects", "-Users-x-proj")
	if err := os.MkdirAll(project, 0o700); err != nil {
		t.Fatal(err)
	}
	writeLines(t, filepath.Join(project, "abc-123.jsonl"), lines...)
	return s, wa, dir, g
}

func TestContextWord(t *testing.T) {
	cases := []struct {
		name    string
		harness string
		lines   []string
		msg     wire.InMsg
		paused  bool
		want    string // "" means the message goes on to the agent
	}{
		{name: "usage with its window", harness: "Claude Code", lines: []string{usageLine(1, 100000, 1822)},
			msg: wire.InMsg{Text: "/context"}, want: "Context: 102k / 200k (50%) · Opus 5.5 · low"},
		{name: "any case and outer spaces", harness: "Claude Code", lines: []string{usageLine(1, 100000, 1822)},
			msg: wire.InMsg{Text: "  /CONTEXT "}, want: "Context: 102k / 200k (50%)"},
		{name: "last compact is named", harness: "Claude Code",
			lines: []string{boundaryLine("2026-12-01T11:00:00Z", 150000), usageLine(0, 20000, 0)},
			msg:   wire.InMsg{Text: "/context"}, want: "· last compact 1 Dec"},
		{name: "right after a compact", harness: "Claude Code",
			lines: []string{usageLine(0, 150000, 0), boundaryLine("2026-12-01T11:00:00Z", 380000)},
			msg:   wire.InMsg{Text: "/context"}, want: "Context: just compacted from 380k; the new size shows after the next turn · Opus 5.5 · low"},
		{name: "a paused session still answers", harness: "Claude Code", lines: []string{usageLine(1, 100000, 1822)},
			msg: wire.InMsg{Text: "/context"}, paused: true, want: "Context: 102k / 200k (50%)"},
		{name: "a reader error is one line", harness: "Codex",
			msg: wire.InMsg{Text: "/context"}, want: "/context: context is not yet for Codex"},
		{name: "the plain word is an order", harness: "Claude Code", msg: wire.InMsg{Text: "context"}},
		{name: "a longer text is an order", harness: "Claude Code", msg: wire.InMsg{Text: "/context please"}},
		{name: "a swipe-reply is an order", harness: "Claude Code", msg: wire.InMsg{Text: "/context", Quoted: "q"}},
		{name: "a forward is an order", harness: "Claude Code", msg: wire.InMsg{Text: "/context", Forwarded: true}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s, wa, dir, g := contextRig(t, c.harness, c.lines...)
			if c.paused {
				if err := os.WriteFile(filepath.Join(dir, "sessions", "1", "stop"), nil, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			m := c.msg
			m.Chat, m.ID = g, "c"
			s.onMessage(m)
			if c.want == "" {
				if len(wa.sent) != 0 {
					t.Fatalf("answered %q, want it passed on", wa.sentLines())
				}
				return
			}
			if got := lastLine(wa); !strings.Contains(got, c.want) {
				t.Fatalf("reply %q, want %q", got, c.want)
			}
			if q := readQueue(t, dir, 1); len(q) != 0 {
				t.Fatalf("queued %+v", q)
			}
		})
	}

	// In the Announcement /context and /compact act on the bound dispatcher, session 2, never on
	// worker session 1, and never reach the dispatcher as an order.
	t.Run("in the Announcement", func(t *testing.T) {
		cases := []struct {
			name    string
			harness string
			text    string
			before  func(t *testing.T, s *server, dir string, ws workspaces.Workspace)
			id      string
			want    string // "" means no answer and nothing queued
		}{
			{name: "context answers for the dispatcher", harness: "Claude Code", text: "/context", want: "Context: 102k / 200k (50%) · Opus 5.5 · low"},
			{name: "compact reads the dispatcher's harness", harness: "Codex", text: "/compact", want: "/compact: not yet for Codex"},
			{name: "context refuses as in a session group", harness: "Codex", text: "/context", want: "/context: context is not yet for Codex"},
			{name: "context while the dispatcher is paused", harness: "Claude Code", text: "/context", want: "Context: 102k / 200k (50%)",
				before: func(t *testing.T, _ *server, dir string, _ workspaces.Workspace) {
					if err := os.WriteFile(filepath.Join(dir, "sessions", "2", "stop"), nil, 0o600); err != nil {
						t.Fatal(err)
					}
				}},
			{name: "compact while a hold is open", harness: "Codex", text: "/compact", want: "/compact: not yet for Codex",
				before: func(t *testing.T, s *server, _ string, ws workspaces.Workspace) {
					s.onMessage(wire.InMsg{Chat: ws.Announcement, ID: "H1", Text: "/hold"})
				}},
			{name: "a daemon echo gets no answer", harness: "Claude Code", text: "/context", id: "E1",
				before: func(t *testing.T, _ *server, dir string, _ workspaces.Workspace) {
					if err := statedir.WriteFile(filepath.Join(dir, "sessions", "2", "sent-ids"), "E1\n"); err != nil {
						t.Fatal(err)
					}
				}},
			{name: "no bound dispatcher gets no answer", harness: "Claude Code", text: "/compact",
				before: func(t *testing.T, _ *server, dir string, ws workspaces.Workspace) {
					ws.DispatcherSession = 0
					if err := workspaces.SaveIn(dir, ws); err != nil {
						t.Fatal(err)
					}
				}},
			{name: "rename answers as before", harness: "Claude Code", text: "/rename api", want: renameOutside},
			{name: "takeover answers as before", harness: "Claude Code", text: "/takeover claude tmux", want: "name the session"},
		}
		for _, c := range cases {
			t.Run(c.name, func(t *testing.T) {
				s, wa, dir, ws := announcementGroupRig(t)
				s.background = func(f func()) { f() }
				home := t.TempDir()
				t.Setenv("HOME", home)
				d := statedir.SessionDir(dir, 2)
				for name, v := range map[string]string{"harness": c.harness + "\n", "harness-id": "abc-123\n", "model": "Opus 5.5 · low\n"} {
					if err := statedir.WriteFile(filepath.Join(d, name), v); err != nil {
						t.Fatal(err)
					}
				}
				project := filepath.Join(home, ".claude", "projects", "-Users-x-proj")
				if err := os.MkdirAll(project, 0o700); err != nil {
					t.Fatal(err)
				}
				writeLines(t, filepath.Join(project, "abc-123.jsonl"), usageLine(1, 100000, 1822))
				if c.before != nil {
					c.before(t, s, dir, ws)
				}
				sent := len(wa.sentLines())
				id := c.id
				if id == "" {
					id = "C1"
				}
				s.onMessage(wire.InMsg{Chat: ws.Announcement, ID: id, Text: c.text})
				s.wakes.Wait()
				for _, n := range []int{1, 2} {
					for _, item := range readQueue(t, dir, n) {
						if item.ID == id {
							t.Fatalf("session %d got %q as an order", n, c.text)
						}
					}
				}
				lines := wa.sentLines()[sent:]
				if c.want == "" {
					if len(lines) != 0 {
						t.Fatalf("answered %q, want no answer", lines)
					}
					return
				}
				if got := lastLine(wa); !strings.HasPrefix(got, "text "+ws.Announcement+" ") || !strings.Contains(got, c.want) {
					t.Fatalf("reply %q, want %q in the Announcement", got, c.want)
				}
			})
		}
	})
}

// Only Claude Code sessions list /context, since the reader only knows that harness.
func TestHelpNamesContextOnlyForClaudeCode(t *testing.T) {
	for harness, want := range map[string]bool{"Claude Code": true, "Codex": false, "OMP": false} {
		s, wa, _, g := helpRig(t, harness)
		s.onMessage(wire.InMsg{Chat: g, ID: "h", Text: "help"})
		if got := strings.Contains(lastLine(wa), "/context"); got != want {
			t.Errorf("%s: /context listed %v, want %v", harness, got, want)
		}
	}
}
