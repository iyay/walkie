package wsops

import (
	"context"
	"fmt"
	"os"
	"slices"
	"strings"

	"walkie/internal/clienv"
	"walkie/internal/ownership"
	"walkie/internal/terminals"
	"walkie/internal/workspaces"
)

// dispatcherProvedGone says whether the dispatcher on record has a process walkie can prove
// is gone: its pid is free, or another process that started at another time holds it. With no
// pid, or a process walkie cannot check, it is not proved gone.
func dispatcherProvedGone(w workspaces.Workspace) bool {
	if w.DispatcherTerminal == "" || w.DispatcherPID <= 0 || w.DispatcherStart == 0 {
		return false
	}
	alive, why := ownership.State(ownership.Record{Pid: w.DispatcherPID, Start: w.DispatcherStart})
	return !alive && why == ""
}

// forgetGoneDispatcher clears the terminal of a dispatcher proved gone, under the record lock.
// It clears nothing when the record now names another process, since a new launch may run.
func forgetGoneDispatcher(dir string, w workspaces.Workspace) (workspaces.Workspace, error) {
	return workspaces.Update(dir, w.ID, func(cur *workspaces.Workspace) {
		if cur.DispatcherPID != w.DispatcherPID || cur.DispatcherStart != w.DispatcherStart {
			return
		}
		cur.DispatcherTerminal, cur.DispatcherPID, cur.DispatcherStart, cur.DispatcherStage = "", 0, 0, ""
		cur.DispatcherPlace = workspaces.TerminalPlace{}
	})
}

// WorkspaceBackendStep moves this folder's workspace to another terminal. A running worker keeps
// the terminal it started in, so its entry and its place stay on the old backend. A dispatcher
// has no such entry, so a running one has to stop first.
func WorkspaceBackendStep(c *clienv.Env, ctx context.Context, args []string) int {
	if len(args) != 1 || !terminals.KnownBackend(args[0]) {
		fmt.Fprintf(c.Err, "usage: walkie workspace backend <backend>; name one of %s\n", strings.Join(terminals.Backends, ", "))
		return 2
	}
	backend := args[0]
	fail := func(format string, a ...any) int {
		fmt.Fprintf(c.Err, "walkie workspace backend: "+format+"\n", a...)
		return 1
	}
	dir, err := os.Getwd()
	if err != nil {
		return fail("%v", err)
	}
	found, err := workspaces.For(dir)
	if err != nil {
		return fail("%v", err)
	}
	w, err := workspaces.LoadIn(c.Dir, found.ID)
	if err != nil {
		return fail("no workspace for this folder: %v", err)
	}
	gone := dispatcherProvedGone(w)
	if (w.DispatcherTerminal != "" && !gone) || w.DispatcherStage == "uncertain" {
		return fail("the dispatcher may still run; stop it first with walkie agent stop")
	}
	var server terminals.RexServer
	if backend == "rex" {
		if server, err = terminals.RexServerFromEnv(); err != nil {
			return fail("%v", err)
		}
		if _, err := terminals.RealTermRun(ctx, []string{server.Program, "--autostart=false", "-S", server.Socket, "ls"}, ""); err != nil {
			return fail("cannot reach Rex: %v", err)
		}
		if err := terminals.SaveRexServer(c.Dir, server); err != nil {
			return fail("%v", err)
		}
	}
	if gone {
		if w, err = forgetGoneDispatcher(c.Dir, w); err != nil {
			return fail("%v", err)
		}
		// A launch that came in meanwhile changed the record, even before it has a terminal.
		if w.DispatcherTerminal != "" || w.DispatcherPID != 0 || w.DispatcherStage == "uncertain" {
			return fail("the dispatcher may still run; stop it first with walkie agent stop")
		}
	}
	if backend == w.Backend {
		// Rex can move to another address, and this is how a record catches up with it.
		if backend == "rex" {
			if err := refreshRexPlace(c, w, server); err != nil {
				return fail("%v", err)
			}
		}
		fmt.Fprintln(c.Out, backend)
		return 0
	}
	if err := SwapWorkspaceBackend(c, w, backend); err != nil {
		return fail("%v", err)
	}
	// A place that comes back holds the address from when it was parked, not the one just proved.
	if backend == "rex" {
		if err := refreshRexPlace(c, w, server); err != nil {
			return fail("%v", err)
		}
	}
	fmt.Fprintln(c.Out, backend)
	return 0
}

