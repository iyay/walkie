package lifecycle

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"syscall"

	"walkie/internal/clienv"
	"walkie/internal/delivery"
	"walkie/internal/harnessrt"
	"walkie/internal/statedir"
)

// ResumeExec replaces this process with the watcher. It returns only when that fails. A test
// replaces it so nothing is replaced.
var ResumeExec = func(argv []string) error {
	return syscall.Exec(argv[0], argv, os.Environ())
}

// List prints every session that still holds a number: live, paused with its group, or quiet
// with an owner that may still run. Only a dead session is left out, since start may take its
// number back.
func List(c *clienv.Env) int {
	// Each number is read from disk, so the order is the same as the scripts: 2 before 10.
	for n := 1; n <= statedir.MaxSession; n++ {
		if !c.SessionExists(n) || Dead(c, n) {
			continue
		}
		d := c.SessionDir(n)
		// A paused waiter stays in watch.pid but watches nothing until a resume.
		waiting := clienv.PauseHeld(c, n)
		watching := "no"
		if Watching(c, n) {
			watching = "yes"
		}
		// A session started before harnesses were recorded keeps the older line.
		harness := ""
		if name := strings.TrimSpace(statedir.SessionFile(d, "harness")); name != "" {
			harness = " · harness " + name
		}
		// A session made before names has no word, so its line stays as it was.
		named := ""
		if name := strings.TrimSpace(statedir.SessionFile(d, "name")); name != "" {
			named = " · name " + name
		}
		// Replies nobody could confirm are visible here: they are a question for the user.
		uncertain := ""
		maybe, refused := delivery.NewStore(c.Dir).Waiting(n)
		for _, part := range []struct {
			k     int
			label string
		}{{maybe, "uncertain"}, {refused, "refused"}} {
			if part.k == 0 {
				continue
			}
			word := "replies"
			if part.k == 1 {
				word = "reply"
			}
			uncertain += fmt.Sprintf(" · %d %s %s", part.k, word, part.label)
		}
		// A paused session is still reserved, so the list says so and its number is not
		// free to a start.
		paused := ""
		if clienv.Paused(c, n) || waiting {
			paused = " · paused"
		}
		if waiting {
			paused += " · waiting resume"
		}
		// Quiet for six hours but not proven gone: its owner may still run, so start keeps
		// its number. The word tells the user why it is listed.
		if !clienv.Live(c, n) && !Reserved(c, n) {
			paused = " · stale"
		}
		fmt.Fprintf(c.Out, "@%d · %s%s%s · last seen %s%s · watching %s%s\n", n, strings.TrimSpace(statedir.SessionFile(d, "label")), named, harness, delivery.LastSeen(d).Format("15:04"), paused, watching, uncertain)
	}
	return 0
}

// OwnSession finds the one session this shell's harness started, by the harness's own id for
// its session. It never guesses: no match or more than one match is refused with the numbers.
func OwnSession(c *clienv.Env, ident harnessrt.Identity) (int, int) {
	found, hasID := harnessrt.SessionsOwnedBy(c, ident)
	if !hasID {
		fmt.Fprintln(c.Err, "this shell has no harness session id; run walkie resume <n>")
		return 0, 1
	}
	switch len(found) {
	case 1:
		return found[0], 0
	case 0:
		fmt.Fprintln(c.Err, "no session belongs to this shell; run walkie resume <n>, or walkie start for a new one")
		return 0, 1
	}
	names := make([]string, len(found))
	for i, n := range found {
		names[i] = "#" + strconv.Itoa(n)
	}
	fmt.Fprintf(c.Err, "several sessions belong to this shell (%s); run walkie resume <n>\n", strings.Join(names, ", "))
	return 0, 1
}
