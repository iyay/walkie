package queue

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"walkie/internal/clienv"
	"walkie/internal/harnessrt"
	"walkie/internal/ownership"
	"walkie/internal/peers"
	"walkie/internal/statedir"
	"walkie/internal/wire"
)

// RebindNewConversation does the move and returns the session number, or 0 when nothing moved.
func RebindNewConversation(c *clienv.Env, in io.Reader) int {
	data, err := wire.ReadHookInput(in)
	if err != nil {
		return 0
	}
	return RebindNewConversationData(c, data)
}

func RebindNewConversationData(c *clienv.Env, data []byte) int {
	var hook struct {
		SessionID string          `json:"session_id"`
		Cwd       string          `json:"cwd"`
		Model     json.RawMessage `json:"model"`
	}
	if json.Unmarshal(data, &hook) != nil || !NewSessionID.MatchString(hook.SessionID) {
		return 0
	}
	n := SessionOfThisProcess(c)
	if n == 0 {
		return 0
	}
	d := c.SessionDir(n)
	harness := strings.TrimSpace(statedir.SessionFile(d, "harness"))
	if harness == "Codex" {
		return 0
	}
	// A Claude Code process in another conversation is not this session's agent, so whatever
	// new id it brings, the session stays where it is.
	if harnessrt.RunsAnotherConversation(c, n, harness, hook.SessionID) {
		return 0
	}
	from := harnessrt.SessionOwner{ID: strings.TrimSpace(statedir.SessionFile(d, "harness-id"))}
	if from.ID == hook.SessionID || harnessrt.IDHolder(c, n, hook.SessionID) != 0 {
		return 0
	}
	FillIntroValues(d, hook.Cwd, hook.Model)
	// The process stays the same, so the owner evidence stays the same too.
	from.Evidence = strings.TrimSpace(statedir.SessionFile(d, "owner"))
	if !MoveToNewConversation(c, n, from, harnessrt.SessionOwner{ID: hook.SessionID, Evidence: from.Evidence}) {
		return 0
	}
	return n
}

// FollowConversation moves session n to the caller when Claude's own files prove that the
// caller's conversation carries on the one that owns the session, and says whether it moved.
// Any doubt leaves the session as it was, so the caller is treated as it was before. The old
// process is never stopped: it may be the terminal the user looks at.
func FollowConversation(c *clienv.Env, n int, ident harnessrt.Identity) bool {
	// The owner is read before the question, so the move below checks under its lock that the
	// session still names the owner the proof was about.
	d := c.SessionDir(n)
	from := harnessrt.SessionOwner{ID: strings.TrimSpace(statedir.SessionFile(d, "harness-id")), Evidence: strings.TrimSpace(statedir.SessionFile(d, "owner"))}
	if !harnessrt.ContinuesConversation(c, n, ident.Name, ident.ID) {
		return false
	}
	// The question already found this process, so a failure here only means it just ended.
	rec, err := ownership.Find(ident.Name)
	if err != nil {
		return false
	}
	// A record of two numbers always turns into JSON, so there is no error to check.
	evidence, _ := json.Marshal(rec)
	if !MoveToNewConversation(c, n, from, harnessrt.SessionOwner{ID: ident.ID, Evidence: string(evidence)}) {
		return false
	}
	fmt.Fprintf(c.Out, "session #%d: moved from Claude Code session %s to this session\n", n, from.ID)
	return true
}

// ContinuedSession is the one session whose conversation the caller's conversation carries on
// after Claude Code moved it, or 0. Two or more leave a doubt, so the caller gets none of them.
func ContinuedSession(c *clienv.Env, ident harnessrt.Identity) int {
	found := 0
	for n := 1; n <= statedir.MaxSession; n++ {
		if !c.SessionExists(n) || !harnessrt.ContinuesConversation(c, n, ident.Name, ident.ID) {
			continue
		}
		if found != 0 {
			return 0
		}
		found = n
	}
	return found
}

// MoveToNewConversation stops the old conversation's watcher, then moves the session. A watcher
// that does not stop keeps the session where it is, so no reply goes to a half-moved session.
func MoveToNewConversation(c *clienv.Env, n int, from, to harnessrt.SessionOwner) bool {
	d := c.SessionDir(n)
	lock, err := os.OpenFile(filepath.Join(d, "takeover.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return false
	}
	defer lock.Close()
	if syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil {
		return false
	}
	defer syscall.Flock(int(lock.Fd()), syscall.LOCK_UN)
	// The caller read from before it held the lock. When another move changed the session in
	// that time, this move would undo it. These run before the watcher stops, so a refusal
	// changes nothing.
	if strings.TrimSpace(statedir.SessionFile(d, "harness-id")) != from.ID || harnessrt.IDHolder(c, n, to.ID) != 0 {
		return false
	}
	if !clienv.StopWatcherWithReason(c, n, fmt.Sprintf("WATCHER STOPPED: a new conversation took session #%d", n)) {
		return false
	}
	if harnessrt.RebindSession(c, n, from, to) != nil {
		return false
	}
	peers.ForgetBoard(c, n)
	return true
}
