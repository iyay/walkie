package lifecycle

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"walkie/internal/clienv"
	"walkie/internal/harnessrt"
	"walkie/internal/peers"
	"walkie/internal/statedir"
	"walkie/internal/wsops"
)

// StartTakenBack ends a start that took session n back. The take leaves the session paused, so
// the pause goes here; else the watcher the agent runs next would stop at once.
func StartTakenBack(c *clienv.Env, n int, moved string) int {
	d := c.SessionDir(n)
	if err := os.Remove(filepath.Join(d, "stop")); err != nil && !os.IsNotExist(err) {
		fmt.Fprintf(c.Err, "session #%d is bound to this %s now, but it stays paused: %v; run walkie resume %d\n", n, harnessrt.OwnerNoun(strings.TrimSpace(statedir.SessionFile(d, "harness"))), err, n)
		return 1
	}
	clienv.TouchSeen(d)
	NotePath(c, d)
	fmt.Fprintln(c.Out, n)
	fmt.Fprint(c.Out, moved)
	peers.PrintStartBoard(c, n)
	return 0
}

// takeoverModel is the model text a takeover saves. The agent's own report comes first, since
// it is what runs. Without one, what the user asked for stands in: the claim's model and effort.
func takeoverModel(flag string, claim wsops.TakeoverClaim, ident harnessrt.Identity) string {
	if flag != "" {
		return flag
	}
	var asked []string
	for _, part := range []string{claim.Model, claim.Effort} {
		if part != "" {
			asked = append(asked, part)
		}
	}
	return ResolveModel(strings.Join(asked, " · "), ident)
}

// StartTakeover is walkie start --takeover: the daemon launched this agent for session n and
// saved a claim for it. A good claim moves the session here, after a live old owner was stopped.
// Every refusal comes before the move, so the session is bound here or still as it was.
// model is the agent's own --model text, and may be empty.
func StartTakeover(c *clienv.Env, ident harnessrt.Identity, token, model string) int {
	fail := func(n int, format string, args ...any) int {
		fmt.Fprintf(c.Err, "session #%d: %s; nothing changed\n", n, fmt.Sprintf(format, args...))
		return 1
	}
	if ident.Name == "" || ident.ID == "" {
		fmt.Fprintln(c.Err, "walkie start --takeover: this agent's harness and session id are unknown; nothing changed")
		return 1
	}
	claim, err := wsops.UseTakeoverClaim(c.Dir, token, time.Now())
	if err != nil {
		fmt.Fprintf(c.Err, "walkie start --takeover: %v; nothing changed\n", err)
		return 1
	}
	n := claim.Session
	d := c.SessionDir(n)
	// The move rewrites these, so the old conversation's files are read for before it.
	was, oldID, oldHome := strings.TrimSpace(statedir.SessionFile(d, "harness")), strings.TrimSpace(statedir.SessionFile(d, "harness-id")), strings.TrimSpace(statedir.SessionFile(d, "codex-home"))
	// The target is checked first: a refusal after the stop would leave a dead old agent and an
	// unbound session.
	to, moves, why := harnessrt.TakeoverTargetFor(c, n, ident, true)
	if why != "" {
		return fail(n, "%s", why)
	}
	if !moves {
		return fail(n, "there is nothing to take: this agent owns it already, or its owner still holds a paused watcher")
	}
	switch harnessrt.TakeoverOwnerLive(c, n) {
	case harnessrt.OwnerUnknown:
		return fail(n, "cannot tell whether the old agent lives")
	case harnessrt.OwnerAlive:
		resp, why := AskTakeoverStop(c, n, token)
		if why == "" && !resp.OK {
			why = "the daemon did not stop it"
		}
		if why != "" {
			return fail(n, "the old agent was not stopped: %s", why)
		}
	}
	// The move prints its own line. It is held back, so the number is the first line: walkie up
	// reads only that line to learn which session this is.
	var moved bytes.Buffer
	out := c.Out
	c.Out = &moved
	release, code := harnessrt.TakeOverSession(c, n, to, "")
	c.Out = out
	if code != 0 {
		c.Out.Write(moved.Bytes())
		return code
	}
	defer release()
	// The old agent's model would be a wrong claim for the new one.
	if err := statedir.WriteFile(filepath.Join(d, "model"), takeoverModel(model, claim, ident)+"\n"); err != nil {
		fmt.Fprintf(c.Err, "session #%d: model not saved: %v\n", n, err)
	}
	// Another harness was told by the move itself; the same harness is told here.
	if was == ident.Name {
		harnessrt.TellHarnessMove(c, n, was, ident.Name)
	}
	// The move leaves the session paused, so the new agent's watcher can start.
	if err := os.Remove(filepath.Join(d, "stop")); err != nil && !os.IsNotExist(err) {
		c.Out.Write(moved.Bytes())
		fmt.Fprintf(c.Err, "session #%d is bound to this %s now, but it stays paused: %v; run walkie resume %d\n", n, harnessrt.OwnerNoun(ident.Name), err, n)
		return 1
	}
	clienv.TouchSeen(d)
	NotePath(c, d)
	// The move stands either way; a daemon that missed this only says later it did not finish.
	if resp, why := TellTakeoverDone(c, n, token, claim.Effort); !resp.OK {
		fmt.Fprintf(c.Err, "warning: the daemon did not hear the takeover of #%d finished: %s\n", n, why)
	}
	fmt.Fprintln(c.Out, n)
	c.Out.Write(moved.Bytes())
	for _, line := range wsops.TakeoverContext(d, was, oldID, oldHome) {
		fmt.Fprintln(c.Out, line)
	}
	return 0
}
