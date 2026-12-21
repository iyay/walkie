package phonestart

import (
	"os"
	"strings"
	"time"

	"walkie/internal/chatgroups"
	"walkie/internal/clienv"
	"walkie/internal/ownership"
	"walkie/internal/statedir"
	"walkie/internal/terminals"
	"walkie/internal/workspaces"
	"walkie/internal/wsops"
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
		return launchedWorker(w) >= 0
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

// launchedWorker is the place of this process's launch token on the worker list, or -1.
func launchedWorker(w workspaces.Workspace) int {
	token := workspaces.EnvLaunch()
	if token == "" {
		return -1
	}
	return w.WorkerIndex(token)
}

// NotJoinedReason is what a hook tells an agent that NotJoined says yes about.
const NotJoinedReason = "walkie opened you for a WhatsApp group and you have not joined it yet, so nobody reads this terminal. " +
	"Finish the walkie start from your first prompt now, then ask on WhatsApp with walkie send <n> --ask \"<question>\". " +
	"If that start is already running, just end the turn. If it fails, say here in plain text what it printed."

// NotJoined says this process is an agent walkie opened that has not joined its group yet, so
// a question in its terminal would wait unseen. An agent opened to replace another one proves
// it with a takeover claim that still waits. For any other the workspace record has to prove
// it: the launch token is on the worker list as started, and no session took it. An entry that
// ever had a session stays registered, so an agent whose session was closed, or whose start
// failed after it took a number, is left alone: it has to tell the user what went wrong. Any
// doubt says no, because a wrong yes would keep a question from the user.
func NotJoined(c *clienv.Env) bool {
	if wsops.TakeoverPending(c.Dir, strings.TrimSpace(os.Getenv(wsops.TakeoverEnv)), time.Now()) {
		return true
	}
	if statedir.CanonicalRole(os.Getenv("WALKIE_ROLE")) != "worker" {
		return false
	}
	w, err := workspaces.LoadIn(c.Dir, strings.TrimSpace(os.Getenv("WALKIE_WORKSPACE")))
	if err != nil {
		return false
	}
	i := launchedWorker(w)
	if i < 0 || w.Workers[i].Stage != "started" || w.Workers[i].Session != 0 {
		return false
	}
	// walkie agent start opens an agent with no group of its own; it makes one when it joins.
	if strings.TrimSpace(os.Getenv("WALKIE_GROUP")) == "" {
		return true
	}
	_, claimed := chatgroups.BoundGroup(c, w.ID)
	return claimed
}
