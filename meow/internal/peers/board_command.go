package peers

import (
	"fmt"
	"strconv"

	"walkie/internal/clienv"
	"walkie/internal/statedir"
	"walkie/internal/wire"
)

// Board is walkie board <n>.
func Board(c *clienv.Env, args []string) int {
	usage := func() int {
		fmt.Fprint(c.Err, "usage: walkie board <n> [--doing \"<one line>\" | --idle]\n")
		return 2
	}
	if len(args) == 0 || !statedir.SessionNumber.MatchString(args[0]) {
		return usage()
	}
	n, _ := strconv.Atoi(args[0])
	if !c.SessionExists(n) {
		fmt.Fprintf(c.Err, "walkie board: no session #%d\n", n)
		return 2
	}
	if len(args) > 1 {
		return boardFlag(c, n, args[1:])
	}
	if WorkspaceOf(c, n) == "" {
		fmt.Fprintf(c.Out, "session #%d has no workspace, so it has no board\n", n)
		return 0
	}
	printBoard(c, c.Out, n)
	return 0
}

// boardFlag is walkie board <n> --doing "<text>" or --idle, for harnesses with no prompt hook.
func boardFlag(c *clienv.Env, n int, args []string) int {
	usage := func() int {
		fmt.Fprint(c.Err, "usage: walkie board <n> [--doing \"<one line>\" | --idle]\n")
		return 2
	}
	var r wire.Request
	switch {
	case len(args) == 1 && args[0] == "--idle":
		r = boardRequest(n, "", "", true)
	case len(args) == 2 && args[0] == "--doing":
		r = boardRequest(n, args[1], ".", false)
	default:
		return usage()
	}
	resp, err := askBoard(c, r)
	if err != nil {
		fmt.Fprintln(c.Err, "walkie board: the walkie daemon did not answer")
		return 1
	}
	if !resp.OK {
		fmt.Fprintln(c.Err, "walkie board: "+resp.Error)
		return 1
	}
	return 0
}
