package upkeep

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"walkie/internal/releases"
	"walkie/internal/statedir"
	"walkie/internal/wiring"
)

// UpdateSeams are the outside facts an update needs.
type UpdateSeams struct {
	// daemonRunning says whether a daemon still answers on the state folder's socket.
	DaemonRunning func(dir string) bool
	// stopDaemon stops an idle daemon before its files are replaced.
	StopDaemon func(dir string) error
}

// UpdateOptions is one update request.
type UpdateOptions struct {
	Version string
	// Bundle is a verified local archive; empty means fetch the release.
	Bundle string
	Home   string
	Dir    string
	// Rollback repoints to the previous version instead of installing one.
	Rollback bool
}

// RollbackTarget is the recorded update state when a rollback can happen: a previous version
// is recorded and its binary is still on disk.
func RollbackTarget(home string) (releases.UpdateState, error) {
	state, err := releases.ReadUpdateState(home)
	if err != nil {
		return state, err
	}
	if state.Previous == "" {
		return state, errors.New("no previous version is recorded")
	}
	if _, err := os.Stat(filepath.Join(releases.AppVersionsDir(home), state.Previous, "walkie")); err != nil {
		return state, fmt.Errorf("the previous version %s is gone", state.Previous)
	}
	return state, nil
}

// RollbackUpdate points the entry back at the previous version, whose folder is still there.
func RollbackUpdate(home string, errOut io.Writer) (string, error) {
	state, err := RollbackTarget(home)
	if err != nil {
		return "", err
	}
	if err := ActivateVersion(home, state.Previous, state.Current); err != nil {
		return "", err
	}
	if err := releases.WriteUpdateState(home, releases.UpdateState{Current: state.Previous, Previous: state.Current}); err != nil {
		return "", UndoSwitch(home, state.Current, state.Previous, err)
	}
	PruneVersions(home, []string{state.Previous, state.Current}, errOut)
	return state.Previous, nil
}

// PruneVersions removes every version folder but the ones in keep. It runs only after a
// switch is fully recorded, so a rollback still has its previous version. A folder that
// will not go is reported and skipped: the switch already happened, so it is no failure.
func PruneVersions(home string, keep []string, errOut io.Writer) {
	// An empty name means a version was lost track of. Nothing is safe to remove then.
	if slices.Contains(keep, "") {
		return
	}
	for _, v := range VersionsOnDisk(home) {
		if slices.Contains(keep, v) {
			continue
		}
		if err := os.RemoveAll(filepath.Join(releases.AppVersionsDir(home), v)); err != nil && errOut != nil {
			fmt.Fprintf(errOut, "could not remove old version %s: %v\n", v, err)
		}
	}
}

// VersionsOnDisk lists installed versions, newest last.
func VersionsOnDisk(home string) []string {
	entries, err := os.ReadDir(releases.AppVersionsDir(home))
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range entries {
		if e.IsDir() && !strings.HasPrefix(e.Name(), ".") {
			out = append(out, e.Name())
		}
	}
	sort.Strings(out)
	return out
}

// refreshTimeout is how long the current version's binary may take to refresh its files.
const refreshTimeout = time.Minute

// RefreshFromCurrentVersion asks the binary of the version that now runs to refresh the
// integration files, and returns its warning lines. The binary running this update may be
// another version: only the current one knows its own files and its own built-in text.
func RefreshFromCurrentVersion(ctx context.Context, home string) []string {
	if _, err := os.Stat(wiring.ManifestPath(home)); errors.Is(err, fs.ErrNotExist) && !statedir.FileExists(filepath.Join(home, LoginPlanFor().Path)) {
		// No integration and no login service was installed, so there is nothing to refresh
		// and nothing to say.
		return nil
	}
	state, err := releases.ReadUpdateState(home)
	if err != nil {
		return []string{err.Error()}
	}
	version := state.Current
	ctx, cancel := context.WithTimeout(ctx, refreshTimeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, filepath.Join(releases.AppVersionsDir(home), version, "walkie"), "integrations", "refresh").Output()
	if err != nil {
		reason := err.Error()
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			stderr := strings.TrimSpace(string(exitErr.Stderr))
			// A version from before this command answers with its whole usage text. No line
			// of that is a reason, so say what it means instead.
			if strings.HasPrefix(stderr, "usage: walkie") {
				return []string{fmt.Sprintf("walkie %s is older than the integration refresh, so its integration files were left as they are; run `walkie install` to bring them to %s", version, version)}
			}
			// Any other failure printed its own reason last, so the user sees why, not only
			// the exit code.
			lines := strings.Split(stderr, "\n")
			if last := strings.TrimSpace(lines[len(lines)-1]); last != "" {
				reason += ": " + last
			}
		}
		return []string{fmt.Sprintf("walkie %s could not refresh the integration files (%s); run `walkie install` to try again", version, reason)}
	}
	var warnings []string
	for _, line := range strings.Split(string(out), "\n") {
		if line != "" {
			warnings = append(warnings, line)
		}
	}
	return warnings
}
