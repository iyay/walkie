package clienv

import (
	"os"
	"path/filepath"
	"strings"

	"walkie/internal/statedir"
)

// OffWhatsApp says why session n is not on WhatsApp right now, in words a person can read:
// it has no group, nobody paused it, it is idle, or the daemon is off. An empty answer means it
// is on WhatsApp. This is the one place the channel rule lives; watching.OnWhatsApp and walkie say ask it.
// A missing idle file means the session is not idle.
func OffWhatsApp(c *Env, n int) string {
	d := c.SessionDir(n)
	if strings.TrimSpace(statedir.SessionFile(d, "group")) == "" {
		return "no group"
	}
	marks := []struct{ path, why string }{
		{filepath.Join(d, "stop"), "paused"},
		{filepath.Join(d, "idle"), "idle"},
		{OffMark(c), "daemon off"},
	}
	for _, mark := range marks {
		if _, err := os.Stat(mark.path); err == nil {
			return mark.why
		}
	}
	return ""
}

// BoundSession is the one session whose harness id is harnessID. Zero means none, or more than
// one: with two matches there is no telling which the harness meant, so nobody is chosen.
func BoundSession(c *Env, harnessID string) int {
	found := 0
	for n := 1; n <= statedir.MaxSession; n++ {
		if strings.TrimSpace(statedir.SessionFile(c.SessionDir(n), "harness-id")) != harnessID {
			continue
		}
		if found != 0 {
			return 0
		}
		found = n
	}
	return found
}
