package watching

import (
	"context"
	"fmt"
	"io"

	"walkie/internal/clienv"
	"walkie/internal/outbound"
	"walkie/internal/statedir"
	"walkie/internal/wire"
)

// SendNotice puts one short message in the session's group, with a push, the way walkie send
// does. It says whether the group took it. When the group does not take it, the push still
// goes out alone: the watcher is about to stop, and the phone may be the only place the user
// hears of it. It never starts the daemon, which may be off on purpose.
func SendNotice(c *clienv.Env, n int, text string, emergency bool) bool {
	// ask only makes the push loud; the notice must not touch the session's thinking state.
	opt := outbound.SendOptions{N: n, Ask: true, Notify: true, Emergency: emergency, Text: text}
	d := c.SessionDir(n)
	group := clienv.SessionGroup(c, n)
	if group == "" {
		fmt.Fprintf(c.Out, "NOT SENT: session #%d has no group\n", n)
		outbound.PushSession(c, opt, d, group)
		return false
	}
	// A group send that goes out pushes once by itself, so only a failed one pushes here.
	if code := outbound.SendMeow(c, opt, d, group); code != 0 {
		// A send that may have gone out was already pushed by the daemon.
		if code != outbound.SendMaybe {
			outbound.PushSession(c, opt, d, group)
		}
		return false
	}
	return true
}

// IdleWarn tells the user a wait is about to give up: in the group, and as a loud push even
// while the session's pushes are off. It writes nowhere the watcher prints, so it can run
// next to the wait. A test replaces it.
var IdleWarn = func(c *clienv.Env, n int) {
	quiet := &clienv.Env{Dir: c.Dir, In: c.In, Out: io.Discard, Err: io.Discard}
	SendNotice(quiet, n, fmt.Sprintf("No message for a while: this watcher stops in %d minutes.\nReply here to keep it on.",
		int(WatchWarnBefore.Minutes())), true)
}

// TellStopped sends the stop notice with the emergency push. It is quiet, so its own lines
// never mix into the watcher's output, and a notice that fails changes nothing else.
func TellStopped(c *clienv.Env, ctx context.Context, n int) {
	// A cancelled watch (Ctrl-C, a harness kill, walkie close), a stop mark, a gone session
	// and a daemon the user turned off are stops the user asked for: they already know.
	if ctx.Err() != nil || clienv.Paused(c, n) || !c.SessionExists(n) || statedir.FileExists(clienv.OffMark(c)) {
		return
	}
	SendNotice(Quiet(c), n, WatchStopNotice, true)
}

// PauseNotice tells the group that the idle stop paused the session and how to wake it. The
// agent is not woken, so walkie says it. It pushes loud even while pushes are off. A test
// replaces it.
var PauseNotice = func(c *clienv.Env, n int) {
	quiet := &clienv.Env{Dir: c.Dir, In: c.In, Out: io.Discard, Err: io.Discard}
	SendNotice(quiet, n, fmt.Sprintf("No message for %d hours, so this session is paused.\nSend /resume here to wake it.",
		int(WatchIdleAfter.Hours())), true)
}

// RetryAlarm sends the one emergency push of a run of failures. It goes out even while the
// session's pushes are off, because WhatsApp is probably down too and the phone is the only
// place left to say so.
func RetryAlarm(c *clienv.Env, n int, errLine string) {
	SendNotice(Quiet(c), n, fmt.Sprintf("Session %d cannot reach the walkie daemon. The watcher keeps trying.\n%s",
		n, FitLine(errLine, wire.MaxLine)), true)
}
