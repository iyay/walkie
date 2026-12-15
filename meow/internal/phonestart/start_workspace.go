package phonestart

import (
	"os"

	"walkie/internal/clienv"
	"walkie/internal/installer"
	"walkie/internal/workspaces"
	"walkie/internal/wsops"
)

// WorkspaceNeedingDispatcher is the workspace this start would join or make, the same way
// wsops.WorkspaceForStart decides it, but without changing anything. fresh means no record exists
// yet. ok is false when the start stays legacy, so no dispatcher applies. A workspace being
// removed comes back with ok false and Removing set, so a caller can refuse before it does
// anything else.
func WorkspaceNeedingDispatcher(c *clienv.Env, caller string) (w workspaces.Workspace, fresh, ok bool) {
	cwd, err := os.Getwd()
	if err != nil {
		return workspaces.Workspace{}, false, false
	}
	found, err := workspaces.For(cwd)
	if err != nil {
		return workspaces.Workspace{}, false, false
	}
	w, err = workspaces.LoadIn(c.Dir, found.ID)
	switch {
	case err == nil && w.Removing:
		// No dispatcher applies to a workspace on its way out. The record still comes back, so
		// the caller sees it is going and refuses instead of going on as legacy.
		return w, false, false
	case err == nil && wsops.Provisioned(w):
		return w, false, true
	case err != nil && !os.IsNotExist(err):
		return workspaces.Workspace{}, false, false
	}
	if installer.Layout(c) != installer.LayoutByProject || wsops.TooBroadForWorkspace(found) {
		return workspaces.Workspace{}, false, false
	}
	if err == nil {
		return w, false, true
	}
	// Only a named harness makes a workspace, so a plain shell is never asked.
	if caller == "" || caller == "Agent" {
		return workspaces.Workspace{}, false, false
	}
	return found, true, true
}
