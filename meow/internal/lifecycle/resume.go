package lifecycle

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"walkie/internal/clienv"
	"walkie/internal/harnessrt"
	"walkie/internal/queue"
	"walkie/internal/resumeall"
	"walkie/internal/statedir"
	"walkie/internal/terminals"
	"walkie/internal/watching"
	"walkie/internal/wire"
)

// Resume wakes a paused session's watcher in the same group. It is the only command that
// clears a pause, and it refuses everything that could take a number or a watcher it does not
// own, so every refusal leaves the session exactly as resumable as it was.
func Resume(c *clienv.Env, ctx context.Context, args []string) int {
	// Only the exact form takes the restart recovery; anything else keeps resume's own checks.
	if len(args) == 1 && args[0] == "all" {
		return resumeall.ResumeAll(c, ctx)
	}
	usage := func() int {
		fmt.Fprint(c.Err, "usage: walkie resume [<session number 1-99>] [--detach | --stream] [--offer <offer>] [--model <model>] [--harness <name> --harness-id <id>]\n")
		return 2
	}
	// An offer start printed and the harness an adapter names come last, each with its value.
	var offer, name, id, model string
	var hasName, hasID bool
flags:
	for len(args) >= 2 {
		value := args[len(args)-1]
		switch args[len(args)-2] {
		case "--offer":
			offer = value
		case "--harness":
			name, hasName = value, true
		case "--harness-id":
			id, hasID = value, true
		case "--model":
			model = value
		default:
			break flags
		}
		args = args[:len(args)-2]
	}
	if offer != "" && (!harnessrt.OfferShape.MatchString(offer) || len(args) == 0) {
		return usage()
	}
	ident, err := harnessrt.NamedIdentity(name, hasName, id, hasID)
	if err != nil {
		fmt.Fprintf(c.Err, "walkie resume: %v\n", err)
		return 2
	}
	// A Codex session is bound to its thread, so a Codex shell resumes as that thread.
	if ident.Name == "Codex" && !hasID {
		if thread := os.Getenv("CODEX_THREAD_ID"); thread != "" {
			ident.ID = thread
		}
	}
	if len(args) > 2 {
		return usage()
	}
	detach := false
	if len(args) > 0 && args[len(args)-1] == "--detach" {
		detach = true
		args = args[:len(args)-1]
	}
	// A stream is a Claude Code watcher that prints items as they come, so it is the foreground
	// watcher below and nothing else.
	stream := false
	if len(args) > 0 && args[len(args)-1] == "--stream" {
		stream = true
		args = args[:len(args)-1]
	}
	if len(args) > 1 {
		return usage()
	}
	var n int
	if len(args) == 1 {
		var ok bool
		if n, ok = statedir.ParseSession(args[0]); !ok {
			return usage()
		}
	} else if found, hasID := harnessrt.SessionsOwnedBy(c, ident); hasID && len(found) == 0 {
		// No number, and a new conversation owns no session yet: the one session it carries on
		// after Claude Code moved it is its own. Else it takes back the session it should have,
		// the way start does, or lists the ones it may take.
		m, release, offers, code := queue.ContinuedSession(c, ident), func() {}, []harnessrt.ReuseOffer(nil), 0
		if m == 0 {
			m, release, offers, code = MatchPaused(c, ident)
		}
		switch {
		case code != 0:
			return code
		case m > 0:
			defer release()
			n = m
		case len(offers) > 0:
			harnessrt.PrintOffers(c, offers, ident, model)
			return 3
		default:
			// Nothing to take; OwnSession says so the usual way.
			_, code = OwnSession(c, ident)
			return code
		}
	} else {
		// No number: the session this shell's own harness started.
		var code int
		if n, code = OwnSession(c, ident); code != 0 {
			return code
		}
	}
	// Codex and OpenCode can only be woken by a detached watcher, so their sessions always
	// come back that way. A caller of another harness takes the session over below, so the
	// watcher must fit the caller.
	runs := harnessrt.SessionIdentity(c, n).Name
	if ident.Name != "" && ident.ID != "" {
		runs = ident.Name
	}
	if runs == "Codex" || runs == "OpenCode" {
		detach = true
	}
	// Codex and OpenCode always come back detached, which has no stream; refuse before
	// anything changes.
	if stream && detach {
		return usage()
	}
	if !c.SessionExists(n) {
		fmt.Fprintf(c.Err, "session #%d does not exist; run walkie start for a new session\n", n)
		return 1
	}
	d := c.SessionDir(n)
	// A session without a group has nothing to watch: close is what frees its number.
	if strings.TrimSpace(statedir.SessionFile(d, "group")) == "" {
		fmt.Fprintf(c.Err, "session #%d has no group; run walkie close %d to free its number\n", n, n)
		return 1
	}
	// A conversation Claude Code moved here from the session's own takes the session along
	// first, so it is the owner below and is never handed back to its old pane.
	if offer == "" {
		queue.FollowConversation(c, n, ident)
	}
	// A Claude Code process in another conversation is not this session's agent, whatever id
	// it brings, so it takes neither the session nor its watcher.
	if harnessrt.RunsAnotherConversation(c, n, ident.Name, ident.ID) {
		fmt.Fprintln(c.Err, harnessrt.AnotherConversationLine(n))
		return 1
	}
	harnessrt.RefreshIcon(c, n, d)
	// A same-process Codex reset needs fresh native status after this agent turn ends.
	if strings.TrimSpace(statedir.SessionFile(d, "harness")) == "Codex" {
		pane, hasPane := terminals.SessionPane(d)
		if offer == "" && queue.SessionOfThisProcess(c) == n && hasPane && terminals.PaneReadable(pane) {
			resp, why := c.AskText(wire.Request{Cmd: "codexreset", To: strconv.Itoa(n)})
			if why != "" {
				fmt.Fprintln(c.Err, why)
				return 1
			}
			if !resp.OK {
				fmt.Fprintln(c.Err, resp.Error)
				return 1
			}
			fmt.Fprintf(c.Out, "session #%d: recovery queued; finish this turn so walkie can verify native /status at the idle prompt\n", n)
			return 0
		}
		if harnessrt.CodexResetPending(d) {
			fmt.Fprintf(c.Err, "session #%d: Codex reset is suspended; run walkie resume %d from its owning Codex context\n", n, n)
			return 1
		}
	}
	// Only the owner agent itself can take a live Claude Code, omp or pi session back, so any
	// other caller hands the resume to the daemon, which types it into the owner's pane.
	if offer == "" && queue.HandsOver(c, n, ident) {
		if code := queue.HandOverResume(c, n, ident); code >= 0 {
			return code
		}
	}
	// A session another session of this harness left behind moves to this one first, so the
	// watcher started below hands its replies here.
	movedHere := false
	// The session's own harness session may run in a new process now; the record follows it.
	harnessrt.RefreshOwner(c, n, ident)
	to, moves, why := harnessrt.TakeoverTarget(c, n, ident)
	if why != "" {
		fmt.Fprintf(c.Err, "session #%d: %s; nothing changed\n", n, why)
		return 1
	}
	if offer != "" && !moves {
		// The offered session is gone or became this session's own, so the offer is stale.
		fmt.Fprintf(c.Err, "session #%d: it is not the session that was offered; nothing changed; run walkie start again\n", n)
		return 1
	}
	if moves {
		release, code := harnessrt.TakeOverSession(c, n, to, offer)
		if code != 0 {
			return code
		}
		defer release()
		movedHere = true
	}
	// The old harness's model would be a wrong claim now another harness runs the session. The
	// same harness keeps its model unless the agent gives one: then that one is the live model,
	// and a wrong one from the first start is fixed by running up again. A file that cannot be
	// written only makes /context and the next pin say the wrong model.
	if (moves && to.Harness != "") || (model != "" && harnessrt.SessionIdentity(c, n).Name == ident.Name) {
		if err := statedir.WriteFile(filepath.Join(d, "model"), ResolveModel(d, model, ident)+"\n"); err != nil {
			fmt.Fprintf(c.Err, "session #%d: model not saved: %v\n", n, err)
		}
	}
	// A Claude Code, omp or pi watcher waits through a pause in its own process and comes back
	// once the marks are gone, so a resume for the same owner starts nothing. A takeover above
	// already ended that waiter.
	if !moves && clienv.PauseHeld(c, n) {
		if err := ClearPauseMarks(c, n); err != nil {
			fmt.Fprintf(c.Err, "session #%d: cannot clear the pause: %v\n", n, err)
			return 1
		}
		fmt.Fprintf(c.Out, "session #%d: the paused watcher took over\n", n)
		return 0
	}
	// A live watcher already owns the session, so a second one would fight it for replies.
	// The lock goes first: a watcher that was just stopped keeps its lease until it is gone,
	// and the lock is what is free once it is.
	if !clienv.WatchLockFrees(c, n) || clienv.WatchedByOther(c, n) {
		fmt.Fprintf(c.Err, "session #%d %v\n", n, watching.ErrAlreadyWatched)
		return 1
	}
	// The pause goes last, once nothing can refuse the resume any more.
	paused := clienv.Paused(c, n)
	if paused {
		if err := os.Remove(filepath.Join(d, "stop")); err != nil {
			// A watcher started now would stop on its first poll, so say it did not run.
			fmt.Fprintf(c.Err, "session #%d: cannot clear the pause: %v\n", n, err)
			return 1
		}
	}
	// A session paused for longer than the live window would read as dead, and start could
	// take its number while this watcher runs; seen now makes it live again.
	clienv.TouchSeen(d)
	// A failed write keeps the older PATH, which still finds the harness most of the time.
	NotePath(c, d)
	// A watcher that ended on the idle stop left its mark; waking the session takes it away
	// and opens a new idle window.
	restoreIdle := watching.ReopenIdle(c, n)
	restorePause := func(mark bool) {
		// The watcher never ran, so a session that had a mark goes back to paused. A refusal
		// before any watcher was considered changes nothing, so an unmarked session keeps none.
		if mark {
			statedir.WriteFile(filepath.Join(d, "stop"), "")
		}
		restoreIdle()
		// A moved session stays moved, so the caller learns where it is and that nothing
		// watches it.
		if movedHere {
			fmt.Fprintf(c.Err, "session #%d is bound to this %s now, but no watcher runs and it stays paused; run walkie resume %d\n", n, harnessrt.OwnerNoun(harnessrt.SessionIdentity(c, n).Name), n)
		}
	}
	if detach {
		if code := watching.Watch(c, ctx, []string{strconv.Itoa(n), "--detach"}); code != 0 {
			restorePause(paused)
			return code
		}
		return 0
	}
	// In the foreground this process becomes `walkie watch <n>`, the command line stop and the
	// ask guard know as the session's watcher; a watcher run inside `walkie resume` is unseen.
	exe, err := statedir.ExePath()
	if err != nil {
		restorePause(true)
		fmt.Fprintf(c.Err, "walkie: cannot find my own program: %v\n", err)
		return 1
	}
	argv := []string{exe, "watch", strconv.Itoa(n), "--resumed"}
	if stream {
		argv = append(argv, "--stream")
	}
	if err := ResumeExec(argv); err != nil {
		restorePause(true)
		fmt.Fprintf(c.Err, "walkie: cannot start the watcher: %v\n", err)
		return 1
	}
	return 0
}
