package lifecycle

import (
	"fmt"

	"walkie/internal/clienv"
	"walkie/internal/harnessrt"
)

// ScopeTargets picks the sessions a command may act on. For "all" a scoped dispatcher gets the
// sessions of its scope, and a scoped worker gets a refusal, since one worker must not end its
// whole workspace. A named session outside the scope is left out with its line on c.Err. It
// returns the sessions to act on and the exit code the refusals call for.
func ScopeTargets(c *clienv.Env, command string, args []string, targets []int) ([]int, int) {
	s := harnessrt.CallerScope(c)
	if !s.Scoped() {
		return targets, 0
	}
	if len(args) == 1 && args[0] == "all" {
		if s.Role != "dispatcher" {
			fmt.Fprintf(c.Err, "walkie %s all: a worker may not act on its whole workspace; name the session.\n", command)
			return nil, 2
		}
		var keep, own []int
		for _, n := range targets {
			switch {
			case s.Refusal(c, n) != "":
			case s.Own[n]:
				own = append(own, n)
			default:
				keep = append(keep, n)
			}
		}
		// A user who asks the dispatcher to pause everything means the dispatcher too. It goes
		// last, so every other session is already paused when its own watcher stops.
		if command == "stop" {
			return append(keep, own...), 0
		}
		// Any other command never ends the shell that runs it, and the output says so.
		for _, n := range own {
			fmt.Fprintln(c.Out, SkippedOwn(n))
		}
		return keep, 0
	}
	var keep []int
	code := 0
	for _, n := range targets {
		// A session that does not exist keeps the command's own message for it.
		if !c.SessionExists(n) {
			keep = append(keep, n)
			continue
		}
		if line := s.Refusal(c, n); line != "" {
			fmt.Fprintln(c.Err, line)
			code = 1
			continue
		}
		keep = append(keep, n)
	}
	return keep, code
}
