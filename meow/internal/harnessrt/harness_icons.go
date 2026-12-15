package harnessrt

import (
	"fmt"
	"strings"

	"walkie/internal/clienv"
	"walkie/internal/statedir"
	"walkie/internal/wire"
)

// Group icons come from the bundled logos, one transparent PNG per harness, so a session group
// shows which agent talks there without a network call. Each logo is already the size it shows
// at. The sources of each file are named in README.md.

// RefreshIcon gives a group made before the current icons its new one, once. The daemon notes
// the version after each set, so a group that already shows it is left alone. A refused set
// only warns: the resume goes on, and the next resume tries again.
func RefreshIcon(c *clienv.Env, n int, d string) {
	if strings.TrimSpace(statedir.SessionFile(d, "icon")) == HarnessIconVersion {
		return
	}
	// A dispatcher's group is the Announcement. walkie never made that chat, so it takes no
	// harness icon, and asking would only warn on every resume.
	if statedir.IsDispatcherRole(d) {
		return
	}
	group := strings.TrimSpace(statedir.SessionFile(d, "group"))
	harness := strings.TrimSpace(statedir.SessionFile(d, "harness"))
	if resp, why := c.AskText(wire.Request{Cmd: "groupphoto", To: group, Parts: map[string]string{"harness": harness}}); !resp.OK {
		fmt.Fprintf(c.Err, "session #%d: no group icon: %s\n", n, why)
	}
}
