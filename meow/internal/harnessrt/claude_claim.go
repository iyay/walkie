package harnessrt

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"walkie/internal/clienv"
	"walkie/internal/harnesskit"
	"walkie/internal/ownership"
)

// ClaimSleep and ClaimNow are how RunsAnotherConversation waits. A test swaps both, so it moves
// time by hand and never sleeps.
var (
	ClaimSleep = time.Sleep
	ClaimNow   = time.Now
)

// After /resume, Claude moves its entry to the resumed conversation a moment after that
// conversation's SessionStart hook has run. So a mismatch only counts when it lasts this long.
const (
	claimWait = time.Second
	claimPoll = 100 * time.Millisecond
)

// claudeEntry is one entry of Claude Code's own list of live processes.
type claudeEntry struct {
	Pid       int    `json:"pid"`
	SessionID string `json:"sessionId"`
	ProcStart string `json:"procStart"`
	// Kind is "bg" for a process that runs its conversation in the background, outside every
	// terminal.
	Kind string `json:"kind"`
}

// claudeSessionsDir is where Claude Code keeps that list, one <pid>.json per process.
func claudeSessionsDir() string {
	return filepath.Join(harnesskit.ClaudeConfigDir(), "sessions")
}

func readClaudeEntry(path string) (claudeEntry, error) {
	var entry claudeEntry
	data, err := os.ReadFile(path)
	if err != nil {
		return entry, err
	}
	return entry, json.Unmarshal(data, &entry)
}

// RunsAnotherConversation says whether Claude Code's own list shows that the Claude Code
// process running this command is in another conversation than the id it claims for session
// n. Any caller can bring any id, so a yes means the caller is not that session's agent. Any
// doubt is a no, so a real agent is never locked out: another harness, no id, a caller acting
// for another process, session n's own recorded process, no Claude process above (a command
// the walkie daemon runs has none), or an entry that is missing, broken or belongs to another
// process.
func RunsAnotherConversation(c *clienv.Env, n int, harness, id string) bool {
	if harness != "Claude Code" || id == "" || c.OnBehalf {
		return false
	}
	rec, err := ownership.Find(harness)
	if err != nil {
		return false
	}
	// The recorded process may have moved to a new conversation of its own, like after /clear.
	// The rules that follow such a move decide that case, not this check.
	if recorded, ok := ownership.SessionHarnessPID(c.SessionDir(n)); ok && recorded.Pid == rec.Pid && recorded.Start == rec.Start {
		return false
	}
	path := filepath.Join(claudeSessionsDir(), strconv.Itoa(rec.Pid)+".json")
	// Most calls stop at this first read: the entry names the claimed id, or there is none.
	if !namesAnother(path, rec, id) {
		return false
	}
	for deadline := ClaimNow().Add(claimWait); ClaimNow().Before(deadline); {
		ClaimSleep(claimPoll)
		if !namesAnother(path, rec, id) {
			return false
		}
	}
	return true
}

// namesAnother says whether the entry at path is the one of process rec and names another
// conversation than id.
func namesAnother(path string, rec ownership.Record, id string) bool {
	entry, err := readClaudeEntry(path)
	if err != nil || entry.Pid != rec.Pid || entry.SessionID == "" || entry.SessionID == id {
		return false
	}
	// Claude writes its start time in UTC. Another start means the pid now names another process.
	at, ok := ownership.StartUnix(entry.ProcStart, time.UTC)
	return ok && at == rec.Start
}

// AnotherConversationLine is what a command prints when RunsAnotherConversation turns it away.
func AnotherConversationLine(n int) string {
	return fmt.Sprintf("session #%d: this Claude Code process runs another conversation, so it is not session #%d's agent; nothing changed", n, n)
}
