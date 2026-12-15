package cmdline

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"walkie/internal/clienv"
	"walkie/internal/lifecycle"
	"walkie/internal/platform"
	"walkie/internal/upkeep"
)

// Start at login is opt-in. It writes exactly one user-level service file that walkie owns,
// and on-demand startup keeps working whether or not the service exists.
//
// The plan is separate from applying it, so a later installer can show the change before any
// file is written.

// refreshLogin brings an installed login service to this release, and returns a warning when
// it could not. walkie update runs it from the version folder, so the service is built for
// the entry binary an update puts in place, not for the binary that runs this.
func refreshLogin(home string) []string {
	plan := platform.LoginPlanFor(filepath.Join(home, ".local", "bin", "walkie"))
	warn := func(reason string) []string {
		return []string{fmt.Sprintf("the login service was not refreshed: %s; run `walkie login on` to try again", reason)}
	}
	path, err := upkeep.LoginFile(plan)
	if err != nil {
		return warn(err.Error())
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		// Start at login was never turned on, and an update does not turn it on.
		return nil
	}
	if err != nil {
		return warn(err.Error())
	}
	// A file that starts another binary, or runs on another state folder, was set up for
	// something else. An update must not move the login daemon, so that file stays as it is.
	other := func(mark string) bool { return !strings.Contains(string(data), mark) }
	if string(data) == plan.Content || slices.ContainsFunc(plan.Marks, other) {
		return nil
	}
	// The lines of login on are for a person who ran it. Here only a failure is worth a line.
	var said bytes.Buffer
	if upkeep.LoginOn(&clienv.Env{Out: io.Discard, Err: &said}, plan) != 0 {
		return warn(strings.TrimPrefix(lifecycle.LastPrinted(said.String()), "walkie login: "))
	}
	return nil
}
