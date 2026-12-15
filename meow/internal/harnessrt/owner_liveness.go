package harnessrt

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"walkie/internal/clienv"
	"walkie/internal/harnesskit"
	"walkie/internal/ownership"
	"walkie/internal/platform"
	"walkie/internal/statedir"
)

// ClaudeRegistryState checks a Claude Code session in Claude's own list of live sessions,
// <config>/sessions/<pid>.json. Claude removes an entry when its process exits, so a session
// that no running entry names has stopped (the user's ruling for sessions older than the owner
// record). An entry that cannot be read might be the owner, so then nobody can tell.
func ClaudeRegistryState(id string) (bool, string) {
	dir := claudeSessionsDir()
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false, fmt.Sprintf("cannot tell whether it stopped: Claude's session list cannot be read: %v", err)
	}
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		entry, err := readClaudeEntry(filepath.Join(dir, e.Name()))
		if err != nil {
			return false, fmt.Sprintf("cannot tell whether it stopped: Claude's session entry %s cannot be read", e.Name())
		}
		if entry.SessionID != id {
			continue
		}
		// Claude writes its start time in UTC.
		at, ok := ownership.StartUnix(entry.ProcStart, time.UTC)
		if !ok {
			if statedir.ProcessAlive(entry.Pid) {
				return false, fmt.Sprintf("cannot tell whether it stopped: Claude's entry for process %d has no start time walkie can read", entry.Pid)
			}
			continue
		}
		alive, why := ownership.State(ownership.Record{Pid: entry.Pid, Start: at})
		if why != "" || alive {
			return alive, why
		}
	}
	return false, ""
}

// IdRunning says whether a process of this harness runs the session again. A command line that
// names the id resumes it: claude --resume <id>, omp --resume=<id>, pi --session <id>. A Claude
// Code fork of the session is a new session, so it never counts. omp and pi can switch a running
// process to any session with /resume, and nothing lists their live sessions, so any other omp
// or pi process means nobody can tell. The caller's own harness process runs the caller's
// session, and its children (omp workers, pi subagents) work for it, so they never count.
func IdRunning(harness, id string) (bool, string) {
	programs := ownership.HarnessPrograms[harness]
	if len(programs) == 0 {
		return false, ""
	}
	procs, err := OwnerProcesses()
	if err != nil {
		return false, fmt.Sprintf("cannot tell whether it stopped: cannot list processes: %v", err)
	}
	self := 0
	if rec, err := ownership.Find(harness); err == nil {
		self = rec.Pid
	}
	parents := map[int]int{}
	for _, p := range procs {
		parents[p.PID] = p.PPID
	}
	other := ""
	for _, p := range procs {
		program := platform.ProgramOf(p.Command)
		if p.PID == self || !slices.Contains(programs, program) {
			continue
		}
		words := strings.Fields(p.Command)
		if program == "claude" && forksSession(words) {
			continue
		}
		// Even a child of the caller that names the id runs that session.
		for _, word := range words {
			if word == id || strings.HasSuffix(word, "="+id) {
				return true, ""
			}
		}
		if (program == "omp" || program == "pi") && (self == 0 || !Descends(p.PID, self, parents)) {
			// pi wins the name: it has no lease, so one pi program is enough to keep the refusal.
			if other != "pi" {
				other = program
			}
		}
	}
	if other != "" {
		return false, OtherProgramReason(other)
	}
	return false, ""
}

// OtherProgramReason is the refusal for a live omp or pi that may have switched to the session.
func OtherProgramReason(program string) string {
	return fmt.Sprintf("cannot tell whether it stopped: another %s process runs, and %s can switch to any session with /resume", program, program)
}

// claudeValueFlags are the claude flags whose value is the next word, like the id after
// --resume. Any other flag stands alone, so the word after it starts the prompt.
var claudeValueFlags = []string{"-r", "--resume", "--model", "--session-id"}

// forksSession says whether a claude command line forks the session instead of resuming it.
// Only the flags before the prompt count, so a prompt that mentions the flag never does. The
// program comes first, after node or bun when one runs it.
func forksSession(words []string) bool {
	start := 1
	if len(words) > 1 && (filepath.Base(words[0]) == "node" || filepath.Base(words[0]) == "bun") {
		start = 2
	}
	takesValue := false
	for _, word := range words[min(start, len(words)):] {
		switch {
		case word == "--fork-session":
			return true
		case strings.HasPrefix(word, "-"):
			takesValue = slices.Contains(claudeValueFlags, word)
		case takesValue:
			takesValue = false
		default:
			return false
		}
	}
	return false
}

// ownerName names one owner, like "Codex thread t-1" or "Claude Code session c-1".
func ownerName(harness, id string) string {
	return harness + " " + OwnerNoun(harness) + " " + id
}

