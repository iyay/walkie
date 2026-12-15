package clienv

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"

	"walkie/internal/brief"
	"walkie/internal/terminals"
	"walkie/internal/wire"
)

// NameSession asks the daemon to give session n's pane, tab and harness conversation its group
// name. The answer waits for the tab rename and one look at the pane; a busy pane is waited for
// by the daemon alone. A daemon that cannot be reached costs one line in daemon.log, and the
// caller goes on.
func NameSession(c *Env, n int) {
	r, why := c.AskText(wire.Request{Cmd: "namesession", To: strconv.Itoa(n)})
	if r.OK {
		return
	}
	if f, err := os.OpenFile(filepath.Join(c.Dir, "daemon.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600); err == nil {
		fmt.Fprintf(f, "walkie: cannot name session #%d: %s\n", n, brief.Line(why))
		f.Close()
	}
}

// SamePane says whether two records name the same terminal pane. Fields that only describe it,
// like the terminal app, do not count. The tmux server pid counts, since a restarted server
// hands out the same pane ids on the same socket.
func SamePane(a, b terminals.PaneRecord) bool {
	return a.Backend == b.Backend && a.Pane == b.Pane && a.Socket == b.Socket && a.Session == b.Session && a.ServerPID == b.ServerPID
}

// RecordHarnessPIDAndName records the harness process and its pane outside a start, and names
// the session when the pane moved, so a resumed session in a new pane shows its group name.
func RecordHarnessPIDAndName(c *Env, n int, d, harness string) bool {
	before, _ := terminals.SessionPane(d)
	if !terminals.RecordHarnessPID(d, harness) {
		return false
	}
	if after, ok := terminals.SessionPane(d); ok && after.Pane != "" && !SamePane(before, after) {
		NameSession(c, n)
	}
	return true
}
