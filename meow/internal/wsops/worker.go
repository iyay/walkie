package wsops

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"slices"
	"strings"

	"walkie/internal/harnesskit"
	"walkie/internal/launcher"
	"walkie/internal/ownership"
	"walkie/internal/statedir"
	"walkie/internal/terminals"
	"walkie/internal/workspaces"
)

// LaunchWorker starts one worker and records it. The entry is written as uncertain before the
// launch, so a crash in the middle leaves a guard instead of an invisible process. A launch
// that surely started nothing removes its entry again.
func LaunchWorker(ctx context.Context, state string, w workspaces.Workspace, backend terminals.Backend, place workspaces.TerminalPlace, cfg harnesskit.LaunchConfig, harness string) (workspaces.Workspace, workspaces.WorkerEntry, error) {
	launch, err := NewLaunchToken()
	if err != nil {
		return w, workspaces.WorkerEntry{}, err
	}
	spec, err := launcher.AgentSpec(cfg, harness, w.Root, w.ID, "worker", launch)
	if err != nil {
		return w, workspaces.WorkerEntry{}, err
	}
	session, err := launcher.PrepareOpencode(ctx, state, cfg, harness, &spec)
	if err != nil {
		return w, workspaces.WorkerEntry{}, err
	}
	var entry workspaces.WorkerEntry
	w, entry, err = LaunchWorkerSpec(ctx, state, w, backend, place, spec, harness, launch)
	if err == nil && session != "" {
		launcher.SendOpencodeLaunch(state, session, spec, nil)
	}
	return w, entry, err
}

// LaunchWorkerSpec is LaunchWorker for a caller that holds its own token and spec, like a group
// the agent must bind to.
func LaunchWorkerSpec(ctx context.Context, state string, w workspaces.Workspace, backend terminals.Backend, place workspaces.TerminalPlace, spec terminals.LaunchSpec, harness, launch string) (workspaces.Workspace, workspaces.WorkerEntry, error) {
	var err error
	// Workers are launched by the daemon, whose PATH is too short to find a harness.
	if path := launcher.LoadLoginPath(state); path != "" {
		spec.Env["PATH"] = path
	}
	entry := workspaces.WorkerEntry{Launch: launch, Harness: harness, Stage: "uncertain"}
	if place.Backend != w.Backend {
		entry.Backend = place.Backend
	}
	// The container this launch actually starts in is saved before the backend runs: an
	// uncertain answer still names a place a person can check, and a later destination never
	// moves this agent's own checks.
	entry.Place = place
	if w, err = workspaces.Update(state, w.ID, func(cur *workspaces.Workspace) {
		cur.Workers = append(slices.Clone(cur.Workers), entry)
	}); err != nil {
		return w, workspaces.WorkerEntry{}, fmt.Errorf("cannot record the worker launch: %w", err)
	}
	res, err := backend.Launch(ctx, place, spec)
	if err != nil {
		if launcher.ErrorsIsUncertain(err) {
			// The uncertain entry is already on record; it stays for a person to check. When the
			// launch named its own window, the entry points there instead of the old one. The tab
			// is not saved: a saved tab looks like a running agent, and then nobody could forget it.
			if res.Container != "" {
				saved, saveErr := workspaces.Update(state, w.ID, func(cur *workspaces.Workspace) {
					if i := cur.WorkerIndex(launch); i >= 0 {
						cur.Workers = slices.Clone(cur.Workers)
						cur.Workers[i].Place = terminals.PlaceAfterLaunch(cur.Workers[i].Place, res)
					}
				})
				if saveErr != nil {
					return w, entry, fmt.Errorf("%w; cannot record the window it opened: %v", err, saveErr)
				}
				w = saved
				if i := w.WorkerIndex(launch); i >= 0 {
					entry = w.Workers[i]
				}
			}
			return w, entry, err
		}
		if saved, dropErr := workspaces.Update(state, w.ID, func(cur *workspaces.Workspace) {
			if i := cur.WorkerIndex(launch); i >= 0 {
				cur.DropWorker(i)
			}
		}); dropErr == nil {
			w = saved
		}
		return w, workspaces.WorkerEntry{}, err
	}
	w, err = workspaces.Update(state, w.ID, func(cur *workspaces.Workspace) {
		i := cur.WorkerIndex(launch)
		if i < 0 {
			return
		}
		cur.Workers = slices.Clone(cur.Workers)
		cur.Workers[i].Terminal = res.Terminal
		cur.Workers[i].Place = terminals.PlaceAfterLaunch(cur.Workers[i].Place, res)
		cur.Workers[i].PID = res.PID
		cur.Workers[i].Start = ownership.LaunchedStart(res.PID)
		// The worker may have registered while the launch ran; then it is registered already.
		cur.Workers[i].Stage = "started"
		if cur.Workers[i].Session != 0 {
			cur.Workers[i].Stage = "registered"
		}
		entry = cur.Workers[i]
	})
	if err != nil {
		return w, entry, fmt.Errorf("worker started but not recorded: %w", err)
	}
	return w, entry, nil
}

