package permission

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"walkie/internal/report"
	"walkie/internal/statedir"
)

// askedSession makes session n a live group with a question file that holds q.
func askedSession(t *testing.T, dir string, n int, group string, q any) {
	t.Helper()
	d := statedir.SessionDir(dir, n)
	if err := os.MkdirAll(d, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(d, "group"), []byte(group), 0o600); err != nil {
		t.Fatal(err)
	}
	if q == nil {
		return
	}
	data, _ := json.Marshal(q)
	if err := os.WriteFile(filepath.Join(d, "feedback-question"), data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestFeedbackInterrupted(t *testing.T) {
	binding, _ := report.FeedbackRandomID()
	mine := report.FeedbackHash("me")
	cases := []struct {
		name    string
		prompt  bool
		q       any
		binding string
		want    bool
	}{
		{"nothing open", false, nil, binding, false},
		{"open permission prompt", true, nil, binding, true},
		{"open question", false, struct{ Account, Binding, ID string }{mine, binding, "Q1"}, binding, true},
		{"question already answered", false, struct{ Account, Binding, ID string }{mine, binding, ""}, binding, false},
		{"question of another account", false, struct{ Account, Binding, ID string }{report.FeedbackHash("you"), binding, "Q1"}, binding, false},
		{"question of another binding", false, struct{ Account, Binding, ID string }{mine, binding, "Q1"}, "", false},
		{"question file that is not JSON", false, "not a question", binding, true},
	}
	for _, c := range cases {
		dir := t.TempDir()
		askedSession(t, dir, 1, "123-456@g.us", c.q)
		if c.binding != "" {
			if err := os.WriteFile(filepath.Join(statedir.SessionDir(dir, 1), "feedback-binding"), []byte(c.binding), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		p := NewPermWaits()
		if c.prompt {
			p.Open[PermKey{N: 1, ID: "P1"}] = make(chan string)
		}
		if got := p.FeedbackInterrupted(dir, "me"); got != c.want {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
}
