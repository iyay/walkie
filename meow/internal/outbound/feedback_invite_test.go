package outbound

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"walkie/internal/report"
	"walkie/internal/statedir"
)

// question reads the question file of session 1. ok is false when there is none.
func question(t *testing.T, dir string) (q struct{ Account, Binding, ID string }, ok bool) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(statedir.SessionDir(dir, 1), "feedback-question"))
	if os.IsNotExist(err) {
		return q, false
	}
	if err != nil || json.Unmarshal(data, &q) != nil {
		t.Fatalf("question file: %v", err)
	}
	return q, true
}

func TestFeedbackQuestion(t *testing.T) {
	dir := t.TempDir()
	d := statedir.SessionDir(dir, 1)
	if err := os.MkdirAll(d, 0o700); err != nil {
		t.Fatal(err)
	}
	FeedbackQuestion(dir, "me", 0, "Q1")
	FeedbackQuestion(dir, "me", 1, "")
	if _, ok := question(t, dir); ok {
		t.Fatal("session 0 or a clear with no question wrote a file")
	}
	// With no question saved, no message is the question.
	if FeedbackQuestionTarget(dir, "me", 1, "Q1") {
		t.Fatal("a session with no question has a target")
	}
	FeedbackQuestion(dir, "me", 1, "Q1")
	q, ok := question(t, dir)
	binding, _ := FeedbackBinding(d)
	if !ok || q.Account != report.FeedbackHash("me") || q.Binding != binding || q.ID != "Q1" {
		t.Fatalf("question %+v %v", q, ok)
	}
	if !FeedbackQuestionTarget(dir, "me", 1, "Q1") {
		t.Fatal("the asked question is not its own target")
	}
	for _, c := range []struct {
		name, account, target string
	}{
		{"no target", "me", ""},
		{"another message", "me", "Q2"},
		{"another account", "you", "Q1"},
	} {
		if FeedbackQuestionTarget(dir, c.account, 1, c.target) {
			t.Errorf("%s: counted as the question", c.name)
		}
	}
	// A question from before the session was bound again is no target.
	other, _ := report.FeedbackRandomID()
	if err := os.WriteFile(filepath.Join(d, "feedback-binding"), []byte(other), 0o600); err != nil {
		t.Fatal(err)
	}
	if FeedbackQuestionTarget(dir, "me", 1, "Q1") {
		t.Fatal("a question of another binding counted")
	}
	FeedbackQuestion(dir, "me", 1, "")
	if q, ok := question(t, dir); !ok || q.ID != "" {
		t.Fatalf("clear left %+v %v", q, ok)
	}
	if FeedbackQuestionTarget(dir, "me", 1, "Q1") {
		t.Fatal("a cleared question still counts")
	}
}
