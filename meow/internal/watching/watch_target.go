package watching

import (
	"fmt"
	"strings"

	"walkie/internal/clienv"
	"walkie/internal/harnessrt"
	"walkie/internal/ownership"
	"walkie/internal/resumeall"
	"walkie/internal/statedir"
)

// WatchTarget prints the one session number that should be watched for a harness id, or
// nothing. The omp extension calls it and starts the watcher itself. It always exits 0, so a
// bad flag or an unknown id reads as "nothing to watch".
func WatchTarget(c *clienv.Env, args []string) int {
	if len(args) != 2 || args[0] != "--harness-id" || args[1] == "" {
		return 0
	}
	// A recovery reopened this conversation. resume clears a pause and starts the watcher the
	// usual way, so the caller is told to run it instead of watch. omp asks after every turn, so
	// the claim answers once: a pause the user sets later must not be undone by it.
	if n, claim := resumeall.RecoveryFor(c, args[1], "OMP", "pi", "OpenCode"); n != 0 && !claim.Registered {
		resumeall.RegisterRecovery(c, n, claim)
		if !clienv.Watched(c, n) {
			fmt.Fprintf(c.Out, "resume %d\n", n)
		}
		return 0
	}
	n := clienv.BoundSession(c, args[1])
	if n == 0 {
		return 0
	}
	harness := strings.TrimSpace(statedir.SessionFile(c.SessionDir(n), "harness"))
	// Another live process runs this session, so the caller is not its harness. A watcher
	// started here would take that agent's orders.
	if harnessrt.ProcessOwned(harness) && ownership.HeldByOther(c.SessionDir(n), harness) {
		return 0
	}
	// A Claude Code process in another conversation is not this session's harness either.
	if harnessrt.RunsAnotherConversation(c, n, harness, args[1]) {
		return 0
	}
	// The harness asking runs this session now, maybe in a new process; the record follows it.
	harnessrt.RefreshOwner(c, n, harnessrt.Identity{Name: harness, ID: args[1]})
	if ShouldWatch(c, n) {
		fmt.Fprintf(c.Out, "%d\n", n)
	}
	return 0
}
