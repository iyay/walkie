package harnessrt

import (
	"strings"

	"walkie/internal/clienv"
	"walkie/internal/statedir"
)

// RecoveryOwner is the real owner check. Codex proves its owner by the thread writer lock, so
// it is asked that way; every other harness by its owner record.
func RecoveryOwner(c *clienv.Env) func(n int) OwnerLive {
	return func(n int) OwnerLive {
		if strings.TrimSpace(statedir.SessionFile(c.SessionDir(n), "harness")) != "Codex" {
			return OwnerLiveness(c, n)
		}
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
	}
}
