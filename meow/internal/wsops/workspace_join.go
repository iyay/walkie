package wsops

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	"walkie/internal/chatgroups"
	"walkie/internal/clienv"
	"walkie/internal/installer"
	"walkie/internal/statedir"
	"walkie/internal/terminals"
	"walkie/internal/wire"
	"walkie/internal/workspaces"
)

// WorkspaceForStart is the workspace a fresh start joins as a worker, or "" for a legacy
// session. A fully made workspace is joined whatever its folder kind and layout. Only on a
// machine set to By project is a missing or half-made one provisioned first, in a Git
// repository or in a plain folder. The home folder, the temp folder, Downloads and Desktop
// themselves never get one. Most reasons it cannot be made only warn: the caller still gets a
// session. The group creation guard is the exception, since while it refuses no group can be
// made at all, so its refusal is returned and fails the start. A managed launch names its own
// workspace, so it gets "" here. dispatcher is the user's answer for a workspace this start
// makes.
func WorkspaceForStart(c *clienv.Env, ctx context.Context, harness, dispatcher string, self bool) (string, error) {
	if strings.TrimSpace(os.Getenv("WALKIE_WORKSPACE")) != "" {
		return "", nil
	}
	cwd, err := os.Getwd()
	if err != nil {
		return "", nil
	}
	found, err := workspaces.For(cwd)
	if err != nil {
		return "", nil
	}
	w, err := workspaces.LoadIn(c.Dir, found.ID)
	if err != nil && !os.IsNotExist(err) {
		fmt.Fprintf(c.Err, "workspace %s cannot be read, so this session stays legacy: %v\n", found.ID, err)
		return "", nil
	}
	// A workspace on its way out takes no one. Failing here, not staying legacy, is on purpose.
	if err == nil && w.Removing {
		return "", workspaces.ErrRemoving(w.ID)
	}
	if err == nil && Provisioned(w) {
		return w.ID, nil
	}
	if installer.Layout(c) != installer.LayoutByProject {
		if err == nil {
			fmt.Fprintf(c.Err, "workspace %s is not finished, so this session stays legacy; run walkie workspace init to finish it\n", w.ID)
		}
		return "", nil
	}
	if TooBroadForWorkspace(found) {
		fmt.Fprintf(c.Err, "walkie start: no workspace in %s, it holds too much to be one project; this session stays legacy\n", found.Root)
		return "", nil
	}
	if err := provisionForStart(c, ctx, harness, dispatcher, found, self); err != nil {
		if errors.Is(err, ErrCreationRefused) {
			return "", err
		}
		fmt.Fprintf(c.Err, "walkie start: %v; this session stays legacy\n", err)
		return "", nil
	}
	if w, err := workspaces.LoadIn(c.Dir, found.ID); err == nil && Provisioned(w) {
		return w.ID, nil
	}
	return "", nil
}

// EnsureDispatcher brings the folder's workspace dispatcher up for any start: the same
// reconcile init uses clears a record whose terminal is gone, and when nothing is left this
// start launches one. A folder with no ready workspace and a workspace being removed are left
// alone. The caller skips this for a proven workspace launch, which owns its dispatcher, so a
// launch variable alone never decides it. A failure only warns.
func EnsureDispatcher(c *clienv.Env, ctx context.Context) {
	cwd, err := os.Getwd()
	if err != nil {
		return
	}
	found, err := workspaces.For(cwd)
	if err != nil {
		return
	}
	w, err := workspaces.LoadIn(c.Dir, found.ID)
	// A workspace made with none has no dispatcher to bring up or check.
	if err != nil || w.Removing || !Provisioned(w) || w.Dispatcher == statedir.NoDispatcher {
		return
	}
	if cur, recErr := StartDispatcher(c, ctx, w); recErr == nil {
		w = cur
	} else if w.DispatcherTerminal != "" {
		fmt.Fprintf(c.Err, "walkie start: cannot check the dispatcher terminal %s: %v\n", w.DispatcherTerminal, recErr)
	}
	if !DispatcherPresent(c.Dir, w) {
		_, _ = LaunchWorkspaceAs(c, ctx, w, "walkie start", c.Err, true)
	}
}

