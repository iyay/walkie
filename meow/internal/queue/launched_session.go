package queue

import (
	"encoding/json"
	"os"
	"strconv"
	"strings"

	"walkie/internal/clienv"
	"walkie/internal/harnessrt"
	"walkie/internal/ownership"
	"walkie/internal/resumeall"
	"walkie/internal/statedir"
)

// BindLaunchedSession lets the agent a fallback launched take over its session. It acts only
// when WALKIE_SESSION names a session of this harness whose recorded harness process is this
// caller's own; anything else returns false, and start goes on as usual.
func BindLaunchedSession(c *clienv.Env, ident harnessrt.Identity) (int, bool) {
	n, err := strconv.Atoi(strings.TrimSpace(os.Getenv("WALKIE_SESSION")))
	if err != nil || n < 1 || n > statedir.MaxSession || ident.ID == "" {
		return 0, false
	}
	d := c.SessionDir(n)
	// A recovery reopens the session's own conversation, so a new one never takes it.
	if strings.TrimSpace(statedir.SessionFile(d, "harness")) != ident.Name || resumeall.HasRecoveryClaim(d) {
		return 0, false
	}
	want, ok := ownership.SessionHarnessPID(d)
	if !ok {
		return 0, false
	}
	walk := ident.Name
	if len(ownership.HarnessPrograms[walk]) == 0 {
		walk = "Agent"
	}
	me, err := ownership.Find(walk)
	if err != nil || me != want {
		return 0, false
	}
	data, _ := json.Marshal(me)
	from := harnessrt.SessionOwner{ID: strings.TrimSpace(statedir.SessionFile(d, "harness-id")), Evidence: strings.TrimSpace(statedir.SessionFile(d, "owner"))}
	if !MoveToNewConversation(c, n, from, harnessrt.SessionOwner{ID: ident.ID, Evidence: string(data)}) {
		return 0, false
	}
	return n, true
}
