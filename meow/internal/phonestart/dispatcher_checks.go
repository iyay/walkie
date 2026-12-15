package phonestart

import (
	"fmt"
	"path/filepath"
	"strconv"
	"time"

	"walkie/internal/brief"
	"walkie/internal/clienv"
	"walkie/internal/harnesskit"
	"walkie/internal/statedir"
	"walkie/internal/workspaces"
	"walkie/internal/wsops"
)

// DispatcherMayRun says whether the workspace's dispatcher may still run: a terminal on
// record, or a bound session that is live. Either one means a second dispatcher would clash.
func DispatcherMayRun(c *clienv.Env, w workspaces.Workspace) bool {
	if w.DispatcherTerminal != "" {
		return true
	}
	n := w.DispatcherSession
	return n != 0 && c.SessionExists(n) && wsops.SessionLive(c.SessionDir(n), time.Now())
}

// AskReplace tells the agent that the user must confirm ending the live dispatcher first.
func AskReplace(c *clienv.Env, w workspaces.Workspace, harness string) {
	n := w.DispatcherSession
	fmt.Fprintf(c.Err, "DISPATCHER REPLACE NEEDS CONFIRMATION: workspace %s is coordinated by session #%d running %s; ask the user, then run walkie %s --dispatcher %s --replace-dispatcher %d to end it and start %s, or walkie %s --dispatcher %s to keep it\n",
		w.ID, n, brief.OrUnknown(w.Dispatcher), clienv.StartVerb(c), strconv.Quote(harness), n, harness, clienv.StartVerb(c), strconv.Quote(w.Dispatcher))
}

// LaunchableDispatchers is every named harness walkie has a launch command for, in the
// usual order, so the user only sees answers that can work.
func LaunchableDispatchers(cfg harnesskit.LaunchConfig) []string {
	var names []string
	for _, h := range harnesskit.HarnessTags {
		if h.Name == "Agent" {
			continue
		}
		if _, ok := cfg.Command(h.Name); ok {
			names = append(names, h.Name)
		}
	}
	return names
}

// LiveDispatcher says whether the workspace's recorded dispatcher is bound to a session that
// runs now: its folder exists, it was seen inside the live window, nothing paused it, and it
// has the dispatcher role. Only then does the start say the dispatcher is live.
func LiveDispatcher(c *clienv.Env, w workspaces.Workspace, fresh bool) (int, bool) {
	n := w.DispatcherSession
	if fresh || n <= 0 || w.Dispatcher == "" || w.Dispatcher == statedir.NoDispatcher || w.DispatcherStage == "uncertain" {
		return 0, false
	}
	// clienv.Live checks the folder, the stop mark and the live window, the way walkie ls does. An
	// idle stop is a pause too, so it asks.
	d := c.SessionDir(n)
	if !clienv.Live(c, n) || statedir.FileExists(filepath.Join(d, "idle")) || !statedir.IsDispatcherRole(d) {
		return 0, false
	}
	return n, true
}
