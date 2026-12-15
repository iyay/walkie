package wsops

import (
	"context"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"walkie/internal/harnesskit"
	"walkie/internal/launcher"
	"walkie/internal/ownership"
	"walkie/internal/terminals"
	"walkie/internal/workspaces"
)

// A managed agent is started from a built-in command or the one the user puts in launch.json.
// Walkie never installs a harness, and a harness with no command is reported missing. The
// started process inherits its workspace and role, so its own walkie start binds it to the
// right place instead of guessing.

// WorkspaceLaunch advances one workspace's managed launch, one recorded step at a time.
type WorkspaceLaunch struct {
	State   string
	Backend terminals.Backend
	Cfg     harnesskit.LaunchConfig
	// Bind records the dispatcher session on its workspace's Announcement, and Wait finds the
	// registration the started agent makes itself.
	Bind func(workspaceID string, session int) error
	Wait func(ctx context.Context, workspaceID, harness, role string) (int, error)
	// NoWait is a start's launch: the caller is the worker, and the dispatcher binds itself
	// when its own start runs, so nothing waits for it to register and no worker is launched.
	NoWait bool
}

// RunThenSend is Run for a command that exits right after it, which would kill a send still going.
// It waits with the launch lock already free, since the started agent may need that lock.
func (l *WorkspaceLaunch) RunThenSend(ctx context.Context, w workspaces.Workspace) (workspaces.Workspace, []string, error) {
	w, steps, err := l.Run(ctx, w)
	launcher.OpencodeSends.Wait()
	return w, steps, err
}

