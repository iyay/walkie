package app

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"walkie/internal/brief"
	"walkie/internal/harnessrt"
	"walkie/internal/statedir"
	"walkie/internal/terminals"
)

// steerFallback tells the user a steer went in as a normal order: walkie could not cut the turn.
const steerFallback = "steer: could not interrupt, queued as a normal message."

// steerInBackground is why no Esc goes to a conversation Claude Code runs in a background
// process: walkie knows no pane of its own for it. The reply then says so in place of
// steerFallback.
const steerInBackground = "the conversation runs in a background process walkie cannot type into"

// steerCut tries to stop the running turn of session n, so the steer queued for it goes in
// now. It presses Esc only in a Claude Code pane walkie owns and can read, and only while that
// screen shows a turn at work. A choice on screen gets no Esc, since Esc would dismiss it. A
// screen with no work needs no cut. Every other case leaves the steer as a normal order and
// tells the user once. A ✋ on the steer message says the Esc went in. The daemon does not wait
// for the screen to go idle: the watcher often holds the steer already, so Claude Code starts
// a new turn for it right after the Esc and the screen never looks idle.
func (s *server) steerCut(n int, chat, id string) {
	d := filepath.Join(s.dir, "sessions", strconv.Itoa(n))
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	work, why := steerScreen(ctx, d)
	if !work && why == "" {
		return
	}
	if why != "" {
		fmt.Fprintf(os.Stderr, "walkie: steer for session #%d: %s\n", n, why)
		reply := steerFallback
		if why == steerInBackground {
			reply = "steer: " + why + "; queued as a normal message."
		}
		s.wakeReply(n, reply)
		return
	}
	pane, _ := terminals.SessionPane(d)
	if err := terminals.PressEscape(ctx, terminals.RealTermRun, pane); err != nil {
		fmt.Fprintf(os.Stderr, "walkie: steer for session #%d: %v\n", n, err)
		s.wakeReply(n, steerFallback)
		return
	}
	s.react(chat, id, "✋")
}

// steerScreen reads the pane of session d. work says a turn runs that Esc may cut. why says
// why no cut can be tried: a harness other than Claude Code, a pane walkie does not own or
// cannot read, a failed read, or a choice waiting for an answer. Both empty means no work.
func steerScreen(ctx context.Context, d string) (work bool, why string) {
	harness := strings.TrimSpace(statedir.SessionFile(d, "harness"))
	if harness != "Claude Code" {
		return false, "steer cannot cut a " + harness + " turn yet"
	}
	pane, owned := terminals.PaneOwned(ctx, terminals.RealTermRun, d)
	if !owned {
		if harnessrt.RunsInBackground(d) {
			return false, steerInBackground
		}
		return false, "walkie does not own the agent's pane"
	}
	if !terminals.PaneReadable(pane) {
		return false, "walkie cannot read a " + pane.Backend + " pane"
	}
	vt, err := terminals.PaneCapture(ctx, terminals.RealTermRun, pane)
	if err != nil {
		return false, "the screen could not be read: " + brief.Line(err.Error())
	}
	work, reason := terminals.ScreenWork(harness, vt)
	if reason == terminals.ChoiceWaiting {
		return false, reason
	}
	return work, ""
}
