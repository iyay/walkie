package chatgroups

import (
	"errors"
	"fmt"
	"os"
	"time"

	"walkie/internal/clienv"
	"walkie/internal/harnessrt"
	"walkie/internal/workspaces"
)

// UseNativeClaim lets a start bind as the child a native launch asked for. The stored claim must
// still wait for a native child of this harness, in the app the launch went to, and this start
// must not be its source. Then the start takes the group the same way a terminal launch's agent
// does, so the role and launch variables come from the claim, never from what the caller set.
func UseNativeClaim(c *clienv.Env, ident harnessrt.Identity, claim string) error {
	group, launch, err := harnessrt.ParseNativeClaim(claim)
	if err != nil {
		return err
	}
	p, err := LoadPendingGroup(c.Dir, group)
	switch {
	case err != nil:
		return errors.New("no group waits for this launch")
	case p.Dead || p.Launch != launch || p.Native == nil:
		return errors.New("not a native launch this group is waiting for")
	case time.Since(p.ClaimedAt) > PendingGrace:
		return errors.New("this group's launch claim has expired")
	case p.Native.Harness != ident.Name:
		return fmt.Errorf("this launch is for %s, not %s", p.Native.Harness, ident.Name)
	case ident.ID == "" || ident.ID == p.Native.SourceID:
		return errors.New("only the new conversation the launch made can bind it")
	}
	if app, ok := harnessrt.DetectNativeApp(ident.Name); !ok || app != p.Native.App {
		return fmt.Errorf("this start does not run inside %s, where the launch went", p.Native.App.Path)
	}
	w, err := workspaces.LoadIn(c.Dir, p.Workspace)
	if err != nil {
		return err
	}
	if w.Removing {
		return workspaces.ErrRemoving(w.ID)
	}
	// A start is one short process, so setting its own variables is how the claim reaches the
	// workspace join below without a second path through it.
	for key, value := range map[string]string{"WALKIE_WORKSPACE": p.Workspace, "WALKIE_ROLE": "worker", "WALKIE_LAUNCH": launch, "WALKIE_GROUP": group} {
		if err := os.Setenv(key, value); err != nil {
			return err
		}
	}
	return nil
}
