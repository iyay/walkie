// Package ownership finds the harness process that owns a session and checks that it still runs.
package ownership

import (
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"walkie/internal/platform"
	"walkie/internal/statedir"
)

// Record is the harness process that owns a session.
type Record struct {
	Pid int `json:"pid"`
	// Start is when that process started, in Unix seconds.
	Start int64 `json:"start"`
}

// Tree and StartTime read the real process table. A test replaces both, so no test
// depends on the processes of the machine it runs on.
var (
	Tree      = platform.NewProcessTree
	StartTime = platform.ProcessStartIdentity
)

// HarnessPrograms are the programs each harness runs as. omp and pi share one name for their
// sessions, so either program owns either. The generic Agent has no program of its own.
var HarnessPrograms = map[string][]string{
	"Claude Code": {"claude"},
	"Codex":       {"codex"},
	"OMP":         {"omp", "pi"},
	"pi":          {"omp", "pi"},
}

// shells are what a harness runs a command in. A shell lives only as long as one command, so
// it never owns a session.
var shells = []string{"sh", "bash", "zsh", "dash", "fish", "ksh", "csh", "tcsh"}

// Find walks up from this process to the harness process that runs it. A named harness
// must be the nearest harness above: another harness in between never owns this session. The
// generic Agent is the first process above that is neither a shell nor walkie itself, so a
// shell and a watcher can never pass for it. The walk ends at the walkie daemon for every
// harness, and the daemon itself has no agent: see ErrDaemonRuns.
func Find(harness string) (Record, error) {
	tree := Tree()
	seen := map[int]bool{}
	for pid, depth := os.Getpid(), 0; depth < 64 && pid > 1 && !seen[pid]; depth++ {
		seen[pid] = true
		ppid, command, ok := tree.Look(pid)
		if !ok {
			break
		}
		if IsDaemon(command) {
			return Record{}, ErrDaemonRuns
		}
		program := platform.ProgramOf(command)
		if depth > 0 {
			switch {
			case harness == "Agent":
				if program != "walkie" && !slices.Contains(shells, strings.TrimPrefix(program, "-")) {
					return ownerFrom(tree, pid)
				}
			case HarnessResume[program] != "":
				if slices.Contains(HarnessPrograms[harness], program) {
					return ownerFrom(tree, pid)
				}
				return Record{}, fmt.Errorf("the nearest harness process is %s, not %s", program, harness)
			}
		}
		pid = ppid
	}
	return Record{}, fmt.Errorf("no %s process runs this command", harness)
}

// ErrDaemonRuns is the answer for the walkie daemon and for a command below it. The daemon
// keeps the parent of the command that started it, so an agent above the daemon belongs to
// another session. Neither the daemon nor a command it runs belongs to an agent.
var ErrDaemonRuns = errors.New("the walkie daemon runs this command, so no agent does")

// IsDaemon says whether a command line is the walkie daemon: the program is walkie and the
// second word of the line is daemon. The word daemon later on, or in a folder name, is not.
// The switch commands walkie daemon on, off and status match too. That is fine: they start no
// walkie command below them, so no walk ever passes through one.
func IsDaemon(command string) bool {
	words := strings.Fields(command)
	return platform.ProgramOf(command) == "walkie" && len(words) > 1 && words[1] == "daemon"
}

// ownerFrom records one process with the start time the walk's own table gave, so the walk
// forks nothing more. A tree with no start time for it falls back to Of.
func ownerFrom(tree platform.ProcessTree, pid int) (Record, error) {
	if tree.Start != nil {
		if at, ok := tree.Start(pid); ok {
			return Record{Pid: pid, Start: at}, nil
		}
	}
	return Of(pid)
}

// Of records one process with its start time.
func Of(pid int) (Record, error) {
	text, ok := StartTime(pid)
	if !ok {
		return Record{}, fmt.Errorf("cannot read when process %d started", pid)
	}
	at, ok := StartUnix(text, time.Local)
	if !ok {
		return Record{}, fmt.Errorf("cannot read the start time %q of process %d", text, pid)
	}
	return Record{Pid: pid, Start: at}, nil
}

// StartUnix reads a start time the way ps and Claude print it, like "Thu Oct 29 08:33:26 2026",
// in the given zone. ps pads a one-digit day with a space, so spaces are evened out first.
func StartUnix(text string, loc *time.Location) (int64, bool) {
	at, err := time.ParseInLocation("Mon Jan 2 15:04:05 2006", strings.Join(strings.Fields(text), " "), loc)
	if err != nil {
		return 0, false
	}
	return at.Unix(), true
}

// State says whether the recorded process still runs. A process that is gone, or a pid
// now held by a process that started at another time, is a stopped owner. A reason comes back
// only when nobody can tell, and then alive is false too.
func State(rec Record) (bool, string) {
	if rec.Pid <= 0 || rec.Start == 0 {
		return false, "cannot tell whether it stopped: its owner record names no process"
	}
	text, ok := StartTime(rec.Pid)
	if !ok {
		if statedir.ProcessAlive(rec.Pid) {
			return false, fmt.Sprintf("cannot tell whether it stopped: process %d runs but its start time cannot be read", rec.Pid)
		}
		return false, ""
	}
	at, ok := StartUnix(text, time.Local)
	if !ok {
		return false, fmt.Sprintf("cannot tell whether it stopped: cannot read the start time %q of process %d", text, rec.Pid)
	}
	return at == rec.Start, ""
}

// HarnessResume is the command that brings each supported harness back to one of its sessions.
// It is checked against each CLI's help: claude --resume, codex resume, omp --resume=,
// pi --session.
var HarnessResume = map[string]string{
	"claude":   "claude --resume",
	"codex":    "codex resume",
	"omp":      "omp --resume=",
	"pi":       "pi --session",
	"opencode": "opencode --session",
}