// Run starts what is missing for the workspace and reports the steps it took. A step that fails
// leaves the record on the last good stage, so a retry continues instead of starting a second
// process.
func (l *WorkspaceLaunch) Run(ctx context.Context, w workspaces.Workspace) (workspaces.Workspace, []string, error) {
	var steps []string
	// Two inits can read the same record before either launches. The lock lets one decide at a
	// time, and the record is read again under it, so the second sees the first one's launch.
	unlock, err := LockWorkspaceLaunch(ctx, l.State, w.ID)
	if err != nil {
		return w, steps, err
	}
	defer unlock()
	if cur, err := workspaces.LoadIn(l.State, w.ID); err == nil {
		w = cur
	}
	place, err := terminals.LoadPlaceIn(l.State, w.ID)
	if err != nil && !os.IsNotExist(err) {
		return w, steps, err
	}
	if place.Workspace == "" {
		place = terminals.NewPlace(l.State, w, w.Backend)
	}
	// An unresolved launch is never retried: a second dispatcher in the same container is
	// exactly what the record is there to prevent.
	// Only an unresolved dispatcher stops init: init never starts a second one. An uncertain
	// worker is shown in status and does not keep the dispatcher from coming back.
	if w.DispatcherStage == "uncertain" {
		return w, steps, fmt.Errorf("%w: the dispatcher launch; check %s, then run walkie workspace dispatcher <harness> to start over", terminals.ErrUncertain, w.Root)
	}
	// A Rex workspace opens every agent in its first Rex space, not one more space.
	if l.Backend.Name() == "rex" {
		place, err = terminals.RexLaunchPlace(ctx, terminals.RealTermRun, l.State, w, l.Backend, place)
	} else {
		place, err = l.Backend.Ensure(ctx, place)
	}
	if err != nil {
		return w, steps, err
	}
	if err := terminals.SavePlaceIn(l.State, place); err != nil {
		return w, steps, err
	}
	steps = append(steps, "container "+place.Container)

	// A closed dispatcher whose process the backend no longer sees is only a stale record.
	// Clearing it here is what keeps the workspace startable after a normal exit.
	if w, err = ReconcileDispatcher(ctx, l.State, w, l.Backend, place); err != nil {
		return w, steps, err
	}

	if w.DispatcherTerminal == "" && DispatcherPresent(l.State, w) {
		// Its harness runs in a pane walkie has no record of, so it is still the dispatcher.
		steps = append(steps, "dispatcher already running")
	} else if w.DispatcherTerminal == "" {
		spec, err := launcher.AgentSpec(l.Cfg, w.Dispatcher, w.Root, w.ID, "dispatcher", "")
		if err != nil {
			return w, steps, err
		}
		// A create that fails leaves no terminal and no claim, so the launch may be tried again.
		session, err := launcher.PrepareOpencode(ctx, l.State, l.Cfg, w.Dispatcher, &spec)
		if err != nil {
			return w, steps, err
		}
		// The stage is written before the launch, so a crash in the middle leaves a record that
		// says a dispatcher may be running, never one that invites a second launch. The
		// container this launch actually starts in is saved with it: an uncertain answer still
		// names a place a person can check, and a later destination never moves this agent's
		// own checks.
		before, beforeLaunched := w.DispatcherStage, w.DispatcherLaunched
		w.DispatcherStage = "uncertain"
		w.DispatcherPlace = place
		w.DispatcherLaunched = time.Now().Unix()
		if w, err = l.saveDispatcherLaunch(w); err != nil {
			return w, steps, err
		}
		res, err := l.Backend.Launch(ctx, place, spec)
		if err != nil {
			if !launcher.ErrorsIsUncertain(err) {
				// Nothing started, so the record goes back to where it was.
				w.DispatcherStage, w.DispatcherLaunched = before, beforeLaunched
				w.DispatcherPlace = workspaces.TerminalPlace{}
				if _, saveErr := l.saveDispatcherLaunch(w); saveErr != nil {
					return w, steps, saveErr
				}
			} else if res.Container != "" {
				// The launch may have opened its own window. The record names that window, so a
				// person checks the place the agent may run in, not the old one. The tab is not
				// saved: a saved tab looks like a running agent, and then nobody could start over.
				w.DispatcherPlace = terminals.PlaceAfterLaunch(w.DispatcherPlace, res)
				if _, saveErr := l.saveDispatcherLaunch(w); saveErr != nil {
					return w, steps, saveErr
				}
			}
			return w, steps, err
		}
		w.DispatcherTerminal = res.Terminal
		w.DispatcherPlace = terminals.PlaceAfterLaunch(w.DispatcherPlace, res)
		w.DispatcherPID = res.PID
		w.DispatcherStart = ownership.LaunchedStart(res.PID)
		w.DispatcherStage = "started"
		if w, err = l.saveDispatcherLaunch(w); err != nil {
			return w, steps, err
		}
		steps = append(steps, "dispatcher started")
		// The terminal is on record, so a command that fails now leaves a working tab behind.
		if session != "" {
			launcher.SendOpencodeLaunch(l.State, session, spec, nil)
		}
	} else {
		// A recorded terminal is only called running when the backend still sees it: a closed
		// tab is reported, and never replaced by a second launch on a guess.
		own, ownPlace, err := DispatcherTerminal(w, l.Backend, place)
		if err != nil {
			return w, steps, err
		}
		ready, err := own.Ready(ctx, ownPlace, w.DispatcherTerminal)
		if err != nil {
			return w, steps, err
		}
		if !ready {
			return w, steps, fmt.Errorf("the dispatcher terminal %s is gone; check it before starting another", w.DispatcherTerminal)
		}
		// A close detaches the binding and leaves the harness running. Starting another one now
		// would put two dispatchers in the container, so the old process is ended first.
		if w.DispatcherStage == "detached" {
			return w, steps, fmt.Errorf("the dispatcher terminal %s is detached but still running; end it before starting another", w.DispatcherTerminal)
		}
		steps = append(steps, "dispatcher already running")
	}

	if l.NoWait {
		return w, append(steps, "dispatcher starting"), nil
	}
	if w.DispatcherSession == 0 {
		session, err := l.Wait(ctx, w.ID, w.Dispatcher, "dispatcher")
		if err != nil {
			// The dispatcher terminal stays recorded: a person can look, and a retry never
			// starts a second one.
			return w, steps, err
		}
		if err := l.Bind(w.ID, session); err != nil {
			return w, steps, err
		}
		w.DispatcherSession = session
		w.DispatcherStage = "registered"
		if w, err = l.saveDispatcherLaunch(w); err != nil {
			return w, steps, err
		}
		steps = append(steps, "dispatcher registered as #"+strconv.Itoa(session))
	}

	// A dispatcher may delegate a worker while this launch waited, so the record is read again
	// before deciding whether a worker runs. Its own save is merged for the same reason.
	if cur, err := workspaces.LoadIn(l.State, w.ID); err == nil {
		w = cur
	}

	// Workers whose terminal the backend no longer sees are only stale records. Dropping them and
	// starting one worker when none is left keeps a workspace usable after its workers exit.
	if w, err = PruneWorkers(ctx, l.State, w, l.Backend, place); err != nil {
		return w, steps, err
	}
	// A worker that joined by itself is not one this workspace launched, so it does not take
	// the place of the managed worker.
	if !slices.ContainsFunc(w.Workers, func(e workspaces.WorkerEntry) bool { return !strings.HasPrefix(e.Launch, "session-") }) {
		// The first worker runs the dispatcher's harness: a dispatcher picks others later.
		if w, _, err = LaunchWorker(ctx, l.State, w, l.Backend, place, l.Cfg, w.Dispatcher); err != nil {
			return w, steps, err
		}
		steps = append(steps, "worker started")
	} else {
		steps = append(steps, "worker already running")
	}
	return w, steps, nil
}

// saveDispatcherLaunch writes the dispatcher side of the record onto the record as it stands
// now, so a registration, a stop or a delegation that landed while it ran is never written back
// away. The worker fields belong to the worker's own save.
func (l *WorkspaceLaunch) saveDispatcherLaunch(w workspaces.Workspace) (workspaces.Workspace, error) {
	return workspaces.Update(l.State, w.ID, func(cur *workspaces.Workspace) {
		cur.DispatcherTerminal = w.DispatcherTerminal
		cur.DispatcherPID = w.DispatcherPID
		cur.DispatcherStart = w.DispatcherStart
		cur.DispatcherSession = w.DispatcherSession
		cur.DispatcherStage = w.DispatcherStage
		cur.DispatcherLaunched = w.DispatcherLaunched
		cur.DispatcherPlace = w.DispatcherPlace
	})
}
