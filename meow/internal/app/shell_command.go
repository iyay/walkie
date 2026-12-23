package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"walkie/internal/brief"
	"walkie/internal/clienv"
	"walkie/internal/delivery"
	"walkie/internal/launcher"
	"walkie/internal/orderbook"
	"walkie/internal/outbound"
	"walkie/internal/statedir"
	"walkie/internal/upkeep"
	"walkie/internal/wire"
)

// shellLate is how old a message may be, in seconds. A Mac that slept gets its messages hours
// later, and by then the user may no longer want the command.
const shellLate = 120

// shellGrace is how long a command gets to clean up after SIGTERM.
const shellGrace = 5 * time.Second

// shellPushAfter is how long a command runs before its result is pushed. For a quicker one the
// user still has the chat open.
const shellPushAfter = 30 * time.Second

// shellSeenFile is in the session folder and holds the ids of the last commands, one per line.
// shellSeenMax is how many: WhatsApp delivers a message again soon after the first time.
const (
	shellSeenFile = "shell-seen"
	shellSeenMax  = 50
)

// shellCommands holds what the daemon keeps for !.
type shellCommands struct {
	run func(context.Context, launcher.ShellCommand) (launcher.ShellResult, error)
	now func() time.Time

	mu      sync.Mutex
	running map[int]*shellRun // by session
}

// shellRun is one command that runs.
type shellRun struct {
	text string // what bash gets
	ran  string // the same when the phone had changed it, else empty
	sent int64  // when the user sent it
	end  context.CancelCauseFunc
}

// begin makes r the running command of session n. When one runs already, it gives that one.
func (c *shellCommands) begin(n int, r *shellRun) (busy *shellRun) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if busy = c.running[n]; busy != nil {
		return busy
	}
	if c.running == nil {
		c.running = map[int]*shellRun{}
	}
	c.running[n] = r
	return nil
}

func (c *shellCommands) finish(n int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.running, n)
}

// stop ends the command of session n and says whether there was one. sent is when the user asked:
// a command they sent after that is not the one they meant.
func (c *shellCommands) stop(n int, sent int64) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	r := c.running[n]
	if r == nil || r.sent > sent {
		return false
	}
	r.end(errShellStopped)
	return true
}

