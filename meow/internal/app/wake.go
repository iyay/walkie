package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"walkie/internal/brief"
	"walkie/internal/clienv"
	"walkie/internal/delivery"
	"walkie/internal/harnessrt"
	"walkie/internal/lifecycle"
	"walkie/internal/platform"
	"walkie/internal/queue"
	"walkie/internal/statedir"
	"walkie/internal/watching"
	"walkie/internal/whatsapp"
	"walkie/internal/wire"
)

// wakeWord is the whole message that wakes a paused session from its group.
const wakeWord = "resume"

// isWake says whether item r, routed from m, asks to wake its session. Only a plain message
// that is the wake word alone counts, and only while the session is paused or idle or a wake
// for it is running: a watched session gets the word as an ordinary order, as before.
func (s *server) isWake(m wire.InMsg, r delivery.Routed) bool {
	if r.Kind != "ORDER" || m.Image != nil || m.Voice != nil || m.Attachment != nil {
		return false
	}
	if whatsapp.WordText(r.Text) != wakeWord {
		return false
	}
	// A wake already running has taken the pause away, so a second resume would look like an
	// order. It still counts as a wake, and startWake drops it. The lock inside wakings is never
	// held while waiting for s.mu, so reading it here, under s.mu, cannot deadlock.
	if s.wakings.Running(r.N) {
		return true
	}
	d := filepath.Join(s.dir, "sessions", strconv.Itoa(r.N))
	for _, mark := range []string{"stop", "idle"} {
		if _, err := os.Stat(filepath.Join(d, mark)); err == nil {
			return true
		}
	}
	return false
}

// wakePrograms are the harnesses a detached watcher can wake, with the program it runs.
var wakePrograms = map[string]string{"Codex": "codex", "OpenCode": "opencode"}

// resumeCommand is what the user types in session n's own agent to take it back. A harness
// with no command of its own runs the plain walkie command.
func resumeCommand(harness string, n int) string {
	if format, ok := queue.ResumeCommands[harness]; ok {
		return fmt.Sprintf(format, n)
	}
	return fmt.Sprintf("walkie resume %d", n)
}

// startWake brings session n back after a resume message in its group, then says in the group
// how it went. It runs on its own, and one wake per session at a time: a second resume while
// one runs is dropped.
func (s *server) startWake(n int) {
	if !s.wakings.Begin(n) {
		return
	}
	s.wakes.Add(1)
	go func() {
		defer s.wakes.Done()
		defer s.wakings.End(n)
		s.wakeReply(n, s.runWake(n))
	}()
}

