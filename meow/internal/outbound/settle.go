package outbound

import (
	"fmt"
	"strconv"

	"walkie/internal/clienv"
	"walkie/internal/statedir"
	"walkie/internal/wire"
)

// Settle closes this session's open reactions when they need no answer. The agent runs it, so
// a reaction that asked for nothing does not keep its 💭.
func Settle(c *clienv.Env, args []string) int {
	if len(args) != 1 {
		fmt.Fprint(c.Err, "usage: walkie settle <n>\n")
		return 2
	}
	n, ok := statedir.ParseSession(args[0])
	if !ok {
		fmt.Fprint(c.Err, "usage: walkie settle <n>\n")
		return 2
	}
	if !c.SessionExists(n) {
		fmt.Fprintf(c.Err, "session #%d does not exist; run walkie start first\n", n)
		return 2
	}
	if resp, why := c.AskText(wire.Request{Cmd: "settle", To: strconv.Itoa(n)}); !resp.OK {
		fmt.Fprintf(c.Out, "NOT SETTLED: %s\n", why)
		return 1
	}
	fmt.Fprintln(c.Out, "settled")
	return 0
}
