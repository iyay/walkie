package launcher

import (
	"strconv"

	"walkie/internal/clienv"
	"walkie/internal/wire"
)

// StatusMark saves a session's mark, ✅ once an order is done. The daemon
// keeps it in a file and never edits the pinned message, since an edit pulls the phone chat
// up. A failed call stays silent and never stops a send.
func StatusMark(c *clienv.Env, n int, mark string) {
	c.Ask(wire.Request{Cmd: "status", To: strconv.Itoa(n), Parts: map[string]string{"mark": mark}})
}
