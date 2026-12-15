package wsops

import (
	"context"
	"fmt"
	"io"
	"strconv"

	"walkie/internal/clienv"
	"walkie/internal/launcher"
	"walkie/internal/statedir"
	"walkie/internal/terminals"
	"walkie/internal/wire"
	"walkie/internal/workspaces"
)

// LaunchWorkspace starts what the workspace still needs. A missing launch command or an
// unavailable backend is reported and left pending: walkie never invents a command, installs a
// harness or picks another backend.
func LaunchWorkspace(c *clienv.Env, ctx context.Context, w workspaces.Workspace) workspaces.Workspace {
	updated, _ := LaunchWorkspaceAs(c, ctx, w, "walkie workspace init", c.Out, false)
	return updated
}

// LaunchWorkspaceAs is LaunchWorkspace for any command. A start passes noWait and its stderr,
// since its stdout carries only the session number. The error is the reason nothing launched
// or the launch failed, so the caller can choose what to do instead.
func LaunchWorkspaceAs(c *clienv.Env, ctx context.Context, w workspaces.Workspace, cmd string, out io.Writer, noWait bool) (workspaces.Workspace, error) {
	// A workspace made with none has no dispatcher to launch, and nothing is pending for it.
	if w.Dispatcher == statedir.NoDispatcher {
		return w, nil
	}
	cfg, err := launcher.LaunchCommands(c.Dir)
	if err != nil {
		fmt.Fprintf(c.Err, "%s: launch pending: %v\n", cmd, err)
		return w, err
	}
	if _, ok := cfg.Command(w.Dispatcher); !ok || w.Dispatcher == "" {
		fmt.Fprintf(c.Err, "%s: launch pending: no launch command for %s in %s\n", cmd, w.Dispatcher, launcher.LaunchConfigPath(c.Dir))
		return w, fmt.Errorf("no launch command for %s", w.Dispatcher)
	}
	backend, err := terminals.BackendFor(w.Backend, terminals.RealTermRun)
	if err != nil {
		fmt.Fprintf(c.Err, "%s: launch pending: %v\n", cmd, err)
		return w, err
	}
	l := &WorkspaceLaunch{State: c.Dir, Backend: backend, Cfg: cfg, NoWait: noWait,
		Bind: func(id string, session int) error {
			resp, why := c.AskText(wire.Request{Cmd: "workspacebind", To: id, Parts: map[string]string{"session": strconv.Itoa(session)}})
			if !resp.OK {
				return fmt.Errorf("%s", why)
			}
			if warning := resp.Parts["pin_warning"]; warning != "" {
				fmt.Fprintf(c.Err, "%s: warning: %s\n", cmd, warning)
			}
			return nil
		},
		Wait: func(ctx context.Context, id, harness, role string) (int, error) {
			return launcher.WaitRegistered(c, ctx, id, harness, role, launcher.LaunchTimeout)
		},
	}
	updated, steps, launchErr := l.RunThenSend(ctx, w)
	for _, step := range steps {
		fmt.Fprintf(out, "launch %s\n", step)
	}
	if launchErr != nil {
		fmt.Fprintf(c.Err, "%s: launch pending: %v\n", cmd, launchErr)
	}
	return updated, launchErr
}