// RoleGone says whether a launched role is certainly gone. A launch process that still runs
// keeps it. Otherwise the session's own harness process decides when its record can be read,
// since a restart or a resume runs the agent in a new process, and the pid the launch read
// decides when it cannot. With neither record nothing is proved, and Ready answers.
func RoleGone(state string, pid int, start int64, session int) bool {
	var sessionGone, sessionKnown bool
	if session > 0 {
		if rec, ok := ownership.SessionHarnessPID(statedir.SessionDir(state, session)); ok {
			sessionGone, sessionKnown = agentGone(rec), true
		}
	}
	if pid > 0 && start != 0 {
		// A launch process that still runs keeps the role, even when the session record is stale.
		if !agentGone(ownership.Record{Pid: pid, Start: start}) {
			return false
		}
		return !sessionKnown || sessionGone
	}
	// With no launch record the session's own process is the only proof; with neither, nothing
	// is proved and Ready answers as before.
	if sessionKnown {
		return sessionGone
	}
	return false
}

// agentGone says whether the recorded agent is certainly gone. A record walkie cannot check, or
// a process whose start it cannot read, is not gone: the backend's Ready then answers as before.
func agentGone(want ownership.Record) bool {
	if want.Pid <= 0 || want.Start == 0 {
		return false
	}
	alive, why := ownership.State(want)
	return !alive && why == ""
}

// WorkerGone says a worker entry can be forgotten: no session holds it, and its recorded
// process is proven gone by the pid and start-time check. No record, or a check that cannot
// answer, keeps it, since the agent may still run.
func WorkerGone(e workspaces.WorkerEntry) bool {
	return e.Session == 0 && agentGone(ownership.Record{Pid: e.PID, Start: e.Start})
}

// PruneWorkers drops the workers whose terminal the backend no longer sees. An uncertain one has
// no terminal to check and stays. A backend that cannot answer keeps every entry.
func PruneWorkers(ctx context.Context, state string, w workspaces.Workspace, backend terminals.Backend, place workspaces.TerminalPlace) (workspaces.Workspace, error) {
	var gone []string
	for _, e := range w.Workers {
		if e.Terminal == "" {
			continue
		}
		own, ownPlace, err := pruneTerminal(state, w, backend, place, e)
		if err != nil {
			return w, err
		}
		// A healed container starts its terminal ids again, so Ready alone can match another
		// agent's terminal. The recorded process decides first.
		if RoleGone(state, e.PID, e.Start, e.Session) {
			gone = append(gone, e.Launch)
			continue
		}
		ready, err := own.Ready(ctx, ownPlace, e.Terminal)
		if err != nil {
			return w, err
		}
		if !ready {
			gone = append(gone, e.Launch)
		}
	}
	if len(gone) == 0 {
		return w, nil
	}
	return workspaces.Update(state, w.ID, func(cur *workspaces.Workspace) {
		for _, launch := range gone {
			if i := cur.WorkerIndex(launch); i >= 0 {
				cur.DropWorker(i)
			}
		}
	})
}

// pruneTerminal is the backend and container one worker entry is checked in: its own saved
// place when it has one, else the workspace's record for its backend. The launch's own
// destination covers the common case without another disk read.
func pruneTerminal(state string, w workspaces.Workspace, backend terminals.Backend, dest workspaces.TerminalPlace, e workspaces.WorkerEntry) (terminals.Backend, workspaces.TerminalPlace, error) {
	if e.Place != (workspaces.TerminalPlace{}) {
		return terminals.OwnTerminal(w, backend, e.Place, dest)
	}
	if e.Backend != "" && e.Backend != w.Backend {
		return terminals.WorkerTerminal(state, w, e)
	}
	return backend, dest, nil
}

// NewLaunchToken names one worker launch. It only has to differ from the other launches of
// the same workspace, so a short random hex is enough.
func NewLaunchToken() (string, error) {
	b := make([]byte, 6)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("cannot name the worker launch: %w", err)
	}
	return hex.EncodeToString(b), nil
}

// WorkspaceOfSession is the workspace a session recorded, refusing one with none.
func WorkspaceOfSession(state string, n int) (workspaces.Workspace, error) {
	id := strings.TrimSpace(statedir.SessionFile(statedir.SessionDir(state, n), workspaces.File))
	if id == "" {
		return workspaces.Workspace{}, fmt.Errorf("session #%d is not bound to a workspace", n)
	}
	return workspaces.LoadIn(state, id)
}
