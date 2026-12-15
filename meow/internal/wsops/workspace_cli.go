package wsops

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	"walkie/internal/clienv"
	"walkie/internal/harnesskit"
	"walkie/internal/platform"
	"walkie/internal/statedir"
	"walkie/internal/terminals"
	"walkie/internal/wire"
	"walkie/internal/workspaces"
)

// These are the dispatcher and terminal choices `walkie workspace init` records, and the
// terminal containers it starts agents in. A launch is reported by the stage it reached, never
// as ready: registration and readiness stay separate facts.

// WorkspaceCommand runs the workspace setup and status commands.
func WorkspaceCommand(c *clienv.Env, ctx context.Context, args []string) int {
	usage := func() int {
		fmt.Fprintf(c.Err, "usage: walkie workspace init --dispatcher <harness> [--backend %s]\n       walkie workspace backend <backend>\n       walkie workspace status\n       walkie workspace remove [--workspace <id>] [--yes]\n", strings.Join(terminals.Backends, "|"))
		return 2
	}
	if len(args) == 0 {
		return usage()
	}
	switch args[0] {
	case "status":
		if len(args) != 1 {
			return usage()
		}
		return WorkspaceStatus(c)
	case "dispatcher", "coordinator":
		return WorkspaceDispatcherCommand(c, ctx, args[1:])
	case "backend":
		return WorkspaceBackendStep(c, ctx, args[1:])
	case "remove":
		return WorkspaceRemove(c, ctx, args[1:], usage)
	case "init":
		dispatcher, backend := "", ""
		for i := 1; i < len(args); i++ {
			switch {
			case (args[i] == "--dispatcher" || args[i] == "--coordinator") && i+1 < len(args):
				i++
				if dispatcher != "" && dispatcher != args[i] {
					fmt.Fprintln(c.Err, "walkie workspace init: conflicting dispatcher choices")
					return 2
				}
				dispatcher = args[i]
			case args[i] == "--backend" && i+1 < len(args):
				i++
				backend = args[i]
			default:
				return usage()
			}
		}
		noneByInstall := false
		if dispatcher == "" {
			// The install saying none is the one way to make a workspace with no dispatcher.
			none, err := workspaces.SavedNoDispatcher(c.Dir)
			if err != nil {
				fmt.Fprintf(c.Err, "walkie workspace init: %v\n", err)
				return 1
			}
			if !none {
				fmt.Fprintf(c.Err, "walkie workspace init: choose a dispatcher harness: %s\n", harnesskit.HarnessNames())
				return 2
			}
			dispatcher, noneByInstall = statedir.NoDispatcher, true
		}
		if !noneByInstall && harnesskit.ShortFor(dispatcher) == harnesskit.ShortFor("Agent") && dispatcher != "Agent" {
			fmt.Fprintf(c.Err, "walkie workspace init: unknown harness %q; name one of %s\n", dispatcher, harnesskit.HarnessNames())
			return 2
		}
		// With no dispatcher there is nothing to run, so no terminal is recorded unless asked for.
		if backend == "" && !noneByInstall {
			backend = CallerBackend()
		}
		if backend != "" && !terminals.KnownBackend(backend) {
			fmt.Fprintf(c.Err, "walkie workspace init: unknown backend %q; name one of %s\n", backend, strings.Join(terminals.Backends, ", "))
			return 2
		}
		return workspaceInit(c, ctx, dispatcher, backend)
	}
	return usage()
}

// workspaceInit records this folder's workspace and asks the daemon to provision its community.
// A record that already exists keeps its choices: changing the dispatcher is its own explicit
// command, so a second init never rewrites what the first one saved.
func workspaceInit(c *clienv.Env, ctx context.Context, dispatcher, backend string) int {
	// The daemon does the provisioning, so it is started the way every other command starts it.
	if err := c.Ensure(ctx); err != nil {
		if errors.Is(err, platform.ErrMeowOff) {
			// The error names the reason when the daemon turned itself off.
			fmt.Fprintln(c.Err, err.Error())
			return 1
		}
		fmt.Fprintln(c.Err, "walkie workspace init: no daemon: "+err.Error())
		return 1
	}
	dir, err := os.Getwd()
	if err != nil {
		fmt.Fprintf(c.Err, "walkie workspace init: %v\n", err)
		return 1
	}
	ws, err := workspaces.For(dir)
	if err != nil {
		fmt.Fprintf(c.Err, "walkie workspace init: %v\n", err)
		return 1
	}
	have, err := workspaces.LoadIn(c.Dir, ws.ID)
	switch {
	case err == nil:
		ws = have
	case !os.IsNotExist(err):
		// A record that cannot be read may still name a community and a running dispatcher,
		// so it is never replaced by a blank one.
		fmt.Fprintf(c.Err, "walkie workspace init: workspace %s cannot be read: %v\n", ws.ID, err)
		return 1
	default:
		ws.Dispatcher = dispatcher
		ws.Backend = backend
		if backend == "rex" {
			server, err := terminals.RexServerFromEnv()
			if err == nil {
				err = terminals.SaveRexServer(c.Dir, server)
			}
			if err != nil {
				fmt.Fprintf(c.Err, "walkie workspace init: %v\n", err)
				return 1
			}
		}
		saved, _, err := CreateWorkspaceIfNone(c.Dir, ws)
		if err != nil {
			fmt.Fprintf(c.Err, "walkie workspace init: cannot save workspace %s: %v\n", ws.ID, err)
			return 1
		}
		ws = saved
	}
	resp, why := c.AskText(wire.Request{Cmd: "workspaceprovision", To: ws.ID, Parts: map[string]string{"root": ws.Root}})
	if !resp.OK {
		// Whatever the daemon already recorded is still the truth, so it is shown after the error.
		fmt.Fprintf(c.Err, "walkie workspace init: %s\n", why)
		if saved, err := workspaces.LoadIn(c.Dir, ws.ID); err == nil {
			PrintWorkspace(c, saved)
		}
		return 1
	}
	saved, err := workspaces.LoadIn(c.Dir, ws.ID)
	if err != nil {
		fmt.Fprintf(c.Err, "walkie workspace init: %v\n", err)
		return 1
	}
	PrintWorkspace(c, LaunchWorkspace(c, ctx, saved))
	return 0
}
