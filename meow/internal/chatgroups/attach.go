package chatgroups

import (
	"fmt"
	"strings"

	"walkie/internal/clienv"
	"walkie/internal/wire"
)

// Attach is walkie attach <n> --group <name>: it asks the daemon to move session n into the
// existing group of that name.
func Attach(c *clienv.Env, args []string) int {
	if len(args) < 3 || args[1] != "--group" || strings.TrimSpace(strings.Join(args[2:], " ")) == "" {
		fmt.Fprintln(c.Err, "usage: walkie attach <n> --group <group name>")
		return 2
	}
	r, why := c.AskText(wire.Request{Cmd: "attachgroup", To: args[0], Name: strings.Join(args[2:], " ")})
	if !r.OK {
		fmt.Fprintln(c.Err, "attach:", why)
		return 1
	}
	fmt.Fprintln(c.Out, r.Text)
	return 0
}
