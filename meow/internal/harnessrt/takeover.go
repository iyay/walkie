package harnessrt

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"walkie/internal/clienv"
	"walkie/internal/ownership"
	"walkie/internal/statedir"
	"walkie/internal/wire"
)

// A session may move to a new harness session only when the one that owns it has stopped.
// Codex proves that with its thread writer lock (codex_binding.go). Every other harness proves
// it with the harness process walkie found above itself at start: its pid and when it started,
// so a pid that a later program reused never counts as the same owner. A Claude Code session
// started before walkie kept that record is checked in Claude's own list of live sessions.

// TakeoverTarget says who a resume of session n by this caller would move it to: any caller
// that runs another session than the one on record. A caller of another harness takes the
// harness too, so its messages carry its own name. A session that names no owner at all has
// nobody to take it from, so it resumes the way it always did. When the caller would take it
// over but cannot prove which harness runs it, the reason says why.
func TakeoverTarget(c *clienv.Env, n int, ident Identity) (SessionOwner, bool, string) {
	return TakeoverTargetFor(c, n, ident, false)
}

// TakeoverTargetFor is TakeoverTarget. A claimed takeover stops the old agent itself, and a
// paused watcher ends with its agent, so for it a waiting watcher is no reason to refuse.
func TakeoverTargetFor(c *clienv.Env, n int, ident Identity, claimed bool) (SessionOwner, bool, string) {
	d := c.SessionDir(n)
	harness := strings.TrimSpace(statedir.SessionFile(d, "harness"))
	owner := strings.TrimSpace(statedir.SessionFile(d, "harness-id"))
	if harness == "" || owner == "" || ident.Name == "" || ident.ID == "" || (harness == ident.Name && OwnedBy(owner, ident)) {
		return SessionOwner{}, false, ""
	}
	// A paused watcher that still waits in the owner means the owner lives. Resume wakes it
	// the usual way, so a caller of another harness has nothing to take.
	if !claimed && harness != ident.Name && clienv.PauseHeld(c, n) {
		return SessionOwner{}, false, ""
	}
	// The id stays with the session that already holds it. Every takeover asks this before it
	// stops an old agent or a watcher, so a refusal changes nothing.
	if m := IDHolder(c, n, ident.ID); m != 0 {
		return SessionOwner{}, false, fmt.Sprintf("session #%d already holds this harness id", m)
	}
	to, why := callerOwner(ident)
	if why != "" {
		return SessionOwner{}, false, why
	}
	if harness != ident.Name {
		to.Harness = ident.Name
	}
	return to, true, ""
}

// callerOwner is the caller as an owner of its own harness: its id and the evidence that ties
// the id to it.
func callerOwner(ident Identity) (SessionOwner, string) {
	switch ident.Name {
	case "Codex":
		if to, ok := codexCaller(ident.ID); ok {
			return to, ""
		}
		return SessionOwner{}, "cannot find this shell's Codex thread and home to move it to"
	case "OpenCode":
		// The plugin names the OpenCode session from its own invocation.
		return SessionOwner{ID: ident.ID}, ""
	}
	rec, err := ownership.Find(ident.Name)
	if err != nil {
		return SessionOwner{}, fmt.Sprintf("cannot find this %s's own process to move it to: %v", ident.Name, err)
	}
	data, _ := json.Marshal(rec)
	return SessionOwner{ID: ident.ID, Evidence: string(data)}, ""
}

