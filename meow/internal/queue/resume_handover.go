package queue

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"walkie/internal/clienv"
	"walkie/internal/harnessrt"
	"walkie/internal/ownership"
	"walkie/internal/statedir"
	"walkie/internal/terminals"
	"walkie/internal/wire"
)

// ResumeCommands are what a Claude Code, omp or pi agent types to take its own session back. A
// resume only counts from inside that agent, so walkie types it there or names it for the user.
var ResumeCommands = map[string]string{"Claude Code": "/walkie resume %d", "OMP": "/skill:walkie resume %d", "pi": "/skill:walkie resume %d"}

// HandOverResume asks the daemon to deliver session n's resume to its owner's pane and says
// what happened. A refusal names the reason and fails, so an agent that ran it can tell. -1
// means there is nothing to hand over, and the usual resume goes on.
func HandOverResume(c *clienv.Env, n int, ident harnessrt.Identity) int {
	// A paused watcher that still waits in the owner wakes the usual way. A session of the same
	// harness keeps its usual answer too (its owner is alive). Any other caller would start a
	// second watcher in itself, so it only hears that the session is watched.
	sameHarness := ident.Name == strings.TrimSpace(statedir.SessionFile(c.SessionDir(n), "harness"))
	// A same-harness caller on a session with no pause mark keeps today's answer: its owner is
	// alive, so it may not take the session over.
	if sameHarness && !PauseMarked(c, n) {
		return -1
	}
	if !StillPaused(c, n) {
		if clienv.PauseHeld(c, n) || sameHarness {
			return -1
		}
		fmt.Fprintf(c.Err, "session #%d is already watched\n", n)
		return 1
	}
	resp, why := c.AskText(wire.Request{Cmd: "deliverresume", To: strconv.Itoa(n)})
	if why != "" {
		fmt.Fprintln(c.Err, why)
		return 1
	}
	if !resp.OK {
		fmt.Fprintln(c.Err, resp.Error)
		return 1
	}
	fmt.Fprintf(c.Out, "Handed to walkie; it types the resume into #%d's pane when it is idle.\n", n)
	return 0
}

// PaneState prints what a delivery would read in session n's pane: idle, or busy with the
// reason. It never types, so the rules can be checked against real panes.
func PaneState(c *clienv.Env, ctx context.Context, args []string) int {
	if len(args) != 1 {
		fmt.Fprintln(c.Err, "usage: walkie pane-state <n>")
		return 2
	}
	n, ok := statedir.ParseSession(args[0])
	if !ok || !c.SessionExists(n) {
		fmt.Fprintf(c.Err, "walkie pane-state: no session %q\n", args[0])
		return 1
	}
	d := c.SessionDir(n)
	harness := strings.TrimSpace(statedir.SessionFile(d, "harness"))
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	pane, owned := terminals.PaneOwned(ctx, terminals.RealTermRun, d)
	switch {
	case !owned:
		fmt.Fprintln(c.Out, "busy: the pane no longer runs the session's agent")
	default:
		if idle, why := terminals.PaneScreenIdle(ctx, terminals.RealTermRun, pane, harness); idle {
			fmt.Fprintln(c.Out, "idle")
		} else {
			fmt.Fprintln(c.Out, "busy: "+why)
		}
	}
	return 0
}

// HandsOver says whether a resume of session n from this caller goes to the daemon instead of
// running here: the session runs in a harness walkie can type into, the caller is not its
// owner, and the owner is alive. A stopped or unknown owner keeps today's takeover and refusal.
func HandsOver(c *clienv.Env, n int, ident harnessrt.Identity) bool {
	d := c.SessionDir(n)
	harness := strings.TrimSpace(statedir.SessionFile(d, "harness"))
	if _, ok := ResumeCommands[harness]; !ok {
		return false
	}
	// With no pane on record there is nothing to hand over to, so today's answer stands. A pane
	// walkie cannot read (herdr) still goes to the daemon, which refuses it with the command.
	if pane, ok := terminals.SessionPane(d); !ok || pane.Backend == "" || pane.Pane == "" {
		return false
	}
	if harness == ident.Name && harnessrt.OwnedBy(strings.TrimSpace(statedir.SessionFile(d, "harness-id")), ident) {
		return false
	}
	// An agent whose id drifted is still the owner when its own process is the recorded one.
	// Handing over would type its own resume back into its pane, again and again.
	if harness == ident.Name {
		if rec, err := ownership.Find(harness); err == nil {
			if pid, ok := ownership.SessionHarnessPID(d); ok && pid == rec {
				return false
			}
		}
	}
	_, alive, why := harnessrt.OwnerCheck(c, n)
	return alive && why == ""
}
