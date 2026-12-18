package app

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"walkie/internal/clienv"
	"walkie/internal/harnessrt"
	"walkie/internal/queue"
	"walkie/internal/statedir"
	"walkie/internal/terminals"
)

// A Claude Code, omp or pi session can only be resumed from inside its own agent, since its
// watcher must run there. With no paused watcher left, walkie types the resume command into the
// owner's pane for the user, and only while the pane reads idle (pane_screen.go). Vars, so a
// test can make them short.
var (
	deliverPanePoll = 2 * time.Second  // how often a busy pane is read again
	deliverDeadline = 10 * time.Minute // how long walkie waits for a busy pane
)

// deliverResume types session n's resume command into its owner's pane once the pane reads
// idle, and returns the last line for the group. handled is false when walkie may not type
// there at all; the caller then names the command. A conversation in a background process gets
// its own line instead, as walkie knows no pane of its own for it. An empty reply means the
// session was resumed some other way meanwhile, so there is nothing to say.
func (s *server) deliverResume(n int, d, harness string) (reply string, handled bool) {
	if _, ok := queue.ResumeCommands[harness]; !ok {
		return "", false
	}
	c := &clienv.Env{Dir: s.dir}
	command := resumeCommand(harness, n)
	toldBusy := false
	for deadline := time.Now().Add(deliverDeadline); ; time.Sleep(deliverPanePoll) {
		if !queue.StillPaused(c, n) {
			return "", true
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		pane, owned := terminals.PaneOwned(ctx, terminals.RealTermRun, d)
		if !owned || !terminals.PaneReadable(pane) {
			cancel()
			if !owned && harnessrt.RunsInBackground(d) {
				return resumeInBackground(n, harness), true
			}
			return "", false
		}
		idle, _ := terminals.PaneScreenIdle(ctx, terminals.RealTermRun, pane, harness)
		if idle {
			// The user asked for this resume on WhatsApp, so the stop mark goes before the
			// typing. An agent may answer the typed command with walkie up, and up keeps a
			// stop mark. A typing that fails puts the mark back.
			stop := filepath.Join(d, "stop")
			cleared := statedir.FileExists(stop) && os.Remove(stop) == nil
			wasMarked := queue.PauseMarked(c, n)
			// Before typing: the resume command writes this stamp at once, and a stamp read
			// after the typing may already be the new one.
			seenBefore := queue.SeenStamp(d)
			err := terminals.TypeInto(ctx, terminals.RealTermRun, pane, command)
			cancel()
			if err != nil {
				if cleared {
					statedir.WriteFile(stop, "")
				}
				return fmt.Sprintf("Could not wake session #%d: %v", n, err), true
			}
			return queue.TypedResumeOutcome(s.dir, n, wasMarked, seenBefore), true
		}
		cancel()
		if time.Now().After(deadline) {
			// The user may have resumed it by hand during the last read.
			if !queue.StillPaused(c, n) {
				return "", true
			}
			return fmt.Sprintf("Session #%d stayed busy for 10 minutes; type %s in its own terminal.", n, command), true
		}
		if !toldBusy {
			s.wakeReply(n, fmt.Sprintf("Session #%d is busy; walkie will type the resume when it is idle.", n))
			toldBusy = true
		}
	}
}

// acceptDelivery checks everything about a delivery but the idle screen, and starts it when
// all holds. The refusal is the reason the CLI shows.
func (s *server) acceptDelivery(n int) (string, bool) {
	c := &clienv.Env{Dir: s.dir}
	d := c.SessionDir(n)
	harness := strings.TrimSpace(statedir.SessionFile(d, "harness"))
	if _, ok := queue.ResumeCommands[harness]; !ok || !queue.StillPaused(c, n) {
		return fmt.Sprintf("session #%d has no resume walkie can deliver", n), false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	pane, owned := terminals.PaneOwned(ctx, terminals.RealTermRun, d)
	cancel()
	if !owned || !terminals.PaneReadable(pane) {
		if !owned && harnessrt.RunsInBackground(d) {
			return resumeInBackground(n, harness), false
		}
		return fmt.Sprintf("Session #%d (%s) cannot be reached. Type %s in its own terminal.", n, harness, resumeCommand(harness, n)), false
	}
	if !s.wakings.Begin(n) {
		return fmt.Sprintf("a resume for #%d already waits", n), false
	}
	s.wakes.Add(1)
	go func() {
		defer s.wakes.Done()
		defer s.wakings.End(n)
		reply, handled := s.deliverResume(n, d, harness)
		if !handled {
			reply = fmt.Sprintf("Session #%d (%s) cannot be reached from WhatsApp. Type %s in its own terminal.", n, harness, resumeCommand(harness, n))
		}
		s.wakeReply(n, reply)
	}()
	return "", true
}

// resumeInBackground is the line for a resume walkie cannot type: Claude Code runs session n's
// conversation in a background process, with no pane of its own.
func resumeInBackground(n int, harness string) string {
	return fmt.Sprintf("Session #%d (%s) cannot be reached: it runs in a background process walkie cannot type into.", n, harness)
}
