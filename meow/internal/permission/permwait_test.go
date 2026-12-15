package permission

import (
	"os"
	"path/filepath"
	"testing"

	"walkie/internal/delivery"
	"walkie/internal/statedir"
	"walkie/internal/wire"
)

func TestAnswersPrompt(t *testing.T) {
	const group, other = "123-456@g.us", "789-012@g.us"
	dir := t.TempDir()
	d := statedir.SessionDir(dir, 1)
	if err := os.MkdirAll(d, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(d, "group"), []byte(group), 0o600); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name string
		open bool
		m    wire.InMsg
		want string
	}{
		{"a swipe-reply allow in the session's group", true, wire.InMsg{Chat: group, ID: "A1", Text: "Allow", Quoted: "P1"}, "allow"},
		{"a reply in a chat that does not speak for the session", true, wire.InMsg{Chat: other, ID: "A1", Text: "allow", Quoted: "P1"}, ""},
		{"no open prompt", false, wire.InMsg{Chat: group, ID: "A1", Text: "deny", Quoted: "P1"}, ""},
		{"a word that is not an answer", true, wire.InMsg{Chat: group, ID: "A1", Text: "maybe", Quoted: "P1"}, ""},
		{"a reply that quotes nothing", true, wire.InMsg{Chat: group, ID: "A1", Text: "allow"}, ""},
	}
	for _, c := range cases {
		p := NewPermWaits()
		ch := make(chan string, 1)
		if c.open {
			p.Open[PermKey{N: 1, ID: "P1"}] = ch
		}
		ok := p.AnswersPrompt(dir, c.m)
		got := ""
		select {
		case got = <-ch:
		default:
		}
		if ok != (c.want != "") || got != c.want {
			t.Errorf("%s: answered %v with %q, want %q", c.name, ok, got, c.want)
		}
	}
}

func TestChatSpeaksFor(t *testing.T) {
	st := delivery.SessionState{
		Group:        map[string]int{"g1": 1, "g2": 2},
		Announcement: map[string]int{"ann": 3, "lone": 4},
		WorkspaceOf:  map[int]string{1: "w", 3: "w", 2: "v"},
	}
	for _, c := range []struct {
		chat string
		n    int
		want bool
	}{
		{"g1", 1, true},
		{"g2", 1, false},
		{"ann", 1, true},
		{"ann", 2, false},
		{"elsewhere", 1, false},
		// An Announcement with no workspace never speaks for a session with none.
		{"lone", 5, false},
	} {
		if got := ChatSpeaksFor(st, c.chat, c.n); got != c.want {
			t.Errorf("chat %s for session %d: %v, want %v", c.chat, c.n, got, c.want)
		}
	}
}
