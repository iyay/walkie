package watching

import (
	"fmt"
	"io"

	"walkie/internal/clienv"
	"walkie/internal/queue"
)

// A harness can start a new conversation in the same process: /new or /clear in Claude Code,
// /new in omp, pi and OpenCode. The harness then has a new id, but walkie still binds the
// session to the old one, so the group would go quiet. walkie new-session moves the session to
// the new id, but only for the one session whose harness process runs this very command.

// NewSession reads a hook payload with the new conversation's id and moves the session of this
// process to it. It prints a plain hint for the agent. Any doubt changes nothing and prints
// nothing, because a broken hook must never get in the way of the harness.
func NewSession(c *clienv.Env, in io.Reader) int {
	n := queue.RebindNewConversation(c, in)
	if n > 0 {
		fmt.Fprintln(c.Out, WatcherHint(c, n))
	}
	return 0
}
