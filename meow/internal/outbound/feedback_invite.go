package outbound

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"walkie/internal/report"
	"walkie/internal/statedir"
)

func FeedbackQuestion(dir, account string, n int, id string) {
	if n == 0 {
		return
	}
	path := filepath.Join(statedir.SessionDir(dir, n), "feedback-question")
	if id == "" {
		if _, err := os.Stat(path); os.IsNotExist(err) {
			return
		}
	}
	binding, err := FeedbackBinding(statedir.SessionDir(dir, n))
	if err != nil {
		return
	}
	data, _ := json.Marshal(struct{ Account, Binding, ID string }{report.FeedbackHash(account), binding, id})
	if err := statedir.WriteFileSynced(filepath.Join(statedir.SessionDir(dir, n), "feedback-question"), data); err != nil {
		fmt.Fprintln(os.Stderr, "walkie: question state unavailable")
	}
}

func FeedbackQuestionTarget(dir, account string, n int, target string) bool {
	if target == "" {
		return false
	}
	var q struct{ Account, Binding, ID string }
	if err := report.FeedbackRead(filepath.Join(statedir.SessionDir(dir, n), "feedback-question"), &q); err != nil {
		return false
	}
	return q.ID == target && q.Account == report.FeedbackHash(account) && q.Binding == strings.TrimSpace(statedir.SessionFile(statedir.SessionDir(dir, n), "feedback-binding"))
}
