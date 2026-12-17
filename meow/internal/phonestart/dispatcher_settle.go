package phonestart

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"walkie/internal/clienv"
	"walkie/internal/installer"
	"walkie/internal/launcher"
	"walkie/internal/statedir"
	"walkie/internal/workspaces"
	"walkie/internal/wsops"
)

// SettleDispatcher decides who dispatches for this folder's workspace before anything picks,
// keeps or replaces one. With no --dispatcher, a workspace whose dispatcher is gone takes the
// caller itself: self comes back true, and the start binds its own session as the dispatcher
// once the session exists, so nothing is launched and nothing is asked. A live dispatcher, a
// paused one that still runs, a record saved as none and a new workspace whose install default
// is none keep the caller a worker. An answer names a harness to launch, as before. code is 0
// to go on, or the exit code the start ends with. A refusal changes nothing and prints nothing
// on stdout, which callers read for a session number. replace is the live dispatcher session
// the user agreed to end, or 0.
func SettleDispatcher(c *clienv.Env, ctx context.Context, answer string, replace int, caller string, internal bool) (code int, self bool) {
	if internal {
		return 0, false
	}
	w, fresh, ok := WorkspaceNeedingDispatcher(c, caller)
	if !ok {
		return 0, false
	}
	// A workspace made with none has no dispatcher, so the caller is a worker there.
	if answer == "" && w.Dispatcher == statedir.NoDispatcher {
		return 0, false
	}
	if answer == "" {
		// A live bound dispatcher keeps its place, so this start joins as a worker.
		if n, ok := LiveDispatcher(c, w, fresh); ok {
			fmt.Fprintf(c.Err, "dispatcher %s is live as session #%d\n", w.Dispatcher, n)
			return 0, false
		}
		// A paused or quiet dispatcher that still runs is not gone, so this start joins as a
		// worker too. Waking it is the user's call, so the start only says how.
		if n, ok := PausedDispatcher(c, ctx, w); ok {
			fmt.Fprintf(c.Err, "dispatcher %s is paused as session #%d; walkie resume %d wakes it\n", w.Dispatcher, n, n)
			return 0, false
		}
		if fresh {
			saved, err := workspaces.SavedDispatcherDefault(c.Dir)
			if err != nil {
				fmt.Fprintf(c.Err, "walkie start: %v\n", err)
				return 1, false
			}
			// A new workspace takes none from the install, and then the caller is a worker.
			if saved == statedir.NoDispatcher {
				return 0, false
			}
		}
		// The user is talking to the harness that runs this start, so that harness dispatches.
		// A record that is down, stuck in an unknown launch or names another harness is taken
		// over the same way.
		return 0, true
	}
	cfg, err := launcher.LaunchCommands(c.Dir)
	if err != nil {
		fmt.Fprintf(c.Err, "walkie start: %v\n", err)
		return 1, false
	}
	names := LaunchableDispatchers(cfg)
	harness := installer.CanonicalHarness(answer)
	// The saved harness is always a valid answer, even one walkie cannot launch itself: keeping
	// it changes nothing.
	if !fresh && harness == w.Dispatcher {
		return 0, false
	}
	if !slices.Contains(names, harness) {
		fmt.Fprintf(c.Err, "walkie start: %q is not a dispatcher walkie can launch; name one of %s\n", answer, strings.Join(names, ", "))
		return 2, false
	}
	// A new workspace takes the answer when it is made, so nothing is written here.
	if fresh {
		return 0, false
	}
	// A dispatcher the backend no longer sees is cleared first, so a dead one never blocks
	// the new choice.
	if cur, err := wsops.StartDispatcher(c, ctx, w); err == nil {
		w = cur
	}
	if w.DispatcherStage == "uncertain" {
		fmt.Fprintf(c.Err, "walkie start: the dispatcher launch outcome is unknown; check %s before choosing another harness\n", w.Root)
		return 1, false
	}
	if !DispatcherMayRun(c, w) {
		if _, err := wsops.ReplaceDispatcher(c.Dir, w.ID, harness, time.Now()); err != nil {
			fmt.Fprintf(c.Err, "walkie start: %v\n", err)
			return 1, false
		}
		return 0, false
	}
	n := w.DispatcherSession
	if n == 0 {
		// Only a session number can be confirmed, so a dispatcher with none is left alone.
		fmt.Fprintf(c.Err, "walkie start: the dispatcher in terminal %s has no session walkie can confirm; end that agent, then start again\n", w.DispatcherTerminal)
		return 1, false
	}
	if replace != n {
		AskReplace(c, w, harness)
		return 4, false
	}
	return ReplaceLiveDispatcher(c, ctx, w.ID, harness, n), false
}