// runWake tries to wake session n and returns the text for its group.
func (s *server) runWake(n int) string {
	c := &cli{Env: clienv.Env{Dir: s.dir}}
	d := c.SessionDir(n)
	harness := strings.TrimSpace(statedir.SessionFile(d, "harness"))
	program, ok := wakePrograms[harness]
	// A Claude Code, omp or pi watcher that waits paused comes back by itself once resume
	// clears the marks, so it wakes too, and no harness program has to be found.
	waiter := watching.PausedHarness(harness) && clienv.PauseHeld(&c.Env, n)
	switch {
	case harness == "" || harness == "Agent":
		return fmt.Sprintf("Session #%d has no harness walkie can wake. Type %s in its own terminal.", n, resumeCommand(harness, n))
	case !ok && !waiter:
		if reply, handled := s.deliverResume(n, d, harness); handled {
			return reply
		}
		// The command only counts from inside that agent, so the reply says where to type it.
		return fmt.Sprintf("Session #%d (%s) cannot be reached from WhatsApp. Type %s in its own terminal.", n, harness, resumeCommand(harness, n))
	}
	couldNot := func(why string) string { return fmt.Sprintf("Could not wake session #%d: %s", n, why) }
	if harness == "Codex" {
		// The home comes from the session, never from this daemon's shell, which may belong
		// to another account.
		b, ok := harnessrt.CodexBindingFor(&c.Env, n)
		if !ok {
			return couldNot("no Codex home on record")
		}
		alive, err := harnessrt.ThreadWriterAlive(b.Home, b.Thread)
		if err != nil {
			return couldNot(err.Error())
		}
		// codex queue to a stopped thread still succeeds, and nobody would read the reply.
		if !alive {
			return fmt.Sprintf("The Codex thread of session #%d has stopped.", n)
		}
	}
	path := os.Getenv("PATH")
	if b, err := os.ReadFile(filepath.Join(d, "path")); err == nil {
		path = strings.TrimSpace(string(b))
	}
	if !waiter && !platform.OnPath(program, path) {
		return couldNot(program + " not found on the session's PATH")
	}
	exe, err := statedir.ExePath()
	if err != nil {
		return couldNot("cannot find my own program: " + err.Error())
	}
	began := time.Now()
	// A stamp left by an earlier come-back must not count for this one.
	if waiter {
		os.Remove(clienv.WaiterBackPath(&c.Env, n))
	}
	out, err := lifecycle.RunResume(s.wakeCmd, s.dir, n, exe, harness, strings.TrimSpace(statedir.SessionFile(d, "harness-id")), path)
	// The waiter looks at its marks on its own clock, so it comes back only a moment after
	// resume ended. Until it does, the session is not watched.
	if err == nil && waiter {
		switch queue.WaiterBack(&c.Env, n, began.Add(lifecycle.WakeTimeout)) {
		case queue.WaiterGone:
			// It ended instead of coming back. The pause goes back unless another watcher
			// took the session meanwhile.
			if clienv.WatchLockFrees(&c.Env, n) && !clienv.Paused(&c.Env, n) && !statedir.FileExists(filepath.Join(d, "idle")) {
				statedir.WriteFile(filepath.Join(d, "stop"), "")
			}
			return couldNot("its paused watcher has ended")
		case queue.WaiterLate:
			err = context.DeadlineExceeded
		}
	}
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		// The kill may have landed inside resume, after it took the pause away but before
		// its own undo, and a watcher it already started lives on. So look again.
		if !clienv.WatchLockFrees(&c.Env, n) {
			break
		}
		if !clienv.Paused(&c.Env, n) && !statedir.FileExists(filepath.Join(d, "idle")) {
			statedir.WriteFile(filepath.Join(d, "stop"), "")
		}
		return couldNot("timed out")
	case err != nil:
		return couldNot(firstTextLine(out, err.Error()))
	}
	return fmt.Sprintf("Session #%d is watched again.", n)
}

// wakeReply sends text to session n's group the same way `walkie send` does, so its echo is
// known as walkie's own and never reaches the session as an order. It sends no push.
func (s *server) wakeReply(n int, text string) { s.replyIn(n, "", text) }

// replyIn is wakeReply to one chat: chat, or session n's group when chat is empty.
func (s *server) replyIn(n int, chat, text string) {
	// A wake that ended on its own, like a resume the user typed meanwhile, has nothing to say.
	if text == "" {
		return
	}
	group := chat
	if group == "" {
		d := filepath.Join(s.dir, "sessions", strconv.Itoa(n))
		group = strings.TrimSpace(statedir.SessionFile(d, "group"))
	}
	line := brief.HeadTail("*walkie:* "+text, wire.MaxLine)
	if r := s.handle(wire.Request{Cmd: "send", To: group, Text: line}); !r.OK {
		fmt.Fprintf(os.Stderr, "walkie: wake reply for session #%d: %s\n", n, r.Error)
	}
}

// firstTextLine is the first line of out with text on it, or fallback when there is none.
func firstTextLine(out, fallback string) string {
	for _, l := range strings.Split(out, "\n") {
		if l = strings.TrimSpace(l); l != "" {
			return l
		}
	}
	return fallback
}
