package outbound

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"

	"walkie/internal/clienv"
	"walkie/internal/statedir"
)

// ReviewOffFile marks a session whose user asked for no more review documents. With no file
// the session sends them, so every new session starts on.
const ReviewOffFile = "review-off"

// Review turns one session's review document sends on or off, or says which it is. Only
// send --review reads it; a file the user asks for with --doc still goes out.
func Review(c *clienv.Env, args []string) int {
	usage := func() int {
		fmt.Fprint(c.Err, "usage: walkie review <n> on|off|status\n")
		return 2
	}
	if len(args) != 2 {
		return usage()
	}
	n, ok := statedir.ParseSession(args[0])
	word := args[1]
	if !ok || (word != "on" && word != "off" && word != "status") {
		return usage()
	}
	if !c.SessionExists(n) {
		fmt.Fprintf(c.Err, "walkie: session #%d does not exist\n", n)
		return 1
	}
	mark := filepath.Join(c.SessionDir(n), ReviewOffFile)
	var err error
	switch word {
	case "off":
		err = statedir.WriteFile(mark, "")
	case "on":
		if err = os.Remove(mark); os.IsNotExist(err) {
			err = nil
		}
	}
	if err != nil {
		fmt.Fprintf(c.Err, "walkie: cannot save the review setting: %v\n", err)
		return 1
	}
	if ReviewAllowed(c.Dir, n) {
		fmt.Fprintln(c.Out, "on")
	} else {
		fmt.Fprintln(c.Out, "off")
	}
	return 0
}

// ReviewAllowed says whether session n may send review documents. A mark that cannot be read
// counts as off, so a broken setting never sends a file the user turned off.
func ReviewAllowed(state string, n int) bool {
	_, err := os.Stat(filepath.Join(state, "sessions", strconv.Itoa(n), ReviewOffFile))
	return os.IsNotExist(err)
}
