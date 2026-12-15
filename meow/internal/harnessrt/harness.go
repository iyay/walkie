package harnessrt

import (
	"strings"

	"walkie/internal/clienv"
	"walkie/internal/harnesskit"
	"walkie/internal/statedir"
)

// identityFor builds the identity of a legacy session from what its folder holds.
func identityFor(name, id string) Identity {
	if name == "" {
		return Identity{}
	}
	return Identity{Name: name, Tag: harnesskit.HarnessTag(name), Short: harnesskit.ShortFor(name), ID: id}
}

// SessionIdentity is the harness a session was started in. An old session with no record
// falls back to what this shell looks like, so its group name still reads right.
func SessionIdentity(c *clienv.Env, n int) Identity {
	d := c.SessionDir(n)
	if ident := identityFor(strings.TrimSpace(statedir.SessionFile(d, "harness")), strings.TrimSpace(statedir.SessionFile(d, "harness-id"))); ident.Name != "" {
		return ident
	}
	return DetectIdentity()
}
