package wsops

import (
	"context"
	"fmt"
	"os"
	"strings"
	"time"

	"walkie/internal/clienv"
	"walkie/internal/statedir"
	"walkie/internal/terminals"
	"walkie/internal/wire"
	"walkie/internal/workspaces"
)

// reconcileWorkspaceDispatcher clears a stale launch record before the harness changes, so a
// dispatcher the user already ended never blocks the replacement. A record it cannot resolve is
// left alone and the reason is returned, so the caller never prints advice that cannot work.
func reconcileWorkspaceDispatcher(c *clienv.Env, ctx context.Context, id string) error {
	w, err := workspaces.LoadIn(c.Dir, id)
	if err != nil || w.DispatcherTerminal == "" {
		return nil
	}
	place, err := terminals.LoadPlaceIn(c.Dir, id)
	if err != nil {
		return fmt.Errorf("cannot check the dispatcher terminal %s: %w", w.DispatcherTerminal, err)
	}
	backend, err := terminals.BackendFor(w.Backend, terminals.RealTermRun)
	if err != nil {
		return err
	}
	_, err = ReconcileDispatcher(ctx, c.Dir, w, backend, place)
	return err
}

// WorkspaceDispatcherCommand is walkie workspace dispatcher <harness>.
func WorkspaceDispatcherCommand(c *clienv.Env, ctx context.Context, args []string) int {
	if len(args) != 1 {
		fmt.Fprint(c.Err, "usage: walkie workspace dispatcher <harness>\n")
		return 2
	}
	dir, err := os.Getwd()
	if err != nil {
		fmt.Fprintf(c.Err, "walkie workspace dispatcher: %v\n", err)
		return 1
	}
	ws, err := workspaces.For(dir)
	if err != nil {
		fmt.Fprintf(c.Err, "walkie workspace dispatcher: %v\n", err)
		return 1
	}
	if err := reconcileWorkspaceDispatcher(c, ctx, ws.ID); err != nil {
		fmt.Fprintf(c.Err, "walkie workspace dispatcher: %v\n", err)
		return 1
	}
	before, err := workspaces.LoadIn(c.Dir, ws.ID)
	if err != nil {
		fmt.Fprintf(c.Err, "walkie workspace dispatcher: %v\n", err)
		return 1
	}
	w, err := ReplaceDispatcher(c.Dir, ws.ID, args[0], time.Now())
	if err != nil {
		fmt.Fprintf(c.Err, "walkie workspace dispatcher: %v\n", err)
		return 1
	}
	// The channel the old dispatcher was bound to takes the new harness's icon. A workspace
	// with no bound session, or a group that refuses it, only warns: the saved choice stands.
	UpdateDispatcherIcon(c, before, w.Dispatcher)
	fmt.Fprintf(c.Out, "dispatcher %s\n", w.Dispatcher)
	return 0
}

// UpdateDispatcherIcon sets the icon of the group the dispatcher was bound to, so a harness
// change shows on the channel. It never fails the command.
func UpdateDispatcherIcon(c *clienv.Env, before workspaces.Workspace, harness string) {
	if before.DispatcherSession == 0 {
		return
	}
	group := strings.TrimSpace(statedir.SessionFile(statedir.SessionDir(c.Dir, before.DispatcherSession), "group"))
	if group == "" {
		return
	}
	if resp, why := c.AskText(wire.Request{Cmd: "groupphoto", To: group, Parts: map[string]string{"harness": harness}}); !resp.OK {
		fmt.Fprintf(c.Err, "walkie workspace dispatcher: no group icon: %s\n", why)
	}
}

// AgentStartCommand is the dispatcher's launch of one more worker:
// walkie agent start <n> [harness]. The daemon checks the role itself, so this command only
// names the dispatcher's session.
func AgentStartCommand(c *clienv.Env, ctx context.Context, args []string) int {
	if len(args) != 1 && len(args) != 2 {
		fmt.Fprint(c.Err, "usage: walkie agent start <n> [harness]\n")
		return 2
	}
	if _, ok := statedir.ParseSession(args[0]); !ok {
		fmt.Fprint(c.Err, "walkie agent start: the session is a number\n")
		return 2
	}
	parts := map[string]string{"session": args[0]}
	if len(args) == 2 {
		parts["harness"] = args[1]
	}
	resp, why := c.AskText(wire.Request{Cmd: "workspaceagent", Parts: parts})
	if !resp.OK {
		fmt.Fprintf(c.Err, "walkie agent start: %s\n", why)
		return 1
	}
	fmt.Fprintf(c.Out, "%s %s\n", resp.Status, resp.ID)
	return 0
}