// claim notes on disk that the command of message id is taken, and says no when it was before. It
// comes ahead of the run, so a daemon that dies in between leaves the command out and never runs
// it twice. d is the session folder.
func (c *shellCommands) claim(d, id string) (bool, error) {
	if err := delivery.CheckSourceID(id); err != nil {
		return false, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	file := filepath.Join(d, shellSeenFile)
	data, err := os.ReadFile(file)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	seen := strings.Split(strings.TrimSpace(string(data)), "\n")
	if slices.Contains(seen, id) {
		return false, nil
	}
	seen = append(seen, id)
	return true, statedir.WriteFile(file, strings.Join(seen[max(0, len(seen)-shellSeenMax):], "\n")+"\n")
}

// shellRefusal is why the command of m may not run, or nothing. dir is the state folder.
func shellRefusal(dir string, m wire.InMsg, command string, now time.Time) string {
	late := now.Unix() - m.Time
	switch {
	case !upkeep.ShellOn(dir):
		return "off on this Mac. Turn it on in a terminal: walkie shell on"
	case m.Written != 0:
		return "a scheduled message cannot run a command."
	case late > shellLate:
		return fmt.Sprintf("this came %d minutes late, so it did not run. Send it again.", late/60)
	case stopsTheDaemon(command):
		return "run this in a terminal. It can stop the daemon that runs your command."
	}
	return ""
}

// catchShell runs the command of a ! message for session n, or says why it does not. The command
// runs in the background: the agent and the next messages do not wait for it.
func (s *server) catchShell(n int, m wire.InMsg, command string) {
	refuse := func(why string) {
		if err := s.queueOwn(shellRequest(m.Chat, "!: "+why), time.Now()); err != nil {
			fmt.Fprintln(os.Stderr, "walkie: shell command:", err)
		}
	}
	if isShellStop(command) {
		if !s.shell.stop(n, m.Time) {
			refuse("nothing is running.")
		}
		return
	}
	first, err := s.shell.claim(statedir.SessionDir(s.dir, n), m.ID)
	if err != nil {
		fmt.Fprintln(os.Stderr, "walkie: shell command:", err)
		refuse("walkie cannot save that this command was taken, so it did not run.")
		return
	}
	if !first {
		return
	}
	r := &shellRun{text: asTyped(command), sent: m.Time}
	if r.text != command {
		r.ran = r.text
	}
	if why := shellRefusal(s.dir, m, r.text, s.shell.now()); why != "" {
		refuse(why)
		return
	}
	ctx, end := context.WithCancelCause(context.Background())
	r.end = end
	if busy := s.shell.begin(n, r); busy != nil {
		end(nil)
		refuse(fmt.Sprintf(`still running "%s". Send !stop to end it.`, brief.FirstLine(busy.text)))
		return
	}
	// Counted, so a daemon that stops waits until the command is ended.
	s.posts.Add(1)
	s.background(func() {
		defer s.posts.Done()
		defer s.shell.finish(n)
		defer end(nil)
		s.runShell(ctx, n, m, r)
	})
}

// runShell runs the command and sends what comes of it as a reply to the message. The message
// never keeps its 💭: it becomes a ✅, or goes away when the command could not run.
func (s *server) runShell(ctx context.Context, n int, m wire.InMsg, r *shellRun) {
	s.react(m.Chat, m.ID, orderbook.ThinkingEmoji)
	ctx, cancel := context.WithTimeout(ctx, shellLimit)
	defer cancel()
	read := func(name string) string {
		return strings.TrimSpace(statedir.SessionFile(statedir.SessionDir(s.dir, n), name))
	}
	got, err := s.shell.run(ctx, launcher.ShellCommand{
		Text: r.text, Dir: read("start-dir"), Path: read("path"),
		Grace: func(error) time.Duration { return shellGrace },
	})
	req := shellRequest(m.Chat, shellReply(got, r.ran))
	mark := orderbook.CloseEmojis["done"]
	if err != nil {
		req.Text, mark = "!: could not run it: "+err.Error(), orderbook.NoEmoji
	} else if got.Took > shellPushAfter {
		req.Push = s.shellPush(n, got)
	}
	req.Parts[sideQuestionIDPart] = m.ID
	req.Parts[sideQuestionTextPart] = orderbook.QuoteText(m.Text)
	req.Parts[sideQuestionMarkPart] = mark
	if err := s.queueOwn(req, time.Now()); err != nil {
		fmt.Fprintln(os.Stderr, "walkie: shell command:", err)
		s.queueReaction(orderbook.ReactJob{Chat: m.Chat, Target: m.ID, Emoji: orderbook.NoEmoji, Move: true})
		// It never got into the outbox. The user hears of it like of one that failed there, without
		// the error, which can hold a path.
		outbound.SetAside(s.dir, &s.orders, s.out, delivery.OutboxItem{Req: req}, delivery.ReadSessions(s.dir, time.Now()), "the outbox did not take it")()
	}
}

// shellRequest is a text about a command. It is private, since it can hold the command and what
// the command wrote.
func shellRequest(chat, text string) wire.Request {
	return wire.Request{Cmd: "send", To: chat, Text: text, Parts: map[string]string{delivery.PrivatePart: "1"}}
}

// shellPush is the push that follows the result. Others can read a push, so it says how the
// command ended and nothing of what it was or wrote. It is nil when the user gets no pushes.
func (s *server) shellPush(n int, r launcher.ShellResult) *wire.PushRequest {
	c := &clienv.Env{Dir: s.dir, Err: os.Stderr}
	return outbound.BuildPush(c, outbound.SendOptions{N: n, Notify: true, Note: "! " + shellEnd(r)}, statedir.SessionDir(s.dir, n))
}
