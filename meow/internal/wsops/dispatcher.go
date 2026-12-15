package wsops

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"walkie/internal/harnesskit"
	"walkie/internal/ownership"
	"walkie/internal/statedir"
	"walkie/internal/terminals"
	"walkie/internal/workspaces"
)

// DetachDispatcherAt is cmdline.DetachDispatcher for a folder the caller already claimed.
func DetachDispatcherAt(state string, n int, d string) error {
	id := strings.TrimSpace(statedir.SessionFile(d, workspaces.File))
	if id == "" {
		return nil
	}
	// The session's own process runs the agent now, since a restart puts it in a new one. The
	// folder goes with the close, so it is read while it is still there.
	proc := ownership.SessionProcess(d)
	_, err := workspaces.Update(state, id, func(w *workspaces.Workspace) {
		if w.DispatcherSession != n {
			return
		}
		// The binding is what a close ends. The launch record stays, because the harness keeps
		// running: losing it would let the next start put a second dispatcher in the container.
		if proc.Pid > 0 && proc.Start != 0 {
			w.DispatcherPID, w.DispatcherStart = proc.Pid, proc.Start
		}
		w.ForgetDispatcherBinding(n)
		w.DispatcherStage = "detached"
	})
	return err
}

// ReconcileDispatcher clears a recorded dispatcher terminal that the backend no longer sees.
// A close keeps that record while the harness runs, so without this a closed or exited
// dispatcher would leave a workspace that can neither start nor replace one. The Ready check
// runs in the container the dispatcher actually started in, never in a destination a later
// launch moved to.
func ReconcileDispatcher(ctx context.Context, state string, w workspaces.Workspace, backend terminals.Backend, place workspaces.TerminalPlace) (workspaces.Workspace, error) {
	// A dispatcher that closed, that started and never registered, or that registered and then
	// exited all leave a terminal on record. Only an uncertain launch is left for a person.
	switch w.DispatcherStage {
	case "detached", "started", "registered":
	default:
		return w, nil
	}
	if w.DispatcherTerminal == "" && w.DispatcherSession == 0 {
		return w, nil
	}
	if w.DispatcherTerminal != "" {
		own, ownPlace, err := DispatcherTerminal(w, backend, place)
		if err != nil {
			return w, err
		}
		// A healed container starts its terminal ids again, so Ready alone can match another
		// agent's terminal. The recorded process decides first.
		if !RoleGone(state, w.DispatcherPID, w.DispatcherStart, w.DispatcherSession) {
			ready, err := own.Ready(ctx, ownPlace, w.DispatcherTerminal)
			if err != nil {
				return w, err
			}
			if ready {
				return w, nil
			}
		}
	}
	// The terminal is gone or was never on record. The bound session's own harness may still
	// run in a pane walkie does not know, and then it is still the dispatcher.
	proc, alive := DispatcherSessionAlive(state, w.DispatcherSession)
	terminal := w.DispatcherTerminal
	cur, err := workspaces.Update(state, w.ID, func(cur *workspaces.Workspace) {
		// Another process may have launched a new dispatcher meanwhile; that one stays.
		if cur.DispatcherTerminal != terminal || cur.DispatcherSession != w.DispatcherSession ||
			cur.DispatcherPID != w.DispatcherPID || cur.DispatcherStart != w.DispatcherStart || cur.DispatcherPlace != w.DispatcherPlace {
			return
		}
		cur.DispatcherTerminal = ""
		cur.DispatcherPlace = workspaces.TerminalPlace{}
		if alive {
			cur.DispatcherPID, cur.DispatcherStart = proc.Pid, proc.Start
			cur.DispatcherStage = "registered"
			return
		}
		cur.DispatcherPID = 0
		cur.DispatcherStart = 0
		// The process is gone, so a binding it held is gone with it.
		cur.ForgetDispatcherBinding(w.DispatcherSession)
		cur.DispatcherStage = ""
	})
	if err != nil {
		return w, err
	}
	return cur, nil
}

// DispatcherSessionAlive says whether session n's own harness process is proven to run, and
// hands back that process. A missing record, or one walkie cannot read, proves nothing; so
// does an OpenCode session, whose recorded process is the shared service.
func DispatcherSessionAlive(state string, n int) (ownership.Record, bool) {
	if n <= 0 {
		return ownership.Record{}, false
	}
	d := statedir.SessionDir(state, n)
	if workspaces.SharedHarnessProcess(d) {
		return ownership.Record{}, false
	}
	rec, ok := ownership.SessionHarnessPID(d)
	if !ok {
		return ownership.Record{}, false
	}
	alive, _ := ownership.State(rec)
	return rec, alive
}

// DispatcherPresent is the one rule a launch gate uses: a terminal on record, or a bound
// session whose own harness still runs, means a dispatcher is there and none is started. For
// OpenCode only the terminal counts, since its harness process is shared.
func DispatcherPresent(state string, w workspaces.Workspace) bool {
	if w.DispatcherTerminal != "" {
		return true
	}
	_, alive := DispatcherSessionAlive(state, w.DispatcherSession)
	return alive
}

// DispatcherTerminal is the backend and container one dispatcher is checked in: its own
// saved place when it has one, else the destination the caller passes in.
func DispatcherTerminal(w workspaces.Workspace, backend terminals.Backend, dest workspaces.TerminalPlace) (terminals.Backend, workspaces.TerminalPlace, error) {
	if w.DispatcherPlace == (workspaces.TerminalPlace{}) {
		return backend, dest, nil
	}
	return terminals.OwnTerminal(w, backend, w.DispatcherPlace, dest)
}

// ReplaceDispatcher changes the harness a workspace will start as its dispatcher. The old
// owner must be gone: a live one keeps its binding, and nothing is torn down to force this.
func ReplaceDispatcher(state, workspaceID, harness string, now time.Time) (workspaces.Workspace, error) {
	if harnesskit.ShortFor(harness) == harnesskit.ShortFor("Agent") && harness != "Agent" {
		return workspaces.Workspace{}, fmt.Errorf("unknown harness %q; name one of %s", harness, harnesskit.HarnessNames())
	}
	return workspaces.UpdateCheck(state, workspaceID, func(w *workspaces.Workspace) error {
		return replaceDispatcherIn(state, w, harness, now)
	})
}

// replaceDispatcherIn makes the change on a record the caller holds under its lock.
func replaceDispatcherIn(state string, w *workspaces.Workspace, harness string, now time.Time) error {
	if w.DispatcherTerminal != "" {
		// The launch record outlives a close: the harness keeps running there. Changing the
		// harness now would leave two dispatchers for one Announcement.
		return fmt.Errorf("the dispatcher terminal %s is still recorded; end that agent before replacing the harness", w.DispatcherTerminal)
	}
	if n := w.DispatcherSession; n != 0 {
		// A missing folder is the clearest sign the owner is gone, so only an existing, live
		// session keeps its binding.
		if _, err := os.Stat(filepath.Join(state, "sessions", strconv.Itoa(n))); err == nil && SessionLive(statedir.SessionDir(state, n), now) {
			return fmt.Errorf("the dispatcher #%d is still live; stop it before replacing the harness", n)
		}
		// The old owner is gone, so the binding is cleared before the new harness is saved.
		w.ForgetDispatcherBinding(n)
		w.DispatcherPID = 0
		w.DispatcherStart = 0
	}
	// A workspace made with none has no terminal on record, and a dispatcher needs one.
	if w.Backend == "" {
		w.Backend = "tmux"
	}
	w.Dispatcher = harness
	w.DispatcherStage = "chosen"
	return nil
}
