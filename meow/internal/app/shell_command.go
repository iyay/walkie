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
	// shellLook and shellStopGrace, or less in a test.
	look, stopGrace time.Duration

	mu      sync.Mutex
	running map[int]*shellRun // by session
}

// shellRun is one command that runs.
type shellRun struct {
	dir    string // the session folder
	text   string // what bash gets
	ran    string // the same when the phone had changed it, else empty
	sent   int64  // when the user sent it
	end    context.CancelCauseFunc
	record shellRecord
}

// begin records r on disk and makes it the running command of session n. When one runs already, it
// gives that one.
func (c *shellCommands) begin(n int, r *shellRun) (busy *shellRun, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if busy = c.running[n]; busy != nil {
		if busy.recorded() {
			return busy, nil
		}
		// The session of that command is gone, and a new one has its number.
		busy.end(errShellSession)
	}
	if err := r.record.save(r.dir); err != nil {
		return nil, err
	}
	if c.running == nil {
		c.running = map[int]*shellRun{}
	}
	c.running[n] = r
	return nil, nil
}

// holds says whether session n is still the one that r was sent in.
func (c *shellCommands) holds(n int, r *shellRun) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.running[n] == r && r.recorded()
}

// finish forgets r. Its record stays when the next daemon has something to say about it.
func (c *shellCommands) finish(n int, r *shellRun) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.running[n] != r {
		return
	}
	delete(c.running, n)
	if !r.record.Ended {
		dropShellRecord(r.dir)
	}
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

// leave ends the command of session n without a word, since another agent has the session now.
func (c *shellCommands) leave(n int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if r := c.running[n]; r != nil {
		r.end(errShellSession)
	}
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
	return true, statedir.WriteFileSynced(file, []byte(strings.Join(seen[max(0, len(seen)-shellSeenMax):], "\n")+"\n"))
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

// catchShell runs the command of a ! message for session n or ends the one that runs, and says why
// when it does not.
func (s *server) catchShell(n int, m wire.InMsg, command string) {
	why := ""
	if !isShellStop(command) {
		why = s.takeShell(n, m, command)
	} else if !s.shell.stop(n, m.Time) {
		why = "nothing is running."
	}
	if why == "" {
		return
	}
	if err := s.queueOwn(shellRequest(m.Chat, "!: "+why), time.Now()); err != nil {
		fmt.Fprintln(os.Stderr, "walkie: shell command:", err)
	}
}

// takeShell starts the command of m, or gives the reason why not. It gives none for a message that
// came before, since the user has that answer. The command runs in the background: the agent and
// the next messages do not wait for it.
func (s *server) takeShell(n int, m wire.InMsg, command string) (why string) {
	const unsaved = "walkie cannot save that this command was taken, so it did not run."
	d := statedir.SessionDir(s.dir, n)
	first, err := s.shell.claim(d, m.ID)
	if err != nil {
		fmt.Fprintln(os.Stderr, "walkie: shell command:", err)
		return unsaved
	}
	if !first {
		return ""
	}
	r := &shellRun{dir: d, text: asTyped(command), sent: m.Time}
	if r.text != command {
		r.ran = r.text
	}
	r.record = shellRecord{Chat: m.Chat, ID: m.ID, Line: brief.FirstLine(r.text)}
	if why := shellRefusal(s.dir, m, r.text, s.shell.now()); why != "" {
		return why
	}
	ctx, end := context.WithCancelCause(context.Background())
	r.end = end
	busy, err := s.shell.begin(n, r)
	if err != nil {
		end(nil)
		fmt.Fprintln(os.Stderr, "walkie: shell command:", err)
		return unsaved
	}
	if busy != nil {
		end(nil)
		return fmt.Sprintf(`still running "%s". Send !stop to end it.`, brief.FirstLine(busy.text))
	}
	// Counted, so a daemon that stops waits until the command is ended.
	s.posts.Add(1)
	s.background(func() {
		defer s.posts.Done()
		defer s.shell.finish(n, r)
		defer end(nil)
		s.runShell(ctx, n, m, r)
	})
	return ""
}

// runShell runs the command and sends what comes of it. No result goes out when the daemon stops,
// since the next one tells the group, and none for a session that ended or changed hands.
func (s *server) runShell(ctx context.Context, n int, m wire.InMsg, r *shellRun) {
	s.react(m.Chat, m.ID, orderbook.ThinkingEmoji)
	ctx, cancel := context.WithTimeout(ctx, shellLimit)
	defer cancel()
	go s.watchShell(ctx, r)
	read := func(name string) string { return strings.TrimSpace(statedir.SessionFile(r.dir, name)) }
	got, err := s.shell.run(ctx, launcher.ShellCommand{
		Text: r.text, Dir: read("start-dir"), Path: read("path"),
		Started: r.started, Grace: s.shellPatience,
	})
	switch {
	case errors.Is(got.Cut, errShellSession) || !s.shell.holds(n, r):
		s.dropShellMark(m.Chat, m.ID)
	case errors.Is(got.Cut, errDaemonStops):
		r.note(func(rec *shellRecord) { rec.Ended = true })
	default:
		s.answerShell(n, m, r, got, err)
	}
}

// answerShell sends the result as a reply to the message. The message never keeps its 💭: it
// becomes a ✅, or goes away when the command could not run.
func (s *server) answerShell(n int, m wire.InMsg, r *shellRun, got launcher.ShellResult, err error) {
	req := shellRequest(m.Chat, shellReply(got, r.ran))
	mark := orderbook.CloseEmojis["done"]
	if err != nil {
		req.Text, mark = "!: could not run it: "+err.Error(), orderbook.NoEmoji
	} else if got.Took > shellPushAfter {
		req.Push = s.shellPush(n, got)
	}
	req.Parts[replyIDPart] = m.ID
	req.Parts[replyTextPart] = orderbook.QuoteText(m.Text)
	req.Parts[replyMarkPart] = mark
	if err := s.queueOwn(req, time.Now()); err != nil {
		fmt.Fprintln(os.Stderr, "walkie: shell command:", err)
		s.dropShellMark(m.Chat, m.ID)
		// It never got into the outbox, so there is no item to set aside. The user hears of it like of
		// one that failed there, without the error, which can hold a path.
		outbound.PushAbout(s.dir, delivery.OutboxItem{Req: req}, delivery.ReadSessions(s.dir, time.Now()), "The result of a command could not be sent: the outbox did not take it", true)()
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
