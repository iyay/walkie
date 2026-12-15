package harnessrt

import (
	"bytes"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"walkie/internal/clienv"
	"walkie/internal/harnesskit"
	"walkie/internal/ownership"
	"walkie/internal/statedir"
)

// Claude writes the continued-in record at the end of a transcript, with at most a few short
// records after it, so the last 64 KiB holds it and a bigger read only costs time. Eight moves
// of one conversation before any walkie command runs is far more than a person makes, and the
// limit keeps a long or looping chain from costing more reads.
const (
	forkTailBytes = 64 << 10
	forkMaxSteps  = 8
)

// forkRecord is the one transcript record this file reads. Claude Code writes it when the
// conversation sessionId goes on under the id continuedInSessionId, in a new process.
type forkRecord struct {
	Type        string `json:"type"`
	SessionID   string `json:"sessionId"`
	ContinuedIn string `json:"continuedInSessionId"`
}

// ContinuesConversation says whether the Claude Code conversation id, which runs this command,
// carries on the conversation that owns session n after Claude Code moved it to a new id and a
// new process. A yes gives a live owner's session away, so it needs two proofs from Claude's
// own files: continued-in records that lead from the session's harness-id to id, and Claude's
// entry of the process above this command naming id. Any doubt is a no: another harness on
// either side, a caller acting for another session, an id not shaped like Claude's, or a file
// that is missing, broken or out of place.
func ContinuesConversation(c *clienv.Env, n int, harness, id string) bool {
	if harness != "Claude Code" || c.OnBehalf || !harnesskit.UUIDShape.MatchString(id) {
		return false
	}
	d := c.SessionDir(n)
	if strings.TrimSpace(statedir.SessionFile(d, "harness")) != "Claude Code" {
		return false
	}
	// Every reader trims this file, as it ends in a line break. The shape check then stops
	// anything that is not a bare id before it becomes part of a file name.
	from := strings.TrimSpace(statedir.SessionFile(d, "harness-id"))
	return harnesskit.UUIDShape.MatchString(from) && chainReaches(from, id) && entryNamesCaller(id)
}

// chainReaches follows continued-in records from the transcript of from and says whether they
// lead to the id to within forkMaxSteps. An id met twice is a loop, never a proof.
func chainReaches(from, to string) bool {
	seen := map[string]bool{}
	for id, step := from, 0; step < forkMaxSteps; step++ {
		seen[id] = true
		next, ok := continuedIn(id)
		if !ok || seen[next] {
			return false
		}
		if next == to {
			return true
		}
		id = next
	}
	return false
}

// continuedIn gives the id that the end of the transcript of id says it goes on under. A record
// counts only when its sessionId is id: one copied into another transcript says nothing about
// this one. Two records that name different ids leave a doubt.
func continuedIn(id string) (string, bool) {
	path, ok := transcriptOf(id)
	if !ok {
		return "", false
	}
	tail, ok := readTail(path)
	if !ok {
		return "", false
	}
	next := ""
	for line := range bytes.SplitSeq(tail, []byte("\n")) {
		var rec forkRecord
		if json.Unmarshal(line, &rec) != nil || rec.Type != "continued-in" || rec.SessionID != id {
			continue
		}
		// The next id becomes part of a file name, so its shape is checked first.
		if !harnesskit.UUIDShape.MatchString(rec.ContinuedIn) || (next != "" && next != rec.ContinuedIn) {
			return "", false
		}
		next = rec.ContinuedIn
	}
	return next, next != ""
}

// transcriptOf finds the one transcript of id. Claude keeps it in a folder per project, and any
// folder may hold it. A folder or file that is a link is never followed, as it may lead out of
// the config folder. Two transcripts of one id leave a doubt.
func transcriptOf(id string) (string, bool) {
	projects := filepath.Join(harnesskit.ClaudeConfigDir(), "projects")
	folders, err := os.ReadDir(projects)
	if err != nil {
		return "", false
	}
	found := ""
	for _, folder := range folders {
		if !folder.IsDir() {
			continue
		}
		path := filepath.Join(projects, folder.Name(), id+".jsonl")
		info, err := os.Lstat(path)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil || !info.Mode().IsRegular() || found != "" {
			return "", false
		}
		found = path
	}
	return found, found != ""
}

