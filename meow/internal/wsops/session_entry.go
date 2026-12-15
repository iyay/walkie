package wsops

import (
	"strings"

	"walkie/internal/ownership"
	"walkie/internal/workspaces"
)

// Provisioned says a workspace has everything a worker joins: its community and Announcement.
func Provisioned(w workspaces.Workspace) bool {
	return w.Stage == StageAnnouncement && w.Community != "" && w.Announcement != ""
}

// ForgetSessionEntry clears what a workspace's worker list says about session n once that
// session is gone. A joiner's entry holds nothing but the session, so it goes. A managed
// entry keeps its token and terminal, which may still run, but loses the number: a later
// session on that number is someone else.
func ForgetSessionEntry(state, wsID string, n int, proc ownership.Record) error {
	_, err := workspaces.Update(state, wsID, func(cur *workspaces.Workspace) {
		// More than one entry can name n after an older build, so every one of them is cleared.
		var kept []workspaces.WorkerEntry
		for _, e := range cur.Workers {
			if e.Session == n {
				if strings.HasPrefix(e.Launch, "session-") {
					continue
				}
				e.Session = 0
				if proc.Pid > 0 && proc.Start != 0 {
					e.PID, e.Start = proc.Pid, proc.Start
				}
				// A session that closed with its process already gone leaves nothing to keep.
				if WorkerGone(e) {
					continue
				}
			}
			kept = append(kept, e)
		}
		cur.Workers = kept
	})
	return err
}
