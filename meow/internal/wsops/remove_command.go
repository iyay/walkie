package wsops

import (
	"context"
	"fmt"
	"slices"

	"walkie/internal/clienv"
	"walkie/internal/harnessrt"
)

// WorkspaceRemove lists the workspace and every session bound to it. With --yes it first
// checks that no other session's agent is at work on screen, and stops before anything
// changes if one is.
func WorkspaceRemove(c *clienv.Env, ctx context.Context, args []string, usage func() int) int {
	opts, ok := ParseRemoveArgs(args)
	if !ok {
		return usage()
	}
	ws, code := ResolveRemoveWorkspace(c, opts.Workspace)
	if code != 0 {
		return code
	}
	// Whether the flag or the folder named it, a dispatcher or worker removes only its own.
	if scope := harnessrt.CallerScope(c); scope.Scoped() && !scope.Workspaces[ws.ID] {
		fmt.Fprintf(c.Err, "walkie workspace remove: workspace %s is not %s; nothing removed.\n", clienv.WorkspaceLabel(c, ws.ID), scope.Label(c))
		return 1
	}
	sessions := BoundSessions(c, ws.ID)
	PrintRemoveListing(c, ctx, ws, sessions)
	if !opts.Yes {
		return 0
	}
	caller := callerSession(c, sessions)
	if active := ActiveSessions(c, ctx, sessions, caller); len(active) > 0 {
		for _, line := range active {
			fmt.Fprintln(c.Err, line)
		}
		fmt.Fprintln(c.Err, "walkie workspace remove: another session still works, so nothing removed")
		return 1
	}
	return RemoveWorkspace(c, ctx, ws, sessions, caller)
}

// callerSession is the bound session this shell's own harness started, or 0. It never
// guesses: with no match, or more than one, every bound session is checked by the guard.
func callerSession(c *clienv.Env, bound []int) int {
	owned, _ := harnessrt.SessionsOwnedBy(c, harnessrt.DetectIdentity())
	var mine []int
	for _, n := range owned {
		if slices.Contains(bound, n) {
			mine = append(mine, n)
		}
	}
	if len(mine) == 1 {
		return mine[0]
	}
	return 0
}
