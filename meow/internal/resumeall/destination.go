package resumeall

import (
	"context"
	"fmt"
	"os"

	"walkie/internal/harnessrt"
	"walkie/internal/terminals"
	"walkie/internal/workspaces"
)

// RecoveryTerminal is the terminal check a reconcile needs: whether the terminal a claim
// launched still runs its process. A backend that cannot tell is unknown, never gone.
func RecoveryTerminal(caller terminals.Backend) func(ctx context.Context, claim RecoveryClaim) harnessrt.OwnerLive {
	return func(ctx context.Context, claim RecoveryClaim) harnessrt.OwnerLive {
		backend := caller
		if caller == nil || claim.Place.Backend != caller.Name() {
			var err error
			if backend, err = terminals.BackendFor(claim.Place.Backend, terminals.RealTermRun); err != nil {
				return harnessrt.OwnerUnknown
			}
		}
		ready, err := backend.Ready(ctx, claim.Place, claim.Terminal)
		switch {
		case err != nil:
			return harnessrt.OwnerUnknown
		case ready:
			return harnessrt.OwnerAlive
		}
		return harnessrt.OwnerGone
	}
}

// SavedDestination is where session n last ran, from its workspace record: the dispatcher's
// place, or its worker entry's place and backend, and the pane it ran in. Only Herdr keeps its
// own destination on recovery; any other known backend comes back in the caller's terminal, so
// its place is not returned. A backend this build cannot run is an error that names it, never
// moved to the caller's terminal.
func SavedDestination(state string, w workspaces.Workspace, n int) (workspaces.TerminalPlace, string, error) {
	var place workspaces.TerminalPlace
	var backend, pane string
	switch i := w.WorkerOf(n); {
	case n > 0 && w.DispatcherSession == n:
		place, backend, pane = w.DispatcherPlace, w.Backend, w.DispatcherTerminal
	case i >= 0:
		e := w.Workers[i]
		place, backend, pane = e.Place, e.Backend, e.Terminal
		if backend == "" {
			backend = w.Backend
		}
	default:
		return workspaces.TerminalPlace{}, "", nil
	}
	if place.Backend != "" {
		backend = place.Backend
	}
	if _, ok := terminals.Factories[backend]; !ok && backend != "" {
		return workspaces.TerminalPlace{}, "", fmt.Errorf("it ran in %q, which this build cannot recover into", backend)
	}
	if !KeepsItsHerdr(backend) {
		return workspaces.TerminalPlace{}, "", nil
	}
	// An older record saved no place of its own; the workspace's Herdr record is its fallback.
	if place.Container == "" {
		recorded, err := terminals.LoadPlaceFor(state, w, backend)
		if err != nil && !os.IsNotExist(err) {
			return workspaces.TerminalPlace{}, "", err
		}
		place = recorded
	}
	if place.Workspace == "" {
		place = terminals.NewPlace(state, w, backend)
	}
	place.Backend = backend
	return place, pane, nil
}

// KeepsItsHerdr says whether a backend is one of the two Herdr products, whose sessions come back
// in that same product and server instead of the caller's terminal. The TUI and the app never
// stand in for each other.
func KeepsItsHerdr(backend string) bool { return backend == "herdr" || backend == "herdr-app" }
