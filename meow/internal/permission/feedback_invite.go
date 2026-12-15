package permission

import (
	"os"
	"path/filepath"
	"strings"
	"time"

	"walkie/internal/delivery"
	"walkie/internal/report"
	"walkie/internal/statedir"
)

// Question state survives daemon restarts; stale session bindings do not block a new one.
func (p *PermWaits) FeedbackInterrupted(dir, account string) bool {
	p.Mu.Lock()
	pending := len(p.Open) > 0
	p.Mu.Unlock()
	if pending {
		return true
	}
	st := delivery.ReadSessions(dir, time.Now())
	seen := map[int]bool{}
	for _, n := range st.Group {
		if seen[n] {
			continue
		}
		seen[n] = true
		var q struct{ Account, Binding, ID string }
		err := report.FeedbackRead(filepath.Join(statedir.SessionDir(dir, n), "feedback-question"), &q)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return true
		}
		if q.Account == report.FeedbackHash(account) && q.Binding == strings.TrimSpace(statedir.SessionFile(statedir.SessionDir(dir, n), "feedback-binding")) && q.ID != "" {
			return true
		}
	}
	return false
}
