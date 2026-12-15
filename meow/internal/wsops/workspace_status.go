package wsops

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"walkie/internal/brief"
	"walkie/internal/clienv"
	"walkie/internal/ownership"
	"walkie/internal/statedir"
	"walkie/internal/workspaces"
)

// WorkspaceStatus prints the record of the folder this command runs in.
func WorkspaceStatus(c *clienv.Env) int {
	dir, err := os.Getwd()
	if err != nil {
		fmt.Fprintf(c.Err, "walkie workspace status: %v\n", err)
		return 1
	}
	ws, err := workspaces.For(dir)
	if err != nil {
		fmt.Fprintf(c.Out, "no workspace record for %s: %v\n", dir, err)
		return 1
	}
	saved, err := workspaces.LoadIn(c.Dir, ws.ID)
	if err != nil {
		fmt.Fprintf(c.Out, "no workspace record for %s; run walkie workspace init --dispatcher <harness>\n", ws.Root)
		return 1
	}
	// The status forgets workers whose process is proven gone, so the list shows what is true.
	// A failed write only means the list stays as it was.
	if swept, err := forgetGoneWorkers(c.Dir, saved); err != nil {
		fmt.Fprintf(c.Err, "walkie workspace status: cannot forget gone workers: %v\n", err)
	} else {
		saved = swept
	}
	// A worker group whose start died is handed to prune, so it does not stay for ever.
	if err := SweepStrandedGroups(c.Dir, saved.ID, c.Out); err != nil {
		fmt.Fprintf(c.Err, "walkie workspace status: cannot hand stranded groups to prune: %v\n", err)
	} else if fresh, err := workspaces.LoadIn(c.Dir, saved.ID); err == nil {
		saved = fresh
	}
	PrintWorkspace(c, saved)
	return 0
}

// PrintWorkspace shows what is recorded, which launch stage was reached, and what is still
// missing.
func PrintWorkspace(c *clienv.Env, w workspaces.Workspace) {
	fmt.Fprintf(c.Out, "workspace %s %s\n", w.ID, w.Name)
	fmt.Fprintf(c.Out, "root %s (%s)\n", w.Root, w.Kind)
	if w.Community != "" {
		fmt.Fprintf(c.Out, "community %s\n", w.Community)
	}
	if w.Announcement != "" {
		fmt.Fprintf(c.Out, "announcement %s\n", w.Announcement)
	}
	if w.Stage != "" {
		fmt.Fprintf(c.Out, "stage %s\n", w.Stage)
	}
	if w.Dispatcher != "" {
		fmt.Fprintf(c.Out, "dispatcher %s\n", w.Dispatcher)
	}
	if w.Backend != "" {
		fmt.Fprintf(c.Out, "backend %s\n", w.Backend)
	}
	if w.DispatcherStage != "" {
		fmt.Fprintf(c.Out, "dispatcher stage %s\n", w.DispatcherStage)
	}
	if w.DispatcherSession != 0 {
		fmt.Fprintf(c.Out, "dispatcher #%d: %s\n", w.DispatcherSession,
			agentState(c, w.DispatcherSession, w.Dispatcher, w.DispatcherStage, ownership.Record{Pid: w.DispatcherPID, Start: w.DispatcherStart}))
	}
	if w.DispatcherTerminal != "" {
		fmt.Fprintf(c.Out, "dispatcher terminal %s\n", w.DispatcherTerminal)
	}
	for _, e := range w.Workers {
		session := "unknown"
		if e.Session > 0 {
			session = "#" + strconv.Itoa(e.Session)
		}
		// Walkie has no terminal to stop for this worker, so the user gets the command that
		// forgets it once they checked it no longer runs.
		forget := ""
		if e.Terminal == "" && (e.Session > 0 || e.Stage == "uncertain") {
			forget = "; once checked, forget it: walkie agent stop --launch " + w.ID + " " + e.Launch
		}
		harness, proc := workerFacts(c, e)
		fmt.Fprintf(c.Out, "worker %s %s terminal %s: %s%s\n", brief.OrUnknown(harness), session, brief.OrUnknown(e.Terminal),
			agentState(c, e.Session, harness, e.Stage, proc), forget)
	}
	if w.DispatcherStage == "" && w.DispatcherTerminal == "" && len(w.Workers) == 0 && w.Dispatcher != statedir.NoDispatcher {
		fmt.Fprintln(c.Out, "launch: pending (no managed agent started yet)")
	}
}

// agentState is the four things status keeps apart for one agent. A running watcher or an open
// chat says nothing about work, so the progress is only what the agent itself
// recorded, and anything nobody recorded says unknown.
func agentState(c *clienv.Env, n int, harness, stage string, proc ownership.Record) string {
	process := ProcessWord(proc)
	watcher, progress := "unknown", "unknown"
	if n > 0 {
		d := c.SessionDir(n)
		watcher = "off"
		if pid := statedir.ReadPID(filepath.Join(d, "watch.pid")); pid > 0 && statedir.ProcessAlive(pid) {
			watcher = "on"
		}
		if p := progressWord(strings.TrimSpace(statedir.SessionFile(d, "status-mark"))); p != "" {
			progress = p
		}
	}
	return fmt.Sprintf("process %s, harness %s %s, watcher %s, progress %s",
		process, brief.OrUnknown(harness), brief.OrUnknown(stage), watcher, progress)
}

// progressWord reads the mark a session's own sends left. A final answer and a question both
// leave the same mark, so it only says the agent's last turn ended, not that the work is done.
func progressWord(mark string) string {
	switch mark {
	case "✅":
		return "turn ended"
	case "💤":
		return "idle"
	}
	return mark
}

// workerFacts is the harness and process a worker line shows. A managed entry records its
// own. A folder joiner's entry holds only its session, so the session's folder fills what the
// entry lacks; an entry's own value always wins.
func workerFacts(c *clienv.Env, e workspaces.WorkerEntry) (string, ownership.Record) {
	harness, proc := e.Harness, ownership.Record{Pid: e.PID, Start: e.Start}
	if e.Session <= 0 {
		return harness, proc
	}
	d := c.SessionDir(e.Session)
	if harness == "" {
		harness = strings.TrimSpace(statedir.SessionFile(d, "harness"))
	}
	if proc.Pid <= 0 || proc.Start == 0 {
		if rec, ok := ownership.SessionHarnessPID(d); ok {
			proc = rec
		}
	}
	return harness, proc
}
