package wsops

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"walkie/internal/brief"
	"walkie/internal/daemonapi"
	"walkie/internal/harnesskit"
	"walkie/internal/launcher"
	"walkie/internal/statedir"
	"walkie/internal/terminals"
	"walkie/internal/wire"
	"walkie/internal/workspaces"
)

// A dispatcher may start workers for the task the user gave it, and only inside its own
// workspace. The request names the dispatcher session, and its own `role` file is what proves
// the role: nothing in a peer message or in the request text can grant that authority.

// WorkspaceAgent handles the dispatcher's launch request: Cmd "workspaceagent", Parts
// {"session": "<dispatcher number>"}.
func WorkspaceAgent(ctx context.Context, dir string, r wire.Request) daemonapi.Response {
	n, err := strconv.Atoi(strings.TrimSpace(r.Parts["session"]))
	if err != nil || n <= 0 || len(r.Parts["session"]) > 4 {
		return daemonapi.Fail("workspaceagent needs a session number")
	}
	w, err := WorkspaceOfSession(dir, n)
	if err != nil {
		return daemonapi.Fail(brief.Line(err.Error()))
	}
	if statedir.SessionRole(statedir.SessionDir(dir, n)) != "dispatcher" {
		return daemonapi.Fail("session #" + strconv.Itoa(n) + " is not a dispatcher")
	}
	if w.Removing {
		return daemonapi.Fail(workspaces.ErrRemoving(w.ID).Error())
	}
	// One live dispatcher claim: an older live session cannot pull the launch over.
	if w.DispatcherSession != 0 && w.DispatcherSession != n {
		if SessionLive(statedir.SessionDir(dir, w.DispatcherSession), time.Now()) {
			return daemonapi.Fail("workspace " + w.ID + " is bound to live dispatcher #" + strconv.Itoa(w.DispatcherSession))
		}
	}
	// Any harness walkie knows may run a worker; none named means the dispatcher's.
	harness := strings.TrimSpace(r.Parts["harness"])
	if harness == "" {
		harness = w.Dispatcher
	}
	if !knownHarness(harness) {
		return daemonapi.Fail(fmt.Sprintf("unknown harness %q; name one of %s", harness, harnesskit.HarnessNames()))
	}
	place, err := terminals.LoadPlaceIn(dir, w.ID)
	if err != nil {
		return daemonapi.Fail("workspace " + w.ID + " has no container yet: " + brief.Line(err.Error()))
	}
	backend, err := terminals.BackendFor(w.Backend, terminals.RealTermRun)
	if err != nil {
		return daemonapi.Fail(brief.Line(err.Error()))
	}
	if w.Backend == "rex" {
		if place, err = rexWorkerPlace(ctx, dir, w, backend); err != nil {
			return daemonapi.Fail(brief.Line(err.Error()))
		}
	}
	cfg, err := launcher.LaunchCommands(dir)
	if err != nil {
		return daemonapi.Fail(brief.Line(err.Error()))
	}
	// Every request is one more worker: a dispatcher splits its task over as many as it needs,
	// and a running worker never blocks the next.
	w, entry, err := LaunchWorker(ctx, dir, w, backend, place, cfg, harness)
	if err != nil {
		return daemonapi.Fail(brief.Line(err.Error()))
	}
	return workspaceAgentAnswer(w, entry, "worker started")
}

// rexWorkerPlace is the Rex space a dispatcher's worker opens in: the workspace's first Rex
// space, chosen under the launch lock and saved as the workspace's record.
func rexWorkerPlace(ctx context.Context, dir string, w workspaces.Workspace, backend terminals.Backend) (workspaces.TerminalPlace, error) {
	unlock, err := LockWorkspaceLaunch(ctx, dir, w.ID)
	if err != nil {
		return workspaces.TerminalPlace{}, err
	}
	defer unlock()
	// Another launch may have saved a new record while this request waited for the lock, so
	// the place is read here and never taken from the caller.
	place, err := terminals.LoadPlaceIn(dir, w.ID)
	if err != nil {
		return workspaces.TerminalPlace{}, err
	}
	if place, err = terminals.RexLaunchPlace(ctx, terminals.RealTermRun, dir, w, backend, place); err != nil {
		return workspaces.TerminalPlace{}, err
	}
	if err := terminals.SavePlaceIn(dir, place); err != nil {
		return workspaces.TerminalPlace{}, err
	}
	return place, nil
}

// knownHarness says whether walkie knows this harness, from the same list a dispatcher is
// checked against, so no harness that may coordinate is refused as a worker.
func knownHarness(name string) bool {
	for _, h := range harnesskit.HarnessTags {
		if h.Name == name {
			return true
		}
	}
	return false
}

// workspaceAgentAnswer reports one worker launch.
func workspaceAgentAnswer(w workspaces.Workspace, e workspaces.WorkerEntry, status string) daemonapi.Response {
	return daemonapi.Response{OK: true, ID: e.Terminal, Status: status, Parts: map[string]string{
		"workspace":    w.ID,
		"dispatcher":   strconv.Itoa(w.DispatcherSession),
		"worker":       e.Terminal,
		"worker_stage": e.Stage,
		"harness":      e.Harness,
	}}
}
