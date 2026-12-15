package watching

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"walkie/internal/clienv"
	"walkie/internal/platform"

	"walkie/internal/daemonapi"
	"walkie/internal/outbound"
	"walkie/internal/statedir"
)

// RetryFailure handles one walkie-side failure. It pauses and returns nil when the watcher
// should try again. It returns the outcome that ends the watcher when something else decides:
// the user turned the daemon off, stopped the session or removed it, or the context ended.
func RetryFailure(c *clienv.Env, ctx context.Context, n int, st *RetryState, failed WatchOutcome, pause func(context.Context, time.Duration)) *WatchOutcome {
	var end WatchOutcome
	switch {
	case ctx.Err() != nil:
		end = ErrorOutcome("%v", ctx.Err())
	case statedir.FileExists(filepath.Join(c.SessionDir(n), "stop")):
		// An update stops each session and then turns the daemon off. The stop must win, so
		// the watcher waits in its pause and the resume after the update finds it.
		end = WatchOutcome{Kind: WatchStopped}
	case statedir.FileExists(clienv.OffMark(c)):
		// The daemon is off on purpose: waiting for it would wait for ever. The check above saw
		// the mark, so only its reason is read here, for the line to name it.
		mark, _ := platform.ReadOffMark(c.Dir)
		end = ErrorOutcome("%v", mark.Err(clienv.RetryNow()))
	case !c.SessionExists(n):
		end = ErrorOutcome("session #%d does not exist; run walkie start first", n)
	case IdleOver(c, ctx, n):
		// A daemon that stays down counts as quiet time, so the idle stop still comes.
		MarkIdle(c, n)
		end = WatchOutcome{Kind: WatchIdle}
	default:
		now := clienv.RetryNow()
		if st.Since.IsZero() {
			st.Since, st.Delay = now, RetryWait
		}
		// A daemon that died stays down until something starts it, and the watcher may be the
		// only walkie process still running. A daemon that answers is never started again.
		if strings.Contains(failed.ErrLine, daemonapi.ErrNoDaemon.Error()) {
			if err := WatchStartDaemon(ctx, c); err != nil && !st.StartTold {
				st.StartTold = true
				fmt.Fprintf(c.Err, "walkie: cannot start the walkie daemon: %v\n", err)
			}
		}
		if !st.Alarmed && now.Sub(st.Since) >= RetryAlarmAfter {
			st.Alarmed = true
			RetryAlarm(c, n, failed.ErrLine)
		}
		d := st.Delay
		// Wake just in time for the alarm instead of up to a minute late.
		if left := st.Since.Add(RetryAlarmAfter).Sub(now); !st.Alarmed && left < d {
			d = left
		}
		st.Delay = min(st.Delay*2, RetryWaitCap)
		pause(ctx, d)
		return nil
	}
	end.NotStarted = failed.NotStarted
	return &end
}

// RetryReached is called when a batch got through to the daemon. It clears the run, and when
// that run had sent the alarm, tells the group once that the watcher is back.
func RetryReached(c *clienv.Env, n int, st *RetryState) {
	was := *st
	*st = RetryState{}
	if !was.Alarmed {
		return
	}
	d := c.SessionDir(n)
	group := clienv.SessionGroup(c, n)
	if group == "" {
		return
	}
	// No push: the user already got the loud one, and this is good news.
	outbound.SendMeow(Quiet(c), outbound.SendOptions{N: n, Text: fmt.Sprintf("The watcher of session %d is connected again.", n)}, d, group)
}