func refreshRexPlace(c *clienv.Env, w workspaces.Workspace, server terminals.RexServer) error {
	place, err := terminals.LoadPlaceIn(c.Dir, w.ID)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	if err == nil {
		place.Socket, place.Program = server.Socket, server.Program
		if err := terminals.SavePlaceIn(c.Dir, place); err != nil {
			return err
		}
	}
	return refreshRexCopies(c.Dir, w.ID, server)
}

// refreshRexCopies moves the other records that hold the Rex address to the new one: the
// workspace's saved Rex space, and the place each agent in Rex saved for itself. The sessions
// are the same; only the way to reach them moved, so a stale copy would talk to a dead server.
func refreshRexCopies(dir, wsID string, server terminals.RexServer) error {
	// A launch may replace a closed space right now; the lock keeps this from writing the old
	// session back over it.
	unlock, err := workspaces.LockFile(dir, wsID, terminals.RexSpaceLock)
	if err != nil {
		return err
	}
	defer unlock()
	dest, err := terminals.LoadRexSpace(dir, wsID)
	switch {
	case err == nil:
		dest.Socket, dest.Program = server.Socket, server.Program
		if err := terminals.SaveRexSpace(dir, dest); err != nil {
			return err
		}
	case !os.IsNotExist(err):
		return err
	}
	moved := func(p workspaces.TerminalPlace) workspaces.TerminalPlace {
		if p.Backend == "rex" {
			p.Socket, p.Program = server.Socket, server.Program
		}
		return p
	}
	_, err = workspaces.Update(dir, wsID, func(cur *workspaces.Workspace) {
		workers := make([]workspaces.WorkerEntry, len(cur.Workers))
		for i, e := range cur.Workers {
			e.Place = moved(e.Place)
			workers[i] = e
		}
		cur.Workers = workers
		cur.DispatcherPlace = moved(cur.DispatcherPlace)
	})
	return err
}

// SwapWorkspaceBackend makes backend the workspace's own. The plain place file always belongs to
// the workspace's backend, so the old one moves aside and a place this workspace used before
// comes back. A worker's entry names its backend only while that differs from the workspace's.
// The old place is parked first: the record names that file, so it must exist before the record
// moves. A failure up to the record write leaves the workspace as it was.
func SwapWorkspaceBackend(c *clienv.Env, w workspaces.Workspace, backend string) error {
	old := w.Backend
	current, err := terminals.LoadPlaceIn(c.Dir, w.ID)
	hasCurrent := err == nil
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	parked, err := terminals.LoadPlaceFor(c.Dir, w, backend)
	hasParked := err == nil
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	if hasCurrent {
		current.Backend = old
		if err := terminals.SavePlaceFor(c.Dir, current, backend); err != nil {
			return fmt.Errorf("cannot keep the old terminal record: %w", err)
		}
	}
	if _, err := workspaces.Update(c.Dir, w.ID, func(cur *workspaces.Workspace) {
		cur.Backend = backend
		cur.Workers = slices.Clone(cur.Workers)
		for i := range cur.Workers {
			switch cur.Workers[i].Backend {
			case "":
				cur.Workers[i].Backend = old
			case backend:
				cur.Workers[i].Backend = ""
			}
		}
	}); err != nil {
		return err
	}
	path, err := terminals.PlacePathIn(c.Dir, w.ID)
	if err != nil {
		return err
	}
	if hasParked {
		// The file it came from goes too, so no stale twin stays beside the plain one.
		parked.Backend = backend
		if err := terminals.SavePlaceIn(c.Dir, parked); err != nil {
			return err
		}
		path = strings.TrimSuffix(path, ".json") + "." + backend + ".json"
	}
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}
