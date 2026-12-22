package lifecycle

import (
	"fmt"
	"strconv"

	"walkie/internal/clienv"
	"walkie/internal/statedir"
	"walkie/internal/wire"
)

// tellSessionStarted asks the daemon to say in session n's group which agent started there. asked
// is the effort the user asked for, so the group can hear when the agent runs another one. The
// session works without that line, so a daemon that cannot say it is only a warning.
func tellSessionStarted(c *clienv.Env, n int, asked string) {
	resp, why := c.AskText(wire.Request{Cmd: "sessionstarted", Parts: map[string]string{"session": strconv.Itoa(n), "asked": asked}})
	if !resp.OK {
		fmt.Fprintf(c.Err, "warning: session #%d: its group will not hear the model and effort: %s\n", n, why)
	}
}

// startInAnnouncement binds dispatcher session n to the Announcement of its workspace, which then
// hears what started. One that takes its role back still talks where it did, so nothing started
// there.
func startInAnnouncement(c *clienv.Env, n int, d, wsID string) error {
	had := statedir.SessionFile(d, "group")
	if err := JoinAnnouncement(c, n, d, wsID); err != nil {
		return err
	}
	if statedir.SessionFile(d, "group") != had {
		tellSessionStarted(c, n, "")
	}
	return nil
}