// StoppedOwner reads who owns session n and says why the session may not move: its owner is
// alive, or nobody can tell. An empty reason means the owner has stopped.
func StoppedOwner(c *clienv.Env, n int) (SessionOwner, string) {
	d := c.SessionDir(n)
	harness := strings.TrimSpace(statedir.SessionFile(d, "harness"))
	if harness == "Codex" {
		return codexOwnerState(c, n)
	}
	from, alive, why := OwnerCheck(c, n)
	if harness == "" || from.ID == "" {
		return from, why
	}
	name := ownerName(harness, from.ID)
	if why != "" {
		return from, fmt.Sprintf("its %s: %s", name, why)
	}
	if alive {
		return from, fmt.Sprintf("its %s is still alive; resume it from that %s", name, OwnerNoun(harness))
	}
	return from, ""
}

// resumeOwner is StoppedOwner for a resume. Each workspace runs its own omp, so a live omp alone
// must not stop a resume: omp's lease says whether anyone writes to this session. Offers and
// watchers keep the stricter check, so they never act on a session nobody asked for by number.
func resumeOwner(c *clienv.Env, n int) (SessionOwner, string) {
	from, why := StoppedOwner(c, n)
	harness := strings.TrimSpace(statedir.SessionFile(c.SessionDir(n), "harness"))
	if harness != "OMP" || !strings.HasSuffix(why, OtherProgramReason("omp")) {
		return from, why
	}
	switch harnesskit.OmpLease(from.ID) {
	case harnesskit.LeaseFree:
		return from, ""
	case harnesskit.LeaseHeld:
		return from, fmt.Sprintf("its %s is still alive; resume it from that %s", ownerName(harness, from.ID), OwnerNoun(harness))
	}
	return from, why
}

// OwnerLiveness says whether the harness that owns session n still runs. A paused watcher
// asks this so it never waits for a harness that is gone. Codex proves its owner another way,
// with its thread lock, so it always reads as unknown here.
func OwnerLiveness(c *clienv.Env, n int) OwnerLive {
	if strings.TrimSpace(statedir.SessionFile(c.SessionDir(n), "harness")) == "Codex" {
		return OwnerUnknown
	}
	_, alive, why := OwnerCheck(c, n)
	switch {
	case why != "":
		return OwnerUnknown
	case alive:
		return OwnerAlive
	}
	return OwnerGone
}

// TakeoverOwnerLive says whether session n's owner lives, for a takeover start that must stop a
// live one first. A Codex owner is read from its thread lock and an omp owner from omp's lease,
// the same proofs a resume uses, so neither always reads as unknown.
func TakeoverOwnerLive(c *clienv.Env, n int) OwnerLive {
	switch strings.TrimSpace(statedir.SessionFile(c.SessionDir(n), "harness")) {
	case "Codex":
		b, ok := CodexBindingFor(c, n)
		if !ok {
			return OwnerUnknown
		}
		alive, err := ThreadWriterAlive(b.Home, b.Thread)
		switch {
		case err != nil:
			return OwnerUnknown
		case alive:
			return OwnerAlive
		}
		return OwnerGone
	case "OMP":
		if from, _, why := OwnerCheck(c, n); why != "" && strings.HasSuffix(why, OtherProgramReason("omp")) {
			switch harnesskit.OmpLease(from.ID) {
			case harnesskit.LeaseFree:
				return OwnerGone
			case harnesskit.LeaseHeld:
				return OwnerAlive
			}
			return OwnerUnknown
		}
	}
	return OwnerLiveness(c, n)
}

// OwnerCheck reads the owner of a session that is not Codex and checks its process. A reason
// means nobody can tell; with no reason, alive says which way it went.
func OwnerCheck(c *clienv.Env, n int) (SessionOwner, bool, string) {
	d := c.SessionDir(n)
	harness := strings.TrimSpace(statedir.SessionFile(d, "harness"))
	from := SessionOwner{ID: strings.TrimSpace(statedir.SessionFile(d, "harness-id")), Evidence: strings.TrimSpace(statedir.SessionFile(d, "owner"))}
	if harness == "" || from.ID == "" {
		return from, false, "cannot tell whether its harness stopped: it has no harness session on record"
	}
	var alive bool
	var why string
	switch {
	case harness == "OpenCode":
		from.Evidence = ""
		alive, why = harnesskit.OpenCodeSessionState(from.ID)
	case from.Evidence != "":
		var rec ownership.Record
		if err := json.Unmarshal([]byte(from.Evidence), &rec); err != nil {
			why = "cannot tell whether it stopped: its owner record cannot be read"
		} else {
			alive, why = ownership.State(rec)
		}
	case harness == "Claude Code":
		alive, why = ClaudeRegistryState(from.ID)
	default:
		why = "cannot tell whether it stopped: an older walkie started it without an owner record"
	}
	// The session may run again in a new process under the same id. The record names the old
	// process, so a stopped record is checked once more, in the process list and, for Claude
	// Code, in Claude's own list of live sessions.
	if !alive && why == "" && ProcessOwned(harness) {
		alive, why = IdRunning(harness, from.ID)
		if !alive && why == "" && harness == "Claude Code" && from.Evidence != "" {
			alive, why = ClaudeRegistryState(from.ID)
		}
	}
	return from, alive, why
}
