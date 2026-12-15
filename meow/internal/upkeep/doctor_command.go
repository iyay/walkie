package upkeep

import (
	"fmt"
	"path/filepath"
	"strconv"

	"walkie/internal/clienv"
	"walkie/internal/lifecycle"
	"walkie/internal/statedir"
)

// walkie doctor lays side by side the facts that status, ls, replies and prune each hold, and
// says for each problem the command that fixes it. It only reads: it never starts the daemon,
// never touches a group and never moves a reply. Each check calls the same function as the
// command it stands for, so the two cannot drift apart.

// Doctor is walkie doctor [<n>] [--push].
func Doctor(c *clienv.Env, args []string) int {
	usage := func() int {
		fmt.Fprint(c.Err, "usage: walkie doctor [<n>] [--push]\n")
		return 2
	}
	n, push := 0, false
	for _, a := range args {
		switch {
		case a == "--push" && !push:
			push = true
		case n == 0 && statedir.SessionNumber.MatchString(a):
			n, _ = strconv.Atoi(a)
		default:
			return usage()
		}
	}
	if n != 0 && !c.SessionExists(n) {
		fmt.Fprintf(c.Err, "walkie doctor: no session #%d\n", n)
		return 2
	}
	r := &DoctorReport{Out: c.Out}
	DoctorDaemon(c, r)
	DoctorGroupCreation(c, r)
	DoctorPush(c, r, push)
	DoctorHooks(r)
	for _, s := range DoctorScope(c, n) {
		doctorSession(c, r, s)
	}
	DoctorWorkspace(c, r, n)
	DoctorOutbox(c, r, n)
	fmt.Fprintf(c.Out, "doctor: %d ok, %d fix, %d unknown\n", r.Ok, r.Fix, r.Unknown)
	if r.Fix > 0 {
		return 1
	}
	return 0
}

// doctorSession checks one session: its owner, watcher, replies, queue and open orders.
func doctorSession(c *clienv.Env, r *DoctorReport, n int) {
	check := func(part string) string { return fmt.Sprintf("session #%d %s", n, part) }
	class, why := lifecycle.PruneState(c, n)
	switch class {
	case lifecycle.PruneLive:
		r.Line("ok", check("owner"), "alive")
	case lifecycle.PruneDead:
		r.Line("fix", check("owner"), "gone; run walkie prune")
	default:
		r.Line("unknown", check("owner"), why)
	}
	// The queue line names the same step as the watcher line, so it is worked out here.
	watching := lifecycle.Watching(c, n)
	resume := fmt.Sprintf("run walkie resume %d", n)
	watch := fmt.Sprintf("in that agent run walkie watch %d", n)
	step := watch
	switch {
	case watching:
		r.Line("ok", check("watcher"), "running")
	// The stop mark is the user's pause. An idle stop leaves its own mark, and for harnesses
	// whose watcher waits through a pause it holds the pause lock too, so idle goes before it.
	case clienv.Paused(c, n):
		r.Line("ok", check("watcher"), fmt.Sprintf("paused by the user; resume with walkie resume %d", n))
		step = resume
	case statedir.FileExists(filepath.Join(c.SessionDir(n), "idle")):
		r.Line("fix", check("watcher"), "stopped after a long quiet; "+resume)
		step = resume
	case clienv.PauseHeld(c, n):
		r.Line("ok", check("watcher"), fmt.Sprintf("paused by the user; resume with walkie resume %d", n))
		step = resume
	case class == lifecycle.PruneLive:
		r.Line("fix", check("watcher"), "not running; "+watch)
	case class == lifecycle.PruneDead:
		step = "run walkie prune"
	}
	DoctorHarness(c, r, n, check("harness"))
	DoctorReplies(c, r, n, check("replies"))
	switch waiting, err := QueuedLines(c.SessionDir(n)); {
	case err != nil:
		r.Line("unknown", check("queue"), "the queue file cannot be read")
	case waiting > 0 && !watching:
		r.Line("fix", check("queue"), fmt.Sprintf("%s wait and no watcher runs; %s", Plural(waiting, "item"), step))
	}
	DoctorOrders(c, r, n, check("orders"))
}
