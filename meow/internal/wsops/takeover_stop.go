package wsops

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"walkie/internal/brief"
	"walkie/internal/daemonapi"
	"walkie/internal/harnessrt"
	"walkie/internal/ownership"
	"walkie/internal/platform"
	"walkie/internal/statedir"
	"walkie/internal/terminals"
)

// takeoverStopWait is how long the old agent has to end after its pane closed. The wait runs on
// WorkerNow and SleepWorkerWait, so a test moves the clock and spends no time.
const takeoverStopWait = 30 * time.Second

// takeoverStopPoll is the gap between two looks at the old process.
const takeoverStopPoll = 500 * time.Millisecond

// StopOldAgent stops the old agent of session n through its pane record, then waits until its
// process is gone. A takeover calls it, so the new agent never runs beside the old one.
func StopOldAgent(ctx context.Context, dir string, n int) daemonapi.Response {
	who := "session #" + strconv.Itoa(n)
	d := statedir.SessionDir(dir, n)
	old, ok := ownership.SessionHarnessPID(d)
	if !ok {
		return daemonapi.Fail(who + " has no harness process on record, so walkie cannot tell what to stop")
	}
	alive, why := ownership.State(old)
	if why != "" {
		return daemonapi.Fail(who + ": " + brief.Line(why))
	}
	pane, _ := terminals.SessionPane(d)
	if !alive {
		// A dead owner gets no stop. Its pane may still be open, and closes only if it holds a bare shell.
		return daemonapi.Response{OK: true, Status: "not running", Parts: map[string]string{"pane": closeLeftoverPane(ctx, terminals.RealTermRun, pane)}}
	}
	if pane.Backend == "" || pane.Pane == "" {
		return daemonapi.Fail(who + " has no pane on record that walkie can close; stop its agent by hand")
	}
	if err := StopSessionPane(ctx, terminals.RealTermRun, pane, old); err != nil && !stillExiting(err) {
		return daemonapi.Fail("not stopped: " + brief.Line(err.Error()))
	}
	deadline := WorkerNow().Add(takeoverStopWait)
	for {
		alive, why := ownership.State(old)
		if why != "" {
			return daemonapi.Fail(who + ": " + brief.Line(why))
		}
		if !alive {
			return daemonapi.Response{OK: true, Status: "stopped"}
		}
		if !WorkerNow().Before(deadline) {
			return daemonapi.Fail("the pane closed but process " + strconv.Itoa(old.Pid) + " is still running")
		}
		if !SleepWorkerWait(ctx, takeoverStopPoll) {
			return daemonapi.Fail("the wait for process " + strconv.Itoa(old.Pid) + " to end was cut short")
		}
	}
}

// stillExiting says whether a stop failed only because the old process was still ending when the
// backend's short wait ran out. That happens when the pane's own process is the agent. The pane
// is closed by then, so the longer wait below takes over, and it watches the agent's own pid.
// Any other error means the pane stayed.
func stillExiting(err error) bool {
	text := err.Error()
	return strings.HasPrefix(text, "the pane closed but process ") && strings.HasSuffix(text, " still runs")
}

// bareShells are the programs a pane or tab can sit at with nothing else running.
var bareShells = map[string]bool{"sh": true, "bash": true, "zsh": true, "fish": true, "dash": true, "ksh": true, "tcsh": true, "csh": true}

// shellFlags are the only arguments a shell may carry and still count as bare. They make it a
// login or interactive shell. Any other argument, such as a script name or -c, means it is
// running something.
var shellFlags = map[string]bool{"-l": true, "-i": true, "--login": true, "-il": true, "-li": true}

// isShellRow says whether a command line is a shell waiting at its prompt: a shell name, with a
// dash before it for a login shell, and no arguments except the login or interactive flags.
func isShellRow(command string) bool {
	words := strings.Fields(command)
	if len(words) == 0 || !bareShells[platform.ProgramOf(strings.TrimPrefix(words[0], "-"))] {
		return false
	}
	for _, arg := range words[1:] {
		if !shellFlags[arg] {
			return false
		}
	}
	return true
}

