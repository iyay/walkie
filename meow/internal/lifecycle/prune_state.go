package lifecycle

import (
	"path/filepath"
	"strings"
	"time"

	"walkie/internal/clienv"
	"walkie/internal/harnessrt"
	"walkie/internal/statedir"
)

// PruneState says whether session n can never run again, and why. It trusts the owner proof
// walkie already keeps, never a bare pid: a session can run again in a new process under the
// same id, so a stopped record alone is not enough.
func PruneState(c *clienv.Env, n int) (PruneClass, string) {
	d := c.SessionDir(n)
	if strings.TrimSpace(statedir.SessionFile(d, "harness")) == "" {
		if pid := statedir.ReadPID(filepath.Join(d, "watch.pid")); pid > 0 && statedir.ProcessAlive(pid) {
			return PruneLive, "no harness record, a watcher still runs"
		}
		if newest, err := NewestChange(d); err == nil && time.Since(newest) < PruneGrace {
			return PruneUnknown, "no harness record, the folder changed under 5 minutes ago"
		}
		return PruneDead, "no harness record"
	}
	_, why := harnessrt.StoppedOwner(c, n)
	if why != "" {
		if strings.Contains(why, "cannot tell") {
			return PruneUnknown, why
		}
		return PruneLive, why
	}
	if strings.TrimSpace(statedir.SessionFile(d, "group")) != "" {
		return PruneDead, "owner stopped; a start would offer it for reuse"
	}
	return PruneDead, "owner stopped"
}

// Dead says a session's number may be taken back. Quiet for six hours is not enough: a
// session whose watcher ended on idle or on an error has no stop mark, yet its agent may still
// run. Only the owner proof prune reads can say the owner is gone.
func Dead(c *clienv.Env, n int) bool {
	if clienv.Live(c, n) || Reserved(c, n) {
		return false
	}
	class, _ := PruneState(c, n)
	return class == PruneDead
}
