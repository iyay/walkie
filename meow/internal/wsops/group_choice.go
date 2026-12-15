package wsops

import (
	"context"

	"walkie/internal/chatgroups"
	"walkie/internal/daemonapi"
	"walkie/internal/terminals"
	"walkie/internal/workspaces"
)

// LaunchMayLive says whether a claim's launch could still have a running terminal. No entry means
// it never started. Any doubt counts as alive.
func LaunchMayLive(dir string, p chatgroups.PendingGroup) bool {
	w, err := workspaces.LoadIn(dir, p.Workspace)
	if err != nil {
		return true
	}
	i := w.WorkerIndex(p.Launch)
	if i < 0 {
		return false
	}
	e := w.Workers[i]
	if e.Terminal == "" {
		return true
	}
	if backend, place, err := terminals.WorkerTerminal(dir, w, e); err == nil {
		ctx, cancel := context.WithTimeout(context.Background(), daemonapi.RequestTimeout)
		defer cancel()
		if ready, rerr := backend.Ready(ctx, place, e.Terminal); rerr == nil {
			return ready
		}
	}
	// The terminal cannot answer, as it cannot after a reboot. The worker role settles it: a
	// launch process that is certainly gone ends the claim, unless the session's own process is
	// readable and alive, which is what a resume leaves behind. Any other doubt stays alive.
	return !RoleGone(dir, e.PID, e.Start, e.Session)
}
