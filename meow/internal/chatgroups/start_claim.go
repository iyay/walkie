package chatgroups

import (
	"os"
	"strings"

	"walkie/internal/clienv"
	"walkie/internal/statedir"
	"walkie/internal/workspaces"
)

// BoundGroup is the phone group this start was launched for, when the record proves it. A value
// that does not match is ignored, so an environment value can never take a group over.
func BoundGroup(c *clienv.Env, wsID string) (PendingGroup, bool) {
	group := strings.TrimSpace(os.Getenv("WALKIE_GROUP"))
	launch := workspaces.EnvLaunch()
	if group == "" || launch == "" {
		return PendingGroup{}, false
	}
	p, err := LoadPendingGroup(c.Dir, group)
	if err != nil || p.Dead || p.Workspace != wsID || p.Launch != launch {
		return PendingGroup{}, false
	}
	return p, true
}

// StaleClaim says WALKIE_GROUP names a group walkie already adopted and then left, with no
// pending record any more. The agent that kept the variable after a close is not a phone
// launch now, so its start goes on as a normal one. A claim with a pending record is judged
// by BoundGroup as before.
func StaleClaim(c *clienv.Env) bool {
	group := strings.TrimSpace(os.Getenv("WALKIE_GROUP"))
	path, err := PendingGroupPath(c.Dir, group)
	if err != nil {
		return false
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		return false
	}
	for _, id := range strings.Split(statedir.SessionFile(c.Dir, "left-groups"), "\n") {
		if strings.TrimSpace(id) == group {
			return true
		}
	}
	return false
}