// provisionForStart makes this repository's workspace the way workspace init does and launches
// its dispatcher without waiting for it to register, since the caller is the worker. A missing record takes the
// dispatcher the user chose for this start and runs it in a background tmux session; a half-made one
// keeps its own dispatcher and backend and continues from its stage. Nothing is created unless
// the caller is a named harness, the dispatcher has a launch command and the backend is
// usable. An error means the caller stays legacy, except ErrCreationRefused.
func provisionForStart(c *clienv.Env, ctx context.Context, harness, dispatcher string, ws workspaces.Workspace, self bool) error {
	if harness == "" || harness == "Agent" {
		return errors.New("this shell runs no named harness, so no workspace was made")
	}
	have, err := workspaces.LoadIn(c.Dir, ws.ID)
	fresh := os.IsNotExist(err)
	switch {
	case err == nil:
		ws = have
	case !fresh:
		return fmt.Errorf("workspace %s cannot be read: %w", ws.ID, err)
	default:
		// The install's saved harness is only the suggestion the user saw. Without their
		// answer no workspace is made, so a start never picks a dispatcher by itself.
		ws.Dispatcher = dispatcher
		if ws.Dispatcher == "" {
			// Only the install saying none makes a workspace with no dispatcher; the saved
			// harness is never taken as the answer.
			none, err := workspaces.SavedNoDispatcher(c.Dir)
			if err != nil {
				return err
			}
			if !none {
				return errors.New("no dispatcher harness was chosen, so no workspace was made; run walkie start --dispatcher <harness>")
			}
			ws.Dispatcher = statedir.NoDispatcher
		}
		// No dispatcher means no terminal to run it in. A caller that dispatches itself already
		// runs in its own terminal.
		if ws.Dispatcher != statedir.NoDispatcher {
			ws.Backend = "tmux"
			if self {
				ws.Backend = CallerBackend()
			}
		}
	}
	// A workspace made with none needs no launch command, no terminal backend and no program.
	// A caller that dispatches itself launches nothing, so it needs none of them either.
	if ws.Dispatcher != statedir.NoDispatcher && !self {
		if err := CheckDispatcherLaunch(c, ws); err != nil {
			return err
		}
	}
	if fresh {
		saved, _, err := CreateWorkspaceIfNone(c.Dir, ws)
		if err != nil {
			return fmt.Errorf("cannot save workspace %s: %w", ws.ID, err)
		}
		ws = saved
	}
	if resp, why := c.AskText(wire.Request{Cmd: "workspaceprovision", To: ws.ID, Parts: map[string]string{"root": ws.Root}}); !resp.OK {
		if chatgroups.GuardRefused(why) {
			return fmt.Errorf("%w: %s; check it with walkie group-create status", ErrCreationRefused, why)
		}
		return fmt.Errorf("workspace %s: %s", ws.ID, why)
	}
	saved, err := workspaces.LoadIn(c.Dir, ws.ID)
	if err != nil {
		return err
	}
	// The caller binds itself as the dispatcher once its session exists, so nothing launches.
	if self || saved.DispatcherSession > 0 || saved.DispatcherTerminal != "" {
		return nil
	}
	launched, err := LaunchWorkspaceAs(c, ctx, saved, "walkie start", c.Err, true)
	// A launch that left a terminal on record, an uncertain one included, may be running, so the
	// caller still joins and the start has already warned.
	if err != nil && !errors.Is(err, terminals.ErrUncertain) && launched.DispatcherTerminal == "" {
		return fmt.Errorf("workspace %s has no dispatcher yet; fix the launch, then run walkie workspace init", ws.ID)
	}
	return nil
}
