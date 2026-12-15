package terminals

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"walkie/internal/ownership"
	"walkie/internal/platform"
	"walkie/internal/statedir"
	"walkie/internal/workspaces"
)

// PaneFromEnv reads the pane this command runs in. The innermost terminal wins: tmux or herdr
// started inside Rex sets its own pane id on top of the Rex ones. tmux and herdr can each run
// inside the other, so with both set walkie cannot tell which pane is the agent's and records
// none.
func PaneFromEnv() PaneRecord {
	rec := PaneRecord{TermProgram: os.Getenv("TERM_PROGRAM")}
	switch {
	case os.Getenv("TMUX_PANE") != "" && os.Getenv("HERDR_PANE_ID") != "":
	// The Herdr TUI can run inside a Herdr app terminal; then walkie cannot tell which one is the
	// agent's, so it records none rather than take one product's pane for the other's.
	case os.Getenv("HERDR_PANE_ID") != "" && os.Getenv("HC_TERMINAL_ID") != "":
	case os.Getenv("TMUX_PANE") != "":
		rec.Backend, rec.Pane = "tmux", os.Getenv("TMUX_PANE")
		// $TMUX is the server socket, its pid and an index, comma separated; the socket is first.
		// A relative one would resolve against the daemon's own folder, so it is dropped.
		if tmux := os.Getenv("TMUX"); tmux != "" {
			if i := strings.IndexByte(tmux, ','); i > 0 && filepath.IsAbs(tmux[:i]) {
				rec.Socket = tmux[:i]
			}
			// Only a real pid is kept, so a broken value never looks like a known server.
			if parts := strings.Split(tmux, ","); len(parts) >= 2 {
				if pid, err := strconv.Atoi(parts[1]); err == nil && pid > 0 {
					rec.ServerPID = strconv.Itoa(pid)
				}
			}
		}
	case os.Getenv("HERDR_PANE_ID") != "":
		rec.Backend, rec.Pane = "herdr", os.Getenv("HERDR_PANE_ID")
	case os.Getenv("HC_TERMINAL_ID") != "":
		rec.Backend, rec.Pane = "herdr-app", os.Getenv("HC_TERMINAL_ID")
	case os.Getenv("REX_BLOCK") != "":
		// REX_SESSION can be missing; RexSession asks Rex for the block's session then.
		session := RexSession()
		if session == "" {
			break
		}
		rec.Backend, rec.Pane, rec.Session = "rex", os.Getenv("REX_BLOCK"), session
		rec.Socket = os.Getenv("REX_SERVER")
		if program, err := platform.LookProgram("rex"); err == nil {
			rec.Program = program
		}
	}
	return rec
}

// RecordPane writes the pane this command runs in to session d.
func RecordPane(d string) bool {
	rec := PaneFromEnv()
	// A Herdr app terminal counts only once its core proves this process runs in it.
	if rec.Backend == "herdr-app" {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		rec = verifiedAppPane(ctx, RealTermRun, rec)
		cancel()
	}
	// Terminal.app and Ghostty set no pane id of their own, so the harness's tty finds the tab.
	// It is looked up again on every write, so a later turn keeps it and a moved tab is found.
	if rec.Backend == "" && (rec.TermProgram == "Apple_Terminal" || rec.TermProgram == "ghostty") {
		if owner, ok := ownership.SessionHarnessPID(d); ok {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			if rec.TermProgram == "ghostty" {
				rec = ghosttyPane(ctx, RealTermRun, rec, owner.Pid)
			} else {
				rec = terminalAppPane(ctx, RealTermRun, rec, owner.Pid)
			}
			cancel()
		}
	}
	data, _ := json.Marshal(rec)
	return ownership.WriteBinding(filepath.Join(d, "pane"), string(data)+"\n") == nil
}

// SessionPane reads the pane recorded for session d. A missing or unreadable file is no pane.
// Every pane walkie acts on is read here, so a Rex pane gets its program here too.
func SessionPane(d string) (PaneRecord, bool) {
	var rec PaneRecord
	if json.Unmarshal([]byte(statedir.SessionFile(d, "pane")), &rec) != nil {
		return PaneRecord{}, false
	}
	// d is <state>/sessions/<n>, so the state folder is two levels above d.
	// The saved Rex server sits in that state folder.
	return withRexProgram(rec, filepath.Dir(filepath.Dir(d))), true
}

