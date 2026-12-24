package permission

import (
	"testing"

	"walkie/internal/delivery"
)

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
