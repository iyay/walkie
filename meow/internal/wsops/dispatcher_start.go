package wsops

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"runtime"
	"slices"
	"strings"
	"time"

	"walkie/internal/brief"
	"walkie/internal/clienv"
	"walkie/internal/installer"
	"walkie/internal/launcher"
	"walkie/internal/platform"
	"walkie/internal/statedir"
	"walkie/internal/terminals"
	"walkie/internal/workspaces"
)

// ErrCreationRefused marks a provisioning the group creation guard refused.
var ErrCreationRefused = errors.New("group creation refused")

// DispatcherWord says what the workspace's dispatcher is doing, from the record and the
// bound session's own files: running or paused for a bound session, starting for a launch that
// has not bound yet or one gone quiet with its terminal on record, and missing for anything
// else.
func DispatcherWord(c *clienv.Env, w workspaces.Workspace) string {
	if w.Dispatcher == statedir.NoDispatcher {
		return statedir.NoDispatcher
	}
	if n := w.DispatcherSession; n > 0 {
		if clienv.Paused(c, n) {
			return "paused"
		}
		if SessionLive(c.SessionDir(n), time.Now()) {
			return "running"
		}
		// A quiet session is not proof the agent ended: with its terminal on record it may
		// still run, so the user is asked to check it.
		if w.DispatcherTerminal != "" {
			return "starting"
		}
		return "missing"
	}
	if w.DispatcherTerminal != "" || w.DispatcherStage == "started" || w.DispatcherStage == "uncertain" {
		return "starting"
	}
	return "missing"
}

// ReportDispatcher tells a session that joined a workspace what its dispatcher is doing. It
// goes to stderr: stdout carries only the session number, which callers read.
func ReportDispatcher(c *clienv.Env, n int, id string) {
	w, err := workspaces.LoadIn(c.Dir, id)
	if err != nil {
		return
	}
	word := DispatcherWord(c, w)
	switch word {
	case "starting":
		fmt.Fprintf(c.Err, "session #%d joined workspace %s as a worker; dispatcher starting, check it with walkie workspace status\n", n, id)
	case "missing":
		fmt.Fprintf(c.Err, "session #%d joined workspace %s as a worker; dispatcher missing, check it with walkie workspace status\n", n, id)
	default:
		fmt.Fprintf(c.Err, "session #%d joined workspace %s as a worker; dispatcher %s\n", n, id, word)
	}
}

// StartDispatcher is the reconcile a start runs before it decides to launch a dispatcher. A
// test replaces it, so the decision is covered without a real terminal backend.
var StartDispatcher = func(c *clienv.Env, ctx context.Context, w workspaces.Workspace) (workspaces.Workspace, error) {
	return ReconcileForStart(c, ctx, w)
}

// ReconcileForStart clears a dispatcher record whose terminal the backend no longer sees, the
// way workspace init does, and hands back the record as it stands. A record whose terminal is
// still there is left alone; an unreadable backend proves nothing and changes nothing.
func ReconcileForStart(c *clienv.Env, ctx context.Context, w workspaces.Workspace) (workspaces.Workspace, error) {
	// Workers whose process is proven gone go first, so no start keeps them for ever.
	// A failed sweep only warns, as in the status: the dispatcher check below matters more.
	if swept, err := forgetGoneWorkers(c.Dir, w); err != nil {
		fmt.Fprintf(c.Err, "walkie start: cannot forget gone workers: %v\n", err)
	} else {
		w = swept
	}
	place, err := terminals.LoadPlaceIn(c.Dir, w.ID)
	if err != nil {
		return w, err
	}
	backend, err := terminals.BackendFor(w.Backend, terminals.RealTermRun)
	if err != nil {
		return w, err
	}
	return ReconcileDispatcher(ctx, c.Dir, w, backend, place)
}

// forgetGoneWorkers drops every worker entry WorkerGone proves gone, under the record lock.
// Each entry is checked on its own, so one that cannot be checked never keeps a gone one. It
// writes only when it drops something, and it never touches the dispatcher record.
func forgetGoneWorkers(state string, w workspaces.Workspace) (workspaces.Workspace, error) {
	if !slices.ContainsFunc(w.Workers, WorkerGone) {
		return w, nil
	}
	return workspaces.Update(state, w.ID, func(cur *workspaces.Workspace) {
		cur.Workers = slices.DeleteFunc(slices.Clone(cur.Workers), WorkerGone)
	})
}

// CheckDispatcherLaunch is what a start needs before it makes a workspace with a dispatcher: a
// launch command, a usable backend and, when the dispatcher still has to launch, its program.
func CheckDispatcherLaunch(c *clienv.Env, ws workspaces.Workspace) error {
	cfg, err := launcher.LaunchCommands(c.Dir)
	if err != nil {
		return err
	}
	if _, ok := cfg.Command(ws.Dispatcher); !ok {
		return fmt.Errorf("no launch command for %s, so no workspace was made", brief.OrUnknown(ws.Dispatcher))
	}
	if _, err := terminals.BackendFor(ws.Backend, terminals.RealTermRun); err != nil {
		return fmt.Errorf("no terminal backend %s, so no workspace was made: %v", ws.Backend, err)
	}
	// A record with a dispatcher launches nothing, so it needs no program.
	prog := terminals.BackendPrograms[ws.Backend]
	launches := ws.DispatcherSession == 0 && ws.DispatcherTerminal == ""
	if _, err := terminals.LoadRexServer(c.Dir); prog == "rex" && err == nil {
		// The recorded server names the program in full, so PATH does not matter here.
		prog = ""
	}
	if prog != "" && launches {
		if _, err := platform.LookProgram(prog); err != nil {
			hint := ""
			if prog == "tmux" {
				hint = "; install tmux with " + tmuxHint()
			}
			return fmt.Errorf("%s is not on PATH, so no workspace was made (%v)%s", prog, err, hint)
		}
	}
	return nil
}

// tmuxHint is the command that installs tmux here, the same one the install would offer.
func tmuxHint() string {
	if cmd := installer.TmuxInstallCommand(runtime.GOOS, exec.LookPath); cmd != nil {
		return strings.Join(cmd, " ")
	}
	return "your package manager"
}