// isBareShell says whether a command line is a login or plain shell with nothing to run.
// Terminal.app also leaves its login program on the tty, so a tab may show it too.
func isBareShell(command string, allowLogin bool) bool {
	words := strings.Fields(command)
	if allowLogin && len(words) > 0 && platform.ProgramOf(words[0]) == "login" {
		return true
	}
	return isShellRow(command)
}

// closeLeftoverPane closes the pane a dead owner left behind, and only while it holds a bare
// shell with nothing running under it: anything else may be another agent's work or the user's
// own, such as vim in a pane id that tmux handed out again. It says what it did, and never fails
// the takeover, since the old process is already gone.
func closeLeftoverPane(ctx context.Context, run terminals.TermRun, pane terminals.PaneRecord) string {
	if pane.Backend == "" || pane.Pane == "" {
		return "none on record"
	}
	backend, err := terminals.BackendFor(pane.Backend, run)
	if err != nil {
		return "left open: " + brief.Line(err.Error())
	}
	holder, err := leftoverHolder(ctx, run, pane)
	if err != nil {
		return "left open: " + brief.Line(err.Error())
	}
	if _, err := backend.Stop(ctx, terminals.SessionPanePlace(pane), pane.Pane, holder); err != nil {
		return "left open: " + brief.Line(err.Error())
	}
	return "closed"
}

// leftoverHolder is the process the leftover pane holds, once it is proven a bare shell with
// nothing running below it. Anything else is refused, and the pane stays open.
func leftoverHolder(ctx context.Context, run terminals.TermRun, pane terminals.PaneRecord) (ownership.Record, error) {
	if pane.Backend == "terminal" {
		// Terminal.app shows no process of a tab, so what runs on its tty stands in for it.
		out, err := run(ctx, []string{"ps", "-t", strings.TrimPrefix(pane.Pane, "/dev/"), "-o", "args="}, "")
		if err != nil {
			return ownership.Record{}, err
		}
		shells := 0
		for _, line := range strings.Split(out, "\n") {
			if strings.TrimSpace(line) == "" {
				continue
			}
			if !isBareShell(line, true) {
				return ownership.Record{}, fmt.Errorf("the tab runs %s", platform.ProgramOf(strings.TrimPrefix(strings.TrimSpace(line), "-")))
			}
			if isShellRow(line) {
				shells++
			}
		}
		// A second shell on the tty is a shell started by hand, so more may be running than a prompt.
		if shells > 1 {
			return ownership.Record{}, fmt.Errorf("the tab holds more than one shell")
		}
		return ownership.Record{}, nil
	}
	list, err := harnessrt.OwnerProcesses()
	if err != nil {
		return ownership.Record{}, err
	}
	parents := map[int]int{}
	commands := map[int]string{}
	for _, p := range list {
		parents[p.PID] = p.PPID
		commands[p.PID] = p.Command
	}
	var holder ownership.Record
	for _, pid := range terminals.PanePIDs(ctx, run, pane) {
		if pid <= 0 {
			continue
		}
		if _, known := commands[pid]; !known {
			return ownership.Record{}, fmt.Errorf("the pane's process %d is gone", pid)
		}
		if !isBareShell(commands[pid], false) {
			return ownership.Record{}, fmt.Errorf("the pane runs %s, not a bare shell", platform.ProgramOf(commands[pid]))
		}
		for _, p := range list {
			if p.PID != pid && harnessrt.Descends(p.PID, pid, parents) {
				return ownership.Record{}, fmt.Errorf("the pane's shell runs %s", platform.ProgramOf(p.Command))
			}
		}
		if rec, err := ownership.Of(pid); err == nil && holder.Pid == 0 {
			holder = rec
		}
	}
	if holder.Pid == 0 {
		return ownership.Record{}, fmt.Errorf("the pane holds no process walkie can prove")
	}
	return holder, nil
}
