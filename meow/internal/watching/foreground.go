package watching

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"walkie/internal/clienv"
	"walkie/internal/harnesskit"
	"walkie/internal/statedir"
)

// WatchEnd prints how a foreground watch ended and gives its exit code. A watcher that stops
// by itself, on idle or on an error it cannot retry, tells the group first.
func WatchEnd(c *clienv.Env, ctx context.Context, f WatchFlags, o WatchOutcome) int {
	switch o.Kind {
	case WatchError:
		// walkie stopped this watcher to move its session, so it says why instead of failing.
		if line, ok := MoveLine(c, ctx, f.N); ok {
			fmt.Fprintln(c.Out, line)
			return 0
		}
		if !o.NotStarted && !o.Before {
			TellStopped(c, ctx, f.N)
		}
		fmt.Fprintln(c.Err, o.ErrLine)
		// A watcher that resume started and that failed before it began to wait leaves no
		// watcher behind, so the session goes back to paused and stays reserved. One that was
		// waiting and lost the daemon later is restarted the usual way, so it stays unpaused.
		if f.Resumed && o.NotStarted {
			statedir.WriteFile(filepath.Join(c.SessionDir(f.N), "stop"), "")
		}
		return 3
	case WatchStopped:
		fmt.Fprintln(c.Out, "WATCHER STOPPED")
	case WatchIdle:
		TellStopped(c, ctx, f.N)
		fmt.Fprintln(c.Out, "WATCHER STOPPED: idle")
	case WatchQuiet:
		// A paused watcher ends with nothing printed, so the harness does not wake the agent.
	case WatchUncertain:
		// Only a reply left waiting needs a person; a confirmed one is already done.
		// The list is kept first, so the line can say whether a restart confirms the batch. A
		// resumed or --no-batch run keeps none: its reader may never see the batch, so a later
		// watch must not take it as read. The omp extension matches the start of the line.
		kept := !f.NoBatch && !f.Resumed && len(o.Printed) == len(o.Uncertain) && SaveLastBatch(c, f.N, o.Printed)
		if kept {
			fmt.Fprintf(c.Out, "\nconfirm each reply once the agent has it: restarting walkie watch %d confirms them\n", f.N)
		} else {
			fmt.Fprintf(c.Out, "\nconfirm each reply once the agent has it: walkie replies %d accepted <id>\n", f.N)
		}
	case WatchHeld:
		// The thread stopped, so the reply waits for the user to pick another session.
		fmt.Fprintf(c.Out, "WATCHER STOPPED: %s held for another session; see walkie reroute list\n", strings.Join(o.Held, ", "))
		return 1
	}
	return 0
}

// WatchRun is one batch of a watch: it waits, hands the replies over and says how that ended.
// It prints each reply and each per-reply problem as they happen; watch prints the rest.
func WatchRun(c *clienv.Env, ctx context.Context, n int, once bool) WatchOutcome {
	return WatchRunWith(c, ctx, n, once, func(n int) harnesskit.Adapter { return AdapterFor(c, n) })
}

// WatchRunWith is WatchRun with the harness adapter chosen by the caller, so a test can
// stand in for a harness.
func WatchRunWith(c *clienv.Env, ctx context.Context, n int, once bool, adapterOf func(int) harnesskit.Adapter) WatchOutcome {
	if !c.SessionExists(n) {
		o := ErrorOutcome("session #%d does not exist; run walkie start first", n)
		o.Before = true
		return o
	}
	// A one-pass check never takes the place of a running watcher, so it holds nothing.
	release := func() {}
	if !once {
		hold, err := HoldWatch(c, n)
		if err != nil {
			o := ErrorOutcome("%v", err)
			o.NotStarted = !errors.Is(err, ErrAlreadyWatched)
			o.Before = true
			return o
		}
		release = hold
	}
	// A paused watcher swaps its hold, so the deferred call must read the current one.
	defer func() { release() }()
	var retry RetryState
	ctx = WithIdleWarned(WithReached(ctx, func() { RetryReached(c, n, &retry) }))
	pause := func(ctx context.Context, d time.Duration) { RetryPause(ctx, c, n, d) }
	// paused lets a Claude Code, omp or pi watcher wait through a stop or idle end instead of
	// ending, since its harness cannot start it again. A batch that handed something over
	// still ends, so the agent gets those lines.
	paused := func(o WatchOutcome) (WatchOutcome, bool) {
		quiet := len(o.Confirmed)+len(o.Uncertain)+len(o.Refused)+len(o.Claimed)+len(o.Held) == 0
		if once || !quiet || (o.Kind != WatchStopped && o.Kind != WatchIdle) || !WaitsPaused(c, n) {
			return o, false
		}
		switch PauseWait(c, ctx, n, o.Kind == WatchIdle, &release) {
		case PauseBack:
			return o, true
		case PauseQuiet:
			return WatchOutcome{Kind: WatchQuiet}, false
		}
		return o, false
	}
	for first := true; ; first = false {
		o := WatchBatch(c, ctx, n, once, adapterOf)
		// Only the first wait can fail before this watcher ever ran.
		o.NotStarted = o.NotStarted && first
		// walkie's own trouble does not end a watcher: it waits and asks again. A one-pass
		// read holds nothing, so it reports the failure as before.
		if o.Retry && !once {
			end := RetryFailure(c, ctx, n, &retry, o, pause)
			if end == nil {
				continue
			}
			ended, back := paused(*end)
			if back {
				continue
			}
			return ended
		}
		if o.Kind != WatchError {
			RetryReached(c, n, &retry)
		}
		ended, back := paused(o)
		if back {
			continue
		}
		o = ended
		// A batch that handed nothing new over, like a reply the agent already confirmed,
		// leaves nothing to print; a watcher that ended here would stop watching unseen.
		if once || o.Kind != WatchNoItems {
			return o
		}
	}
}