// withRexProgram fills in the Rex program a pane record lacks. The record has one only when rex
// was on the agent's PATH, and the daemon has no rex on its own PATH, so a bare rex would not
// run. The program saved in rex-server.json is the one to use then. With nothing saved, the
// record stays as it was.
func withRexProgram(pane PaneRecord, state string) PaneRecord {
	if pane.Backend != "rex" || pane.Program != "" {
		return pane
	}
	if server, err := LoadRexServer(state); err == nil {
		pane.Program = server.Program
	}
	return pane
}

// PaneOwned says whether session d's pane still runs its recorded harness process: the pane's
// own process is that harness process or one of its parents, and the harness process still
// has its recorded start time. walkie never types into a pane this does not prove, since the
// pane may now hold the user's own work.
func PaneOwned(ctx context.Context, run TermRun, d string) (PaneRecord, bool) {
	pane, ok := SessionPane(d)
	if !ok || pane.Backend == "" || pane.Pane == "" {
		return pane, false
	}
	harness, ok := ownership.SessionHarnessPID(d)
	if !ok {
		return pane, false
	}
	if alive, why := ownership.State(harness); !alive || why != "" {
		return pane, false
	}
	for _, pid := range PanePIDs(ctx, run, pane) {
		if pid > 0 && RunsBelow(harness.Pid, pid) {
			return pane, true
		}
	}
	return pane, false
}

// PanePIDs is the pane's own processes, as its terminal reports them. An error or an answer
// that cannot be read gives none.
func PanePIDs(ctx context.Context, run TermRun, pane PaneRecord) []int {
	switch pane.Backend {
	case "tmux":
		out, err := TmuxResult(ctx, run, pane.Socket, "", "display-message", "-p", "-t", pane.Pane, "#{pane_pid}")
		if err != nil {
			return nil
		}
		pid, err := strconv.Atoi(strings.TrimSpace(out))
		if err != nil {
			return nil
		}
		return []int{pid}
	case "herdr":
		info, err := HerdrCall[struct {
			ProcessInfo struct {
				Foreground []herdrProcess `json:"foreground_processes"`
			} `json:"process_info"`
		}](ctx, run, "", "herdr", "pane", "process-info", "--pane", pane.Pane)
		if err != nil {
			return nil
		}
		var pids []int
		for _, p := range info.ProcessInfo.Foreground {
			pids = append(pids, p.PID)
		}
		return pids
	case "herdr-app":
		t, err := (&HerdrAppTerm{Run: run}).Get(ctx, pane.Pane)
		if err != nil {
			return nil
		}
		pids := []int{t.PID}
		if t.Foreground != nil {
			pids = append(pids, t.Foreground.PID)
		}
		return pids
	case "rex":
		place := workspaces.TerminalPlace{Backend: "rex", Container: pane.Session, Socket: pane.Socket, Program: pane.Program}
		pid, err := (&RexTerm{Run: run}).pid(ctx, place, pane.Pane)
		if err != nil {
			return nil
		}
		return []int{pid}
	case "ghostty":
		if pid, ok := ghosttyPanePID(ctx, run, pane.Pane); ok {
			return []int{pid}
		}
	}
	return nil
}

// RunsBelow says whether pid is ancestor itself or runs below it, by walking up the live
// process table.
func RunsBelow(pid, ancestor int) bool {
	tree := ownership.Tree()
	for depth := 0; depth < 64 && pid > 1; depth++ {
		if pid == ancestor {
			return true
		}
		ppid, _, ok := tree.Look(pid)
		if !ok {
			return false
		}
		pid = ppid
	}
	return false
}

// RecordHarnessPID writes the harness process that runs this command, with its start time, to
// session d. Every harness gets one, so the daemon can tell which session a caller belongs to.
// OpenCode has no program of its own in ownership.HarnessPrograms, so the walk takes the first
// process above that is neither a shell nor walkie, the same way the generic Agent is found.
func RecordHarnessPID(d, harness string) bool {
	rec, err := ownership.Find(ownership.HarnessWalk(harness))
	if err != nil {
		return false
	}
	data, _ := json.Marshal(rec)
	if ownership.WriteBinding(filepath.Join(d, "harness-pid"), string(data)+"\n") != nil {
		return false
	}
	// The pane goes with the process, so it always names the current owner's terminal. A pane
	// that cannot be written only means walkie cannot type into it later.
	RecordPane(d)
	return true
}
