package phonestart

import (
	"os"
	"strings"

	"walkie/internal/clienv"
	"walkie/internal/ownership"
	"walkie/internal/statedir"
	"walkie/internal/terminals"
	"walkie/internal/workspaces"
)

// InternalStart says whether walkie itself launched this start for its workspace, so it
// inherits the saved dispatcher and is never asked. The launch variables alone prove nothing,
// since any shell can set them. Each proof checks them against what the workspace recorded:
// a worker's launch token on its worker list, or a dispatcher that runs below the launch
// process on record, with the same start time so a reused pid does not count. bound is the
// session this harness already owns, or 0: the workspace's own bound dispatcher coming back
// is proof too. A native launch claim was checked against its waiting group before this.
// managed says the start is a workspace launch, which owns its dispatcher itself.
func InternalStart(c *clienv.Env, launchClaim string, bound int) (internal, managed bool) {
	id := strings.TrimSpace(os.Getenv("WALKIE_WORKSPACE"))
	if id != "" {
		if w, err := workspaces.LoadIn(c.Dir, id); err == nil && LaunchedBy(w, bound) {
			return true, true
		}
	}
	// A native claim is a workspace launch too, so like the others it brings no dispatcher up.
	return launchClaim != "", launchClaim != ""
}

// LaunchedBy checks this process against the workspace's own launch records.
func LaunchedBy(w workspaces.Workspace, bound int) bool {
	// A launch from before the rename still names the old role.
	switch statedir.CanonicalRole(os.Getenv("WALKIE_ROLE")) {
	case "worker":
		token := workspaces.EnvLaunch()
		return token != "" && w.WorkerIndex(token) >= 0
	case "dispatcher":
		if bound != 0 && bound == w.DispatcherSession {
			return true
		}
		launch := ownership.Record{Pid: w.DispatcherPID, Start: w.DispatcherStart}
		if launch.Pid <= 0 || launch.Start == 0 {
			// Some backends cannot read the pid they started, like Terminal.app. Then the
			// pending launch itself is the record: a terminal on record that no session has
			// bound yet, for this same harness.
			return w.DispatcherSession == 0 && w.DispatcherTerminal != "" && w.DispatcherStage == "started" &&
				strings.TrimSpace(os.Getenv("WALKIE_HARNESS")) == w.Dispatcher
		}
		if alive, _ := ownership.State(launch); !alive {
			return false
		}
		return terminals.RunsBelow(os.Getpid(), launch.Pid)
	}
	return false
}
