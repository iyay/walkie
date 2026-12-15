package app

import (
	"context"
	"strings"
	"sync"
	"time"
	"unicode"

	"walkie/internal/brief"
	"walkie/internal/harnesskit"
	"walkie/internal/harnessrt"
	"walkie/internal/installer"
	"walkie/internal/statedir"
	"walkie/internal/terminals"
	"walkie/internal/wire"
)

// A /compact waits this long for a busy agent to go idle, checking the screen every
// harnesskit.CompactPoll.
var compactIdleWait = 10 * time.Minute

// compactWaits holds the session folders with a /compact waiting for an idle pane, so a second
// /compact does not type the command twice.
var compactWaits sync.Map

// startCompactWait marks a wait for session folder d. It is false when one already runs.
func startCompactWait(d string) bool {
	_, running := compactWaits.LoadOrStore(d, true)
	return !running
}

func endCompactWait(d string) { compactWaits.Delete(d) }

// compactWord is the instructions of a /compact message, and whether the message is one. The
// word must stand alone: "/compactly" is an order. A swipe-reply, a forward, a reaction or media
// is always an order for the agent.
func compactWord(m wire.InMsg) (string, bool) {
	if m.Forwarded || m.Quoted != "" || m.Kind == "reaction" || m.Target != "" || m.Image != nil || m.Voice != nil || m.Attachment != nil {
		return "", false
	}
	text := strings.TrimSpace(m.Text)
	const word = "/compact"
	if len(text) < len(word) || !strings.EqualFold(text[:len(word)], word) {
		return "", false
	}
	rest := text[len(word):]
	if rest != "" && !unicode.IsSpace([]rune(rest)[0]) {
		return "", false
	}
	return compactInstructions(rest), true
}

// compactInstructions puts the instructions on one line. They are typed into the pane, and an
// Enter in the middle would send the command before the rest is typed.
func compactInstructions(s string) string {
	return strings.Join(strings.FieldsFunc(s, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }), " ")
}

// runCompact types /compact into session n's pane once the agent is idle and tells the group
// what happened. It only types into a pane the agent owns and walkie can read, so the command
// never lands in a shell or in the middle of a running turn.
func (s *server) runCompact(n int, chat, instructions string) {
	d := statedir.SessionDir(s.dir, n)
	say := func(text string) { s.groupNote(chat, text) }
	harness := installer.CanonicalHarness(strings.TrimSpace(statedir.SessionFile(d, "harness")))
	if harness != "Claude Code" {
		say("/compact: not yet for " + brief.OrUnknown(harness))
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), compactIdleWait+time.Minute)
	defer cancel()
	pane, ok := terminals.PaneOwned(ctx, terminals.RealTermRun, d)
	if !ok {
		// walkie knows no pane of its own for a conversation Claude Code runs in a background
		// process. Say so, rather than send the user to a terminal that may not feed it.
		if harnessrt.RunsInBackground(d) {
			say("/compact: the conversation runs in a background process walkie cannot type into.")
			return
		}
		say("/compact: the agent does not seem to run in its pane; type /compact in its terminal.")
		return
	}
	if !terminals.PaneReadable(pane) {
		say("/compact: walkie cannot read a " + pane.Backend + " pane; type /compact in its terminal.")
		return
	}
	if !startCompactWait(d) {
		say("Already waiting; compact runs once the agent is idle")
		return
	}
	defer endCompactWait(d)
	if !waitIdlePane(ctx, pane, harness, func() { say("Waiting for the agent to be idle to compact") }) {
		say("/compact canceled: the agent is still busy")
		return
	}
	command := "/compact"
	if instructions != "" {
		command += " " + instructions
	}
	// The last compact before typing, so an old one in the transcript never reads as this one.
	before, _ := harnesskit.ReadContextUsage(s.dir, n)
	if err := terminals.TypeInto(ctx, terminals.RealTermRun, pane, command); err != nil {
		say("/compact: could not type it: " + brief.Line(err.Error()))
		return
	}
	say(harnesskit.CompactResult(s.dir, n, before.CompactAt))
}

// waitIdlePane is whether the pane shows an idle prompt within compactIdleWait. The first time
// it finds the agent busy it calls busy once, so the group knows the command waits.
func waitIdlePane(ctx context.Context, pane terminals.PaneRecord, harness string, busy func()) bool {
	deadline := time.Now().Add(compactIdleWait)
	told := false
	for {
		if idle, _ := terminals.PaneScreenIdle(ctx, terminals.RealTermRun, pane, harness); idle {
			return true
		}
		if !told {
			busy()
			told = true
		}
		if time.Now().After(deadline) {
			return false
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(harnesskit.CompactPoll):
		}
	}
}
