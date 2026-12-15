package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"walkie/internal/brief"
	"walkie/internal/chatgroups"
	"walkie/internal/clienv"
	"walkie/internal/daemonapi"
	"walkie/internal/harnessrt"
	"walkie/internal/launcher"
	"walkie/internal/outbound"
	"walkie/internal/queue"
	"walkie/internal/statedir"
	"walkie/internal/terminals"
	"walkie/internal/watching"
	"walkie/internal/workspaces"
	"walkie/internal/wsops"
)

// A /new sent in a session group starts a new conversation for its agent, the way /new does in
// the terminal. walkie types /new into the agent's own pane, then waits for the harness to
// report the new conversation (new_session_hook.go). The group stays the same.

var codexResetWatcherReady = func(c *cli, ctx context.Context, n int) error { return watching.ReadyCodexWatcher(&c.Env, ctx, n) }

// catchNew answers one /new for session n. It runs with s.mu let go, since it types into a
// terminal and talks to WhatsApp. Every outcome replies once, but for a launch that left a
// terminal walkie cannot prove: that one gets a second line that names the terminal.
func (s *server) catchNew(n int) {
	d := filepath.Join(s.dir, "sessions", strconv.Itoa(n))
	if !s.newWaits.Begin(n) {
		s.wakeReply(n, "/new: already waiting for the new session.")
		return
	}
	// Each early answer below gives the wait back, so a later /new can try again.
	done := func(text string) {
		s.newWaits.End(n)
		s.wakeReply(n, text)
	}
	if queue.SessionBusy(s.dir, &s.orders, s.q, n) {
		done("/new: the agent is still working. Send /new again when it is done.")
		return
	}
	harness := strings.TrimSpace(statedir.SessionFile(d, "harness"))
	if harness == "Codex" {
		s.background(func() {
			defer s.newWaits.End(n)
			c := &cli{Env: clienv.Env{Dir: s.dir, Out: io.Discard, Err: os.Stderr}}
			if err := harnessrt.ResetCodex(&c.Env, context.Background(), n, false, terminals.RealTermRun, func(ctx context.Context, n int) error { return codexResetWatcherReady(c, ctx, n) }); err != nil {
				text := "/new: " + brief.Line(err.Error())
				// Messages wait while the reset is suspended. Tell the owner the one command that frees them.
				// It goes first, so the cut of a long reply never takes it.
				if harnessrt.CodexResetPending(d) {
					text = fmt.Sprintf("/new: Run walkie resume %d in the Codex pane. %s", n, brief.Line(err.Error()))
				}
				s.wakeReply(n, text)
				return
			}
			s.q.WakeCodex(n)
			s.wakeReply(n, "Fresh session, empty context."+s.newClearAndPin(n, d))
			// The fresh conversation takes the group name, like a start. It can wait for an idle
			// pane, so it runs on its own and never holds up the next /new.
			s.wakes.Add(1)
			s.background(func() { defer s.wakes.Done(); s.nameNow(n, d, true) })
		})
		return
	}
	wired, ok := launcher.NewSessionHarnesses[harness]
	if !ok {
		done(fmt.Sprintf("/new: not supported for %s yet.", harness))
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	from := strings.TrimSpace(statedir.SessionFile(d, "harness-id"))
	pane, ok := terminals.PaneOwned(ctx, terminals.RealTermRun, d)
	wsID := strings.TrimSpace(statedir.SessionFile(d, workspaces.File))
	// walkie cannot type into a Ghostty tab. In By project even a tab it can prove gets a new
	// agent in a new tab instead.
	if !ok || (pane.Backend == "ghostty" && wsID != "") {
		// Claude Code may run the conversation in a background process, with no pane of its own.
		// It is still alive, so a new agent would be a second one for the same group.
		if !ok && harnessrt.RunsInBackground(d) {
			done("/new: cannot do it here; the conversation runs in a background process walkie cannot type into.")
			return
		}
		// Only a By project session has a workspace to start a new agent in.
		if wsID == "" {
			done("/new: cannot do it here; walkie does not know the agent's terminal.")
			return
		}
		// The old conversation ends here, so answered work waiting for its turn end gets its ✅.
		s.closeHeld(n, "✅")
		agent, socket, err := wsops.LaunchFallback(ctx, s.dir, n, d, wsID, harness)
		if err != nil {
			s.newFailed(n, done, err)
			return
		}
		note := ""
		// Rex, Herdr and the Herdr app open the new agent in a tab of their own. Only a tmux
		// agent needs a tab that attaches to it.
		if pane.Backend == "tmux" {
			// A missing Rex record only means no Rex tab: the user then gets the command.
			rex, _ := terminals.LoadRexServer(s.dir)
			if cmd, err := openAttach(ctx, terminals.RealTermRun, pane.TermProgram, rex, socket, agent); err != nil {
				fmt.Fprintln(os.Stderr, "walkie: /new attach tab:", err)
				note = " To see the new agent, run " + cmd
			}
		}
		s.background(func() { s.waitNewConversation(n, d, from, note) })
		return
	}
	// The check guards typing only: the fallback agent above binds through its own walkie start.
	if ok, why := wired(); !ok {
		done(why)
		return
	}
	// Typed text and Enter land in whatever the agent shows, so only an idle prompt gets /new:
	// a draft would be sent with it, and a dialog would take the Enter as a choice.
	if !terminals.PaneReadable(pane) {
		done("/new: walkie cannot read a " + pane.Backend + " pane yet; type /new in its own terminal.")
		return
	}
	if idle, _ := terminals.PaneScreenIdle(ctx, terminals.RealTermRun, pane, harness); !idle {
		done("/new: the agent looks busy; send /new again when it is idle.")
		return
	}
	// The idle prompt means the turn ended, and /new ends the conversation, so answered work
	// waiting for its turn end gets its ✅.
	s.closeHeld(n, "✅")
	if err := terminals.TypeInto(ctx, terminals.RealTermRun, pane, queue.NewWord); err != nil {
		done("/new: could not type it: " + brief.Line(err.Error()))
		return
	}
	s.background(func() { s.waitNewConversation(n, d, from, "") })
}

// waitNewConversation waits for the session to move off its old id. It never types again. The
// note goes at the end of the reply, so it is still there after the clear.
func (s *server) waitNewConversation(n int, d, from, note string) {
	defer s.newWaits.End(n)
	deadline := time.Now().Add(clienv.NewSessionWait)
	for time.Now().Before(deadline) {
		if strings.TrimSpace(statedir.SessionFile(d, "harness-id")) != from {
			s.wakeReply(n, "Fresh session, empty context."+s.newClearAndPin(n, d)+note)
			// The fresh conversation takes the group name, like a start. It can wait for an idle
			// pane, so it runs on its own and never holds up the next /new.
			s.wakes.Add(1)
			s.background(func() { defer s.wakes.Done(); s.nameNow(n, d, true) })
			return
		}
		time.Sleep(clienv.NewSessionPoll)
	}
	s.wakeReply(n, fmt.Sprintf("/new: not confirmed; no new session within %s.", clienv.NewSessionWait.Round(time.Second))+note)
}

// clearAndPin empties the group after a WhatsApp /new and pins its intro again, so the new
// conversation starts on a clean chat. Each failure only goes to the log: the group then stays
// as it is, and the user still gets the reply.
// It says false when the chat could not be cleared or there is no intro to pin.
func (s *server) clearAndPin(n int, d string) bool {
	group := strings.TrimSpace(statedir.SessionFile(d, "group"))
	// A dispatcher's group is the workspace's shared Announcement. Only a /new clears it, through
	// newClearAndPin, so an attach or any other caller leaves it alone.
	if group == "" || statedir.IsDispatcherRole(d) {
		return false
	}
	// The outbox holds this group's sends until the backlog is set aside, so nothing lands
	// in the chat between the clear and the set-aside.
	s.mu.Lock()
	s.markClearing(group)
	s.mu.Unlock()
	drop := func() {
		s.mu.Lock()
		delete(s.clearing, group)
		s.mu.Unlock()
		s.wakeOutbox()
	}
	// Pin the same words the group had before, so every new session looks the same.
	saved := statedir.SessionFile(d, "pin-text")
	ctx, cancel := context.WithTimeout(withRecoveryBudget(context.Background()), daemonapi.RequestTimeout)
	defer cancel()
	if err := s.withApp(ctx, func() error { return s.wa.ClearChat(ctx, group) }); err != nil {
		fmt.Fprintln(os.Stderr, "walkie: /new clear:", err)
		drop()
		return false
	}
	var body string
	if strings.TrimSpace(saved) != "" {
		body = queue.WithLine(saved, branchPrefix, branchFor(strings.TrimSpace(statedir.SessionFile(d, "start-dir"))))
		// The hook keeps the model file current. An empty or unknown model says nothing new, so
		// the saved line stays.
		if model := strings.TrimSpace(statedir.SessionFile(d, "model")); model != "" && model != "unknown" {
			body = queue.WithLine(body, queue.ModelPrefix, model)
		}
		// A pin saved before pins dropped the effort and named help still carries both, so both
		// are fixed here.
		body = queue.WithModelOnly(body)
		body = strings.Replace(body, launcher.OldPinLastLine, launcher.PinLastLine, 1)
	} else {
		body = introFor(n, d)
	}
	if body == "" {
		fmt.Fprintf(os.Stderr, "walkie: /new pin: session #%d has no repository name\n", n)
		drop()
		return false
	}
	// The pin is a send, so it goes under s.mu and counts against the rate limit like any other.
	s.mu.Lock()
	defer s.mu.Unlock()
	// The chat is clear now, so what still waits for it belongs to the old chat. It is kept in
	// failed/ and never sent, and the new pin goes first.
	outbound.SetAsideGroup(s.dir, &s.orders, s.out, n, group, "the chat was cleared by /new")
	// The set-aside is done, so the hold ends here, while the pin still queues under the
	// same lock: a drop after the unlock could let a woken pick take the pin first.
	delete(s.clearing, group)
	now := time.Now()
	if s.othersWait(now, group) || !s.limit.Free(now, group) {
		if r := s.queuePin(group, strconv.Itoa(n), body, now); !r.OK {
			fmt.Fprintln(os.Stderr, "walkie: /new pin:", r.Error)
		}
		return true
	}
	s.takeSlot(now, group)
	if r := chatgroups.PinStatus(ctx, s.wa, d, group, body); !r.OK {
		fmt.Fprintln(os.Stderr, "walkie: /new pin:", r.Error)
	}
	return true
}

// markClearing holds a group's queued sends for a clear. clearAndPin calls it before the
// clear, and tests call it to act out a clear that runs while the outbox works. It runs
// under s.mu.
func (s *server) markClearing(group string) {
	if s.clearing == nil {
		s.clearing = map[string]bool{}
	}
	s.clearing[group] = true
}

// introFor is the intro walkie start pins for session n, built from what start saved. A worker
// gets the worker intro, picked by its workspace file the way start picks it. A session started
// before start-dir and model were saved shows unknown for them. No project gives no intro.
func introFor(n int, d string) string {
	project := strings.TrimSpace(statedir.SessionFile(d, "project"))
	if project == "" {
		return ""
	}
	orUnknown := func(v string) string {
		if v = strings.TrimSpace(v); v == "" {
			return "unknown"
		}
		return v
	}
	harness := orUnknown(statedir.SessionFile(d, "harness"))
	model := orUnknown(statedir.SessionFile(d, "model"))
	dir := strings.TrimSpace(statedir.SessionFile(d, "start-dir"))
	home, _ := os.UserHomeDir()
	branch := branchFor(dir)
	if strings.TrimSpace(statedir.SessionFile(d, workspaces.File)) != "" {
		return launcher.WorkerPinText(n, strings.TrimSpace(statedir.SessionFile(d, "name")), project, launcher.RunsIn(d), launcher.PinDir(dir, home), branch, model)
	}
	return launcher.PinText(n, strings.TrimSpace(statedir.SessionFile(d, "name")), harness, project, launcher.RunsIn(d), launcher.PinDir(dir, home), branch, model)
}

// branchFor is the branch checked out in dir now. git -C "" reads the daemon's own folder, so
// with no folder there is no branch to read and the answer is unknown.
func branchFor(dir string) string {
	if dir == "" {
		return "unknown"
	}
	return workspaces.BranchIn(dir)
}

// branchPrefix starts the pin line of the branch, which /new sets again on a saved pin text.
const branchPrefix = "- *Branch:* "

// newClearAndPin clears the chat after a WhatsApp /new and pins the intro again. A session group
// goes through clearAndPin. A dispatcher's chat is the workspace's shared Announcement, where
// other sessions' prompts and notices land too, so it is cleared only when nothing of theirs
// waits there. It says why the Announcement was left as it is, or "" when the reply needs
// no note.
func (s *server) newClearAndPin(n int, d string) string {
	if !statedir.IsDispatcherRole(d) {
		s.clearAndPin(n, d)
		return ""
	}
	return s.clearAnnouncement(n, d)
}

// clearAnnouncement clears the Announcement dispatcher n reads and pins its line again, when no
// permission prompt waits there and no send is queued for it. Nothing queued is set aside, so
// nothing another session sent is lost. Each failure only goes to the log, as for a session group.
func (s *server) clearAnnouncement(n int, d string) string {
	wsID := strings.TrimSpace(statedir.SessionFile(d, workspaces.File))
	w, err := workspaces.LoadIn(s.dir, wsID)
	// A dispatcher whose own group is another chat never clears the shared Announcement.
	if err != nil || w.Announcement == "" || w.DispatcherSession != n || strings.TrimSpace(statedir.SessionFile(d, "group")) != w.Announcement {
		fmt.Fprintf(os.Stderr, "walkie: /new clear: session #%d reads no Announcement it is bound to\n", n)
		return ""
	}
	ann := w.Announcement
	// The checks and the hold go under one lock, so no send can slip in between them.
	s.mu.Lock()
	why := ""
	switch {
	case s.perms.WaitsIn(ann):
		why = "a permission prompt waits there"
	case s.out.Count(ann) > 0:
		why = "sends are queued for it"
	default:
		if s.holdSends == nil {
			s.holdSends = map[string]bool{}
		}
		s.holdSends[ann] = true
		s.markClearing(ann)
	}
	s.mu.Unlock()
	if why != "" {
		return " The Announcement was not cleared: " + why + "."
	}
	ctx, cancel := context.WithTimeout(withRecoveryBudget(context.Background()), daemonapi.RequestTimeout)
	defer cancel()
	clearErr := s.withApp(ctx, func() error { return s.wa.ClearChat(ctx, ann) })
	s.mu.Lock()
	delete(s.holdSends, ann)
	delete(s.clearing, ann)
	if clearErr != nil {
		s.mu.Unlock()
		fmt.Fprintln(os.Stderr, "walkie: /new clear:", clearErr)
		s.wakeOutbox()
		return ""
	}
	// Whatever came during the clear waits in the outbox, and the pin goes behind it.
	status, warning := s.sendOrQueueAnnouncementPin(ctx, wsID, ann, n)
	s.mu.Unlock()
	if warning != "" || status == "failed" {
		fmt.Fprintln(os.Stderr, "walkie: /new Announcement pin:", status, warning)
	}
	s.wakeOutbox()
	return ""
}

// newFailed answers a /new whose fallback launch failed. A launch that left a terminal walkie
// cannot prove gets a second line that names it. A reply is cut to fit one chat line, so the id
// has a short line of its own and the cause can be as long as it likes.
func (s *server) newFailed(n int, done func(string), err error) {
	var unproved *wsops.UnprovedLaunch
	if !errors.As(err, &unproved) {
		done("/new: could not start a new agent: " + brief.Line(err.Error()))
		return
	}
	done("/new: could not start a new agent: " + brief.Line(unproved.Err.Error()))
	s.wakeReply(n, "/new: the old agent stays. Close "+unproved.Terminal+" if a new agent runs there.")
}
