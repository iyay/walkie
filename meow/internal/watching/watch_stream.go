package watching

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"walkie/internal/clienv"
	"walkie/internal/harnesskit"
	"walkie/internal/orderbook"
	"walkie/internal/queue"
)

// walkie watch <n> --stream is the watcher of a Claude Code agent that runs it under the
// Monitor tool. Monitor turns each line the command prints into an event for the agent, so
// this watcher never ends after a batch: it prints each reply as its own line and waits again.

// WatchStream runs walkie watch <n> --stream.
func WatchStream(c *clienv.Env, ctx context.Context, f WatchFlags) int {
	// A reader that closed its end must give a write error, not kill this process with a signal
	// before the item can be marked.
	signal.Ignore(syscall.SIGPIPE)
	defer signal.Reset(syscall.SIGPIPE)
	sw := &StreamWriter{W: c.Out}
	// Every line of the run, the notices of Deliver and WatchEnd included, goes through sw.
	sc := *c
	sc.Out = sw
	return streamEnd(&sc, ctx, f, sw, streamRun(&sc, ctx, f, sw))
}

// streamRun holds the session and runs batch after batch until the stream has a reason to end.
// It reuses the pieces of the other watchers: the lease, the retry after walkie's own trouble,
// the pause, and the detached watcher's way of setting an uncertain reply aside, so one reply
// that waits for the agent never holds back the ones after it.
func streamRun(c *clienv.Env, ctx context.Context, f WatchFlags, sw *StreamWriter) WatchOutcome {
	n := f.N
	if !c.SessionExists(n) {
		o := ErrorOutcome("session #%d does not exist; run walkie start first", n)
		o.Before = true
		return o
	}
	// A paused watcher swaps its hold, so the deferred call must read the current one.
	release := func() {}
	defer func() { release() }()
	var retry RetryState
	ctx = WithRearm(WithIdleWarned(WithReached(ctx, func() { RetryReached(c, n, &retry) })), clienv.RetryNow().Add(StreamRearmAfter))
	if queue.PauseMarked(c, n) && WaitsPaused(c, n) {
		// The last stream ended on its rearm line in a pause. Taking the session would clear the
		// idle mark, so this stream goes straight back to waiting in the pause.
		switch PauseWait(c, ctx, n, false, &release) {
		case PauseBack:
		case PauseRearm:
			return WatchOutcome{Kind: WatchRearm}
		case PauseQuiet:
			return WatchOutcome{Kind: WatchQuiet}
		default:
			o := ErrorOutcome("session #%d %v", n, ErrAlreadyWatched)
			o.Before = true
			return o
		}
	} else {
		hold, err := HoldWatch(c, n)
		if err != nil {
			o := ErrorOutcome("%v", err)
			o.NotStarted = !errors.Is(err, ErrAlreadyWatched)
			o.Before = true
			return o
		}
		release = hold
	}
	ad := &StreamAdapter{C: c, N: n, W: sw}
	run := DetachRun(c, func(int) harnesskit.Adapter { return ad })
	pause := func(ctx context.Context, d time.Duration) { RetryPause(ctx, c, n, d) }
	for first := true; ; first = false {
		o := run(ctx, n)
		if sw.Failed() != nil {
			o.Kind = WatchLostReader
			return o
		}
		// Only the first wait can fail before this watcher ever ran.
		o.NotStarted = o.NotStarted && first
		if o.Retry {
			end := RetryFailure(c, ctx, n, &retry, o, pause)
			if end == nil {
				continue
			}
			o = *end
		} else if o.Kind != WatchError {
			RetryReached(c, n, &retry)
		}
		switch {
		case o.Kind == WatchError && strings.Contains(o.ErrLine, ErrStreamRearm.Error()):
			return WatchOutcome{Kind: timeUp(c, n, ad)}
		case o.Kind == WatchStopped || o.Kind == WatchIdle:
			// A stream cannot be started again from outside its harness, so it waits out the pause.
			if !WaitsPaused(c, n) {
				return o
			}
			switch PauseWait(c, ctx, n, o.Kind == WatchIdle, &release) {
			case PauseBack:
				continue
			case PauseRearm:
				return WatchOutcome{Kind: WatchRearm}
			case PauseQuiet:
				return WatchOutcome{Kind: WatchQuiet}
			}
			return o
		case o.Kind == WatchError:
			return o
		case o.Kind == WatchClaimed || o.Kind == WatchRefused:
			// Another process is handing a reply over, or one was refused: look again soon.
			StreamPause(ctx, c, n, ClaimedWait)
		}
	}
}

// timeUp picks how a stream whose time is over ends outside a pause. One that printed no item
// for a session with no open order ends as idle, so the agent waits in a plain watch, which
// has no time cap and costs no turn until an item comes. Any other stream rearms.
func timeUp(c *clienv.Env, n int, ad *StreamAdapter) WatchKind {
	if ad.printed == 0 && noOpenOrder(c, n) {
		return WatchStreamIdle
	}
	return WatchRearm
}

// noOpenOrder says whether session n surely has no open order. A missing file means none. A
// file that is there but cannot be read is a doubt, and a doubt counts as an open order.
func noOpenOrder(c *clienv.Env, n int) bool {
	path := orderbook.OrdersPath(c.Dir, n)
	if _, err := os.ReadFile(path); err != nil {
		return errors.Is(err, fs.ErrNotExist)
	}
	return len(orderbook.ReadOrdersFile(path)) == 0
}

// streamEnd prints how the stream ended and gives its exit code. A lost reader is exit 3, and
// its reason goes to stderr, since stdout is gone.
func streamEnd(c *clienv.Env, ctx context.Context, f WatchFlags, sw *StreamWriter, o WatchOutcome) int {
	code := 0
	switch o.Kind {
	case WatchRearm:
		fmt.Fprintln(sw, StreamRearmLine)
	case WatchStreamIdle:
		fmt.Fprintln(sw, StreamIdleLine(f.N))
	case WatchLostReader:
	default:
		code = WatchEnd(c, ctx, f, o)
	}
	if err := sw.Failed(); err != nil {
		msg := fmt.Sprintf("WATCHER ERROR: the stream cannot write to its reader: %v", err)
		if ids := o.Parked.Uncertain; len(ids) > 0 {
			msg += "; stays uncertain: " + strings.Join(ids, ", ")
		}
		fmt.Fprintln(c.Err, msg)
		return 3
	}
	return code
}