// readTail reads the last forkTailBytes of the file at path. When that starts inside a line, the
// line is dropped: its start was not read, so it is not a whole record.
func readTail(path string) ([]byte, bool) {
	f, err := os.Open(path)
	if err != nil {
		return nil, false
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, false
	}
	start := max(info.Size()-forkTailBytes, 0)
	tail := make([]byte, info.Size()-start)
	if _, err := f.ReadAt(tail, start); err != nil {
		return nil, false
	}
	if start > 0 {
		_, tail, _ = bytes.Cut(tail, []byte("\n"))
	}
	return tail, true
}

// WaitForOwnEntry waits until Claude's own entry of the Claude Code process above this command
// names id, and says whether it does. A new conversation runs its SessionStart hook while Claude
// may not have written that entry yet, so the hook would find no proof and keep a session away
// from its own conversation. It waits at most claimWait, the way RunsAnotherConversation waits.
// With no Claude Code process above, no entry can ever come, so it says no at once.
func WaitForOwnEntry(id string) bool {
	rec, err := ownership.Find("Claude Code")
	if err != nil || !harnesskit.UUIDShape.MatchString(id) {
		return false
	}
	if entryNames(rec, id) {
		return true
	}
	for deadline := ClaimNow().Add(claimWait); ClaimNow().Before(deadline); {
		ClaimSleep(claimPoll)
		if entryNames(rec, id) {
			return true
		}
	}
	return false
}

// RunsInBackground says whether the Claude Code process session folder d records runs its
// conversation in the background, outside every terminal pane. Claude Code moves a conversation
// there when it forks it, and its own list entry of that process then says "kind":"bg". Such a
// conversation has no pane of its own, so a door that would type for it says so instead. The
// answer only changes those words, never whether walkie types. Any doubt is a no, and the door
// keeps its usual line: another harness, no recorded process or id, a process that is gone or
// whose pid now names another one, or an entry that is missing, broken, or of another process
// or conversation.
func RunsInBackground(d string) bool {
	if strings.TrimSpace(statedir.SessionFile(d, "harness")) != "Claude Code" {
		return false
	}
	rec, ok := ownership.SessionHarnessPID(d)
	id := strings.TrimSpace(statedir.SessionFile(d, "harness-id"))
	if !ok || !harnesskit.UUIDShape.MatchString(id) {
		return false
	}
	// An entry Claude left behind outlives its process, so the process itself must still run.
	if alive, _ := ownership.State(rec); !alive {
		return false
	}
	entry, ok := ownEntry(rec, id)
	return ok && entry.Kind == "bg"
}

// entryNamesCaller says whether Claude's own entry of the Claude Code process above this command
// names id and belongs to that very process. A missing or broken entry is no proof.
func entryNamesCaller(id string) bool {
	rec, err := ownership.Find("Claude Code")
	return err == nil && entryNames(rec, id)
}

// entryNames says whether Claude's own entry of process rec names id and belongs to that very
// process.
func entryNames(rec ownership.Record, id string) bool {
	_, ok := ownEntry(rec, id)
	return ok
}

// ownEntry reads Claude's own entry of process rec and says whether it names id and belongs to
// that very process.
func ownEntry(rec ownership.Record, id string) (claudeEntry, bool) {
	entry, err := readClaudeEntry(filepath.Join(claudeSessionsDir(), strconv.Itoa(rec.Pid)+".json"))
	if err != nil || entry.Pid != rec.Pid || entry.SessionID != id {
		return claudeEntry{}, false
	}
	// Claude writes its start time in UTC. Another start means the pid now names another process.
	at, ok := ownership.StartUnix(entry.ProcStart, time.UTC)
	return entry, ok && at == rec.Start
}
