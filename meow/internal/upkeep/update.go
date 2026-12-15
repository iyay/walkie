package upkeep

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"walkie/internal/clienv"
	"walkie/internal/installer"
	"walkie/internal/platform"
	"walkie/internal/releases"
	"walkie/internal/watching"
)

// update stages, checks and switches one application version.
func update(c *clienv.Env, ctx context.Context, opts UpdateOptions) (string, error) {
	return UpdateWith(c, ctx, opts, UpdateSeams{
		DaemonRunning: func(dir string) bool { return platform.ProbeDaemon(ctx, filepath.Join(dir, "meow.sock")) },
		StopDaemon:    func(string) error { return errors.New("stop the walkie daemon first; it is writing the state") },
	})
}

// UpdateWith is update with its process facts named.
func UpdateWith(c *clienv.Env, ctx context.Context, opts UpdateOptions, seams UpdateSeams) (string, error) {
	home := opts.Home
	if home == "" {
		home = installer.HomeDir()
	}
	dir := opts.Dir
	if dir == "" {
		dir = c.Dir
	}
	// A watched session is a writer, and its replies belong to the version it started with.
	if watched := watching.WatchedSessions(c); len(watched) > 0 {
		return "", fmt.Errorf("session %d is watched; stop it with walkie stop %d before updating", watched[0], watched[0])
	}
	if opts.Rollback {
		// With nothing to roll back to, that is the answer: asking to stop the daemon first
		// would make the user stop it for nothing.
		if _, err := RollbackTarget(home); err != nil {
			return "", err
		}
		// A rollback swaps the binary and helpers too, so the daemon must be stopped first,
		// the same as for an update.
		release, err := platform.HoldStoppedDaemon(dir)
		if err != nil {
			return "", fmt.Errorf("the walkie daemon is still running; stop it before rolling back (%v)", err)
		}
		defer release()
		if seams.DaemonRunning(dir) {
			return "", errors.New("the walkie daemon is still running; stop it before rolling back")
		}
		return RollbackUpdate(home, c.Err)
	}
	state, err := releases.ReadUpdateState(home)
	if err != nil {
		return "", err
	}
	// Everything is staged and checked before the running application is touched.
	var version string
	if opts.Bundle != "" {
		version, err = PlaceVersion(opts.Bundle, home, "")
	} else {
		client := releases.NewClient()
		want := opts.Version
		if want == "" {
			// No version named: the pinned source decides, never a caller.
			if want, err = client.LatestRelease(ctx); err != nil {
				return "", err
			}
		}
		info, err := client.VerifyRelease(ctx, want, releases.CurrentTarget())
		if err != nil {
			return "", err
		}
		staging := filepath.Join(home, ".local", "share", "walkie", "staging")
		archive, err := client.Download(ctx, info, staging)
		if err != nil {
			return "", err
		}
		version, err = PlaceVersion(archive, home, info.Version)
		os.Remove(archive)
		if err != nil {
			return "", err
		}
	}
	if err != nil {
		return "", err
	}
	// Switching to the version already running would record it as its own previous one,
	// and the real previous one could never be rolled back to.
	if version == state.Current {
		return "", fmt.Errorf("walkie %s is already the current version", version)
	}
	// The daemon is a writer too; it must be idle and stopped before its files move. Its lock
	// says so even while its socket is gone, and holding it keeps a new one from starting.
	release, err := platform.HoldStoppedDaemon(dir)
	if err != nil {
		return "", fmt.Errorf("the walkie daemon is still running; stop it before updating (%v)", err)
	}
	defer release()
	if seams.DaemonRunning(dir) {
		return "", errors.New("the walkie daemon is still running; stop it before updating")
	}
	if err := ActivateVersion(home, version, state.Current); err != nil {
		// A failed switch leaves the previous app in place: it is still the current one.
		return "", err
	}
	if err := releases.WriteUpdateState(home, releases.UpdateState{Current: version, Previous: state.Current}); err != nil {
		return "", UndoSwitch(home, state.Current, version, err)
	}
	PruneVersions(home, []string{version, state.Current}, c.Err)
	return version, nil
}

// UpdateCommand runs the update command.
func UpdateCommand(c *clienv.Env, ctx context.Context, args []string) int {
	opts := UpdateOptions{Dir: c.Dir}
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--version":
			if i+1 >= len(args) {
				fmt.Fprint(c.Err, "usage: walkie update [--version <x.y.z>] [--bundle <archive>] [--rollback]\n")
				return 2
			}
			i++
			opts.Version = args[i]
		case "--bundle":
			if i+1 >= len(args) {
				fmt.Fprint(c.Err, "usage: walkie update [--bundle <archive>]\n")
				return 2
			}
			i++
			opts.Bundle = args[i]
		case "--rollback":
			opts.Rollback = true
		default:
			fmt.Fprint(c.Err, "usage: walkie update [--version <x.y.z>] [--bundle <archive>] [--rollback]\n")
			return 2
		}
	}
	version, err := update(c, ctx, opts)
	if err != nil {
		fmt.Fprintf(c.Err, "walkie update: %v\n", err)
		return 1
	}
	// The state file holds the new version now, so the installed files can follow it. A
	// problem here is a warning: the update itself already worked.
	for _, warning := range RefreshFromCurrentVersion(ctx, installer.HomeDir()) {
		fmt.Fprintf(c.Err, "walkie update: %s\n", warning)
	}
	if opts.Rollback {
		fmt.Fprintf(c.Out, "rolled back to %s\n", version)
		return 0
	}
	fmt.Fprintf(c.Out, "walkie %s is installed; the previous version stays on disk\n", version)
	return 0
}
