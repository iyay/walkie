package wsops

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"walkie/internal/statedir"
	"walkie/internal/workspaces"
)

// RecordWorker records the session a managed worker launch started. The worker names its launch
// with WALKIE_LAUNCH, so with several launches running each registration finds its own entry. It
// can land before the launch saved its terminal, so it does not wait for that.
func RecordWorker(state, workspaceID, launch string, n int) error {
	_, err := workspaces.UpdateCheck(state, workspaceID, func(cur *workspaces.Workspace) error {
		// A number a dead session held can be retaken before its entry is cleared. Every entry
		// that names it with another launch belongs to the session that is gone.
		for i := cur.WorkerOf(n); i >= 0 && cur.Workers[i].Launch != launch; i = cur.WorkerOf(n) {
			cur.DropWorker(i)
		}
		if cur.WorkerOf(n) >= 0 {
			return nil
		}
		i := -1
		if launch != "" {
			i = cur.WorkerIndex(launch)
		}
		if i < 0 {
			// A worker an older build launched carries no token, and a pruned entry is gone. It
			// still runs, so it gets an entry of its own; a stop must be able to name it.
			cur.Workers = append(slices.Clone(cur.Workers), workspaces.WorkerEntry{Launch: "session-" + strconv.Itoa(n), Session: n, Stage: "registered"})
			return nil
		}
		cur.Workers = slices.Clone(cur.Workers)
		cur.Workers[i].Session = n
		// An uncertain launch keeps its guard: the process that just registered may be the one
		// that launch started, and only a person can tell.
		if cur.Workers[i].Stage != "uncertain" {
			cur.Workers[i].Stage = "registered"
		}
		return nil
	})
	return err
}

// ClearWorkerSession forgets a worker session that never finished starting, so a stop never
// names a folder that is gone.
func ClearWorkerSession(state string, n int) {
	id := strings.TrimSpace(statedir.SessionFile(statedir.SessionDir(state, n), workspaces.File))
	if id == "" {
		return
	}
	workspaces.Update(state, id, func(cur *workspaces.Workspace) {
		i := cur.WorkerOf(n)
		if i < 0 {
			return
		}
		// An entry the session made for itself holds nothing but that session, so it goes.
		if strings.HasPrefix(cur.Workers[i].Launch, "session-") {
			cur.DropWorker(i)
			return
		}
		cur.Workers = slices.Clone(cur.Workers)
		cur.Workers[i].Session = 0
	})
}

// TooBroadForWorkspace says a plain folder holds too much to be one project: the home folder,
// the temp folder, or Downloads or Desktop itself. Both start gates ask it, so neither makes a
// community or asks for a dispatcher there. A Git folder is a real project wherever it sits.
func TooBroadForWorkspace(w workspaces.Workspace) bool {
	if w.Kind == "git" {
		return false
	}
	spots := []string{"/tmp", "/private/tmp", os.TempDir()}
	// With no home known, joining "Downloads" would name a folder under the current one.
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		spots = append(spots, home, filepath.Join(home, "Downloads"), filepath.Join(home, "Desktop"))
	}
	for _, spot := range spots {
		// Compare resolved paths, so a symlink or a trailing slash cannot slip past.
		if canon, err := workspaces.CanonicalDir(spot); err == nil && canon == w.Root {
			return true
		}
	}
	return false
}

// LockWorkspaceLaunch holds one workspace's launch lock until the returned func runs. It waits
// for another process that holds it, since that one is in the middle of the same decision.
func LockWorkspaceLaunch(ctx context.Context, state, id string) (func(), error) {
	return workspaces.LockFileCtx(ctx, state, id, ".launch.lock")
}