// TakeOverSession moves session n to the caller once its owner has stopped. The takeover lock
// means two resumes never move one session at the same time; the caller keeps it until the new
// watcher runs. The old watcher is stopped and its lock is free before the owner changes, so no
// watcher ever hands a reply to a half-moved session. Every failure says who owns the session
// now and whether it is paused. A non-empty offer is the one start printed, and the session
// must still be exactly the one it named.
func TakeOverSession(c *clienv.Env, n int, to SessionOwner, offer string) (func(), int) {
	d := c.SessionDir(n)
	lock, err := os.OpenFile(filepath.Join(d, "takeover.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		fmt.Fprintf(c.Err, "session #%d: cannot open the takeover lock: %v\n", n, err)
		return nil, 1
	}
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		lock.Close()
		fmt.Fprintf(c.Err, "session #%d: another resume is taking it over; try again in a moment\n", n)
		return nil, 1
	}
	release := func() {
		syscall.Flock(int(lock.Fd()), syscall.LOCK_UN)
		lock.Close()
	}
	fail := func(format string, args ...any) (func(), int) {
		release()
		fmt.Fprintf(c.Err, "session #%d: "+format+"\n", append([]any{n}, args...)...)
		return nil, 1
	}
	from, why := resumeOwner(c, n)
	if why != "" {
		return fail("%s; nothing changed", why)
	}
	// An offer from start is checked under the lock, so the session it named cannot change
	// between this check and the move.
	if offer != "" && OfferPrint(n, strings.TrimSpace(statedir.SessionFile(d, "group")), from) != offer {
		return fail("it is not the session that was offered; nothing changed; run walkie start again")
	}
	// Walkie may have left the group after the offer was printed. Orders sent there would
	// reach nobody, so the offer no longer counts.
	if offer != "" && LeftGroups(c)[strings.TrimSpace(statedir.SessionFile(d, "group"))] {
		return fail("walkie already left its group; nothing changed; run walkie start again")
	}
	harness := strings.TrimSpace(statedir.SessionFile(d, "harness"))
	// The stop mark keeps a new watcher from starting while the session moves, and tells the
	// old one to end. Its pid file stays when it cannot be stopped, so stop can still find it.
	paused := clienv.Paused(c, n)
	stop := filepath.Join(d, "stop")
	if err := statedir.WriteFile(stop, ""); err != nil {
		return fail("cannot pause it to move it: %v; nothing changed", err)
	}
	if !clienv.StopWatcherWithReason(c, n, fmt.Sprintf("WATCHER STOPPED: walkie resume moved session #%d", n)) || clienv.WatchedByOther(c, n) {
		if !paused {
			os.Remove(stop)
		}
		return fail("its watcher did not stop, so it stays with %s; nothing changed", ownerName(harness, from.ID))
	}
	// The old owner may have come back while its watcher stopped. Then it keeps the session.
	if again, why := resumeOwner(c, n); why != "" || again != from {
		if why == "" {
			why = "it was moved to another owner meanwhile"
		}
		return fail("%s; its watcher is stopped and it stays paused", why)
	}
	if err := RebindSession(c, n, from, to); err != nil {
		return fail("%v; its watcher is stopped and it stays paused", err)
	}
	now := harness
	if to.Harness != "" {
		now = to.Harness
	}
	fmt.Fprintf(c.Out, "session #%d: moved from %s to this %s\n", n, ownerName(harness, from.ID), OwnerNoun(now))
	if now != harness {
		TellHarnessMove(c, n, harness, now)
	}
	return release, 0
}

// TellHarnessMove shows the new harness in session n's group: its icon, and one line that says
// why the agent's name changed. The same harness keeps its icon and hears it restarted. Neither
// can undo the move, so a refusal only warns.
func TellHarnessMove(c *clienv.Env, n int, was, now string) {
	group := strings.TrimSpace(statedir.SessionFile(c.SessionDir(n), "group"))
	if group == "" {
		return
	}
	text := fmt.Sprintf("Session #%d restarted in %s.", n, now)
	if was != now {
		if resp, why := c.AskText(wire.Request{Cmd: "groupphoto", To: group, Parts: map[string]string{"harness": now}}); !resp.OK {
			fmt.Fprintf(c.Err, "session #%d: no group icon for %s: %s\n", n, now, why)
		}
		text = fmt.Sprintf("Session #%d moved from %s to %s.", n, was, now)
	}
	if resp, why := c.AskText(wire.Request{Cmd: "send", To: group, Text: text}); !resp.OK {
		fmt.Fprintf(c.Err, "session #%d: the group did not hear about the move: %s\n", n, why)
	}
}

// LeftGroups reads state/left-groups, the groups walkie has left, one id per line.
// A missing file means walkie left none.
func LeftGroups(c *clienv.Env) map[string]bool {
	set := map[string]bool{}
	for _, id := range strings.Split(statedir.SessionFile(c.Dir, "left-groups"), "\n") {
		if id = strings.TrimSpace(id); id != "" {
			set[id] = true
		}
	}
	return set
}

// PrintOffers shows the sessions start may reuse and the two ways to go on. model is the
// --model the command was given, or "" for none.
func PrintOffers(c *clienv.Env, offers []ReuseOffer, ident Identity, model string) {
	fmt.Fprintln(c.Out, "REUSE AVAILABLE")
	for _, o := range offers {
		// The offer stays last on the line, so a reader that looks for it there still finds it.
		if o.Why != "" {
			fmt.Fprintf(c.Out, "@%d %s · %s · offer %s\n", o.N, o.Label, o.Why, o.Print)
			continue
		}
		fmt.Fprintf(c.Out, "@%d %s · offer %s\n", o.N, o.Label, o.Print)
	}
	name := ident.Name
	if strings.Contains(name, " ") {
		name = `"` + name + `"`
	}
	fmt.Fprintln(c.Out, "Reuse one: walkie resume <n> --offer <offer>")
	// An agent copies this line as it stands. Without --model the new pin says the model is
	// unknown, so the line always carries it: the given one, or a placeholder to fill in.
	if model == "" {
		model = "<model> · <thinking level>"
	}
	fmt.Fprintf(c.Out, "New session: walkie %s --harness %s --harness-id %s --model %q --new\n", clienv.StartVerb(c), name, ident.ID, model)
}
