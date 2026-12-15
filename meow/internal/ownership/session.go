package ownership

import (
	"encoding/json"
	"strings"

	"walkie/internal/platform"
	"walkie/internal/statedir"
)

// WriteBinding replaces one binding file whole, so a reader sees the old value or the new one
// and never half of one. A test replaces it to make a write fail.
var WriteBinding = statedir.WriteFile

// HarnessWalk is the harness name Find looks for when walkie records a harness process.
// A harness with no program of its own is found the way the generic Agent is.
func HarnessWalk(harness string) string {
	if len(HarnessPrograms[harness]) == 0 {
		return "Agent"
	}
	return harness
}

// HeldByOther says whether session d's harness-pid names a live process that is not the
// harness process running this command, nor the host an older walkie recorded in its place.
// That process is the session's real owner. Alive means the pid runs with the recorded start
// time; a record nobody can check is not proof of one.
func HeldByOther(d, harness string) bool {
	rec, ok := SessionHarnessPID(d)
	if !ok {
		return false
	}
	if alive, _ := State(rec); !alive {
		return false
	}
	self, err := Find(HarnessWalk(harness))
	return err != nil || (self != rec && !(harness == "Claude Code" && hostedAsVersion(rec, self)))
}

// hostedAsVersion says whether rec is the claude process right above self, while self runs as
// one of Claude's versioned files. An older walkie passed that file by and recorded the host
// above it, so such a record still names self's own conversation. The next write moves it.
func hostedAsVersion(rec, self Record) bool {
	tree := Tree()
	ppid, command, ok := tree.Look(self.Pid)
	words := strings.Fields(command)
	if !ok || ppid != rec.Pid || len(words) == 0 || !platform.ClaudeVersionFile(words[0]) {
		return false
	}
	_, host, ok := tree.Look(rec.Pid)
	return ok && platform.ProgramOf(host) == "claude"
}

// SessionHarnessPID reads the harness process recorded for session d.
func SessionHarnessPID(d string) (Record, bool) {
	var rec Record
	if json.Unmarshal([]byte(statedir.SessionFile(d, "harness-pid")), &rec) != nil || rec.Pid <= 0 || rec.Start == 0 {
		return Record{}, false
	}
	return rec, true
}

// SessionProcess reads the process a session recorded, zero when it has none to trust.
func SessionProcess(d string) Record {
	rec, _ := SessionHarnessPID(d)
	return rec
}

// LaunchedStart reads when a launched process started, 0 when the backend gave no pid or the
// time cannot be read. A 0 start never matches a process, so a stop then refuses to act.
func LaunchedStart(pid int) int64 {
	if pid <= 0 {
		return 0
	}
	rec, err := Of(pid)
	if err != nil {
		return 0
	}
	return rec.Start
}
