package lifecycle

import (
	"strings"

	"walkie/internal/clienv"
	"walkie/internal/harnessrt"
	"walkie/internal/statedir"
)

// LegacyBinding is the session this harness session already owns: same harness and harness
// id and a group, bound to a workspace or not. A bare start then returns that number instead
// of making a second group, so the old chat, pin and queue stay exactly as they are.
// fits can reject a candidate; the scan then keeps looking, so agents that share one harness
// id still each find their own session.
func LegacyBinding(c *clienv.Env, ident harnessrt.Identity, fits func(n int) bool) (int, bool) {
	for n := 1; n <= statedir.MaxSession; n++ {
		d := c.SessionDir(n)
		if strings.TrimSpace(statedir.SessionFile(d, "harness")) != ident.Name ||
			strings.TrimSpace(statedir.SessionFile(d, "harness-id")) != ident.ID {
			continue
		}
		if strings.TrimSpace(statedir.SessionFile(d, "group")) == "" {
			continue
		}
		// A session bound to a workspace counts too: a fresh start joins one, and a second start
		// from the same harness session must not make a second group.
		// Only a session whose owner is proven gone is skipped: it keeps its number for the
		// dead-number cleanup. A live, paused or merely quiet one is this shell's own, so a
		// start from the same harness session gets it back instead of a second group.
		if Dead(c, n) {
			continue
		}
		if !fits(n) {
			continue
		}
		return n, true
	}
	return 0, false
}
